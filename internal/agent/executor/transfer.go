package executor

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"hostmoon/internal/agent/lifecycle"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

const (
	minChunkSize     = 16 * 1024
	defaultChunkSize = 256 * 1024
	maxChunkSize     = 4 * 1024 * 1024
)

type transferResumeReply struct {
	TransferID    string           `json:"transfer_id"`
	ResumeOffsets map[string]int64 `json:"resume_offsets,omitempty"`
	Completed     map[string]bool  `json:"completed,omitempty"`
}

type transferPartState struct {
	TransferID     string          `json:"transfer_id"`
	TargetPath     string          `json:"target_path"`
	PartPath       string          `json:"part_path"`
	RelPath        string          `json:"rel_path,omitempty"`
	Offset         int64           `json:"offset"`
	ExpectedSize   int64           `json:"expected_size"`
	ExpectedSHA256 string          `json:"expected_sha256,omitempty"`
	TotalBytes     int64           `json:"total_bytes"`
	CompletedFiles map[string]bool `json:"completed_files,omitempty"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type transferReceiptRecord struct {
	Receipt     protocol.TransferReceiptMsg `json:"receipt"`
	CommittedAt time.Time                   `json:"committed_at"`
}

// CancelTransfer 显式取消正在进行的传输：立即取消独立 transferCtx 并关闭底层数据连接，秒级清退在途读写（P0-5）。
func (e *Executor) CancelTransfer(transferID string) {
	if transferID == "" {
		return
	}
	e.txMu.Lock()
	at, ok := e.activeTransfers[transferID]
	e.txMu.Unlock()
	if ok && at != nil {
		at.abort()
	}
}

// QueryTransfer 响应控制面 MsgTransferQuery，返回 committed（含完整 receipt）/ partial（含安全落盘 offset）/ none（5.4）。
func (e *Executor) QueryTransfer(transferID string) protocol.TransferQueryRespMsg {
	resp := protocol.TransferQueryRespMsg{
		TransferID: transferID,
		Status:     "none",
	}
	if transferID == "" {
		return resp
	}
	if rec, ok := e.loadTransferReceipt(transferID); ok {
		rc := rec.Receipt
		resp.Status = "committed"
		resp.Receipt = &rc
		resp.Offset = rc.Bytes
		return resp
	}
	if st, ok := e.loadTransferIndexState(transferID); ok {
		// 核对 .part 文件仍真实存在且大小 >= 记录的安全偏移
		if st.PartPath != "" {
			if fi, err := os.Lstat(st.PartPath); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.Size() >= st.Offset {
				resp.Status = "partial"
				resp.Offset = st.Offset
				resp.RelPath = st.RelPath
				return resp
			}
		} else if len(st.CompletedFiles) > 0 {
			resp.Status = "partial"
			resp.Offset = st.Offset
			resp.RelPath = st.RelPath
			return resp
		}
	}
	return resp
}

// RunTransfer 在发送端或接收端建立独立数据连接（direct / via_control / via_relay(C)），
// 生命周期与控制会话完全解耦（仅受显式 CancelTransfer 或网络中断影响），并支持断点续传、实时进度上报与持久回执。
func (e *Executor) RunTransfer(msg protocol.TransferInitMsg, onProgress func(protocol.TransferProgressMsg)) protocol.TransferReceiptMsg {
	rec := protocol.TransferReceiptMsg{TransferID: msg.TransferID, RunID: msg.RunID}
	if msg.TransferID == "" {
		rec.Error = "missing transfer_id"
		return rec
	}

	txCtx, cancel := context.WithCancel(context.Background())
	at := &activeTransfer{cancel: cancel}

	e.txMu.Lock()
	if _, exists := e.activeTransfers[msg.TransferID]; exists {
		e.txMu.Unlock()
		cancel()
		rec.Error = "transfer already active"
		return rec
	}
	e.activeTransfers[msg.TransferID] = at
	sem := e.txSem
	e.txMu.Unlock()

	defer func() {
		at.abort()
		e.txMu.Lock()
		if cur, ok := e.activeTransfers[msg.TransferID]; ok && cur == at {
			delete(e.activeTransfers, msg.TransferID)
		}
		e.txMu.Unlock()
	}()

	// 并发限流（256 MiB 以下低内存节点自动限并发为 1），排队期间响应显式取消
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-txCtx.Done():
		rec.Error = "transfer cancelled"
		return rec
	}

	conn, err := e.openTransferConn(txCtx, msg)
	if err != nil {
		rec.Error = err.Error()
		return rec
	}
	if !at.setConn(conn) {
		rec.Error = "transfer cancelled"
		return rec
	}
	defer conn.Close()

	if msg.Role == "sender" {
		return e.sendPath(txCtx, conn, msg)
	}
	return e.receivePath(txCtx, conn, msg, onProgress)
}

func (e *Executor) openTransferConn(ctx context.Context, msg protocol.TransferInitMsg) (net.Conn, error) {
	switch msg.RouteMode {
	case model.TransferViaRelay:
		if msg.RelayAddr == "" || msg.RelayTicket == nil {
			return nil, errors.New("missing relay addr or ticket")
		}
		return e.dialAndJoinRelay(ctx, msg.RelayAddr, protocol.ALPNRelay, msg.RelayTicket)
	case model.TransferViaControl:
		if msg.RelayTicket == nil {
			return nil, errors.New("missing control data ticket")
		}
		return e.dialAndJoinRelay(ctx, e.controlAddr, protocol.ALPNData, msg.RelayTicket)
	case model.TransferDirect:
		if msg.Role == "receiver" {
			expectedSrc := strings.TrimSpace(msg.SourceHostID)
			if expectedSrc == "" && msg.RelayTicket != nil {
				var tk protocol.RelayTicket
				if json.Unmarshal(msg.RelayTicket.Payload, &tk) == nil {
					expectedSrc = strings.TrimSpace(tk.SrcHostID)
				}
			}
			w := &directWaiter{
				ch:                   make(chan net.Conn, 1),
				expectedSourceHostID: expectedSrc,
			}
			e.directMu.Lock()
			e.directWait[msg.TransferID] = w
			e.directMu.Unlock()
			defer func() {
				e.directMu.Lock()
				if cur, ok := e.directWait[msg.TransferID]; ok && cur == w {
					delete(e.directWait, msg.TransferID)
				}
				w.closed = true
				e.directMu.Unlock()
				// A-18：排空可能并发投递进来的连接并关闭，彻底杜绝 FD 泄漏
				select {
				case leaked := <-w.ch:
					_ = leaked.Close()
				default:
				}
			}()
			select {
			case c := <-w.ch:
				return c, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(45 * time.Second):
				return nil, errors.New("timed out waiting for direct sender")
			}
		}

		// P0-5 修复：直连发送端必须设置合法 ServerName（目标主机 ID），绝不再置空导致 TLS 握手必败
		tlsBase := e.getTLSConfig()
		if tlsBase == nil {
			return nil, errors.New("agent tls config unavailable")
		}
		cfg := pki.EnforcePostQuantumTLS(tlsBase.Clone())
		cfg.NextProtos = []string{protocol.ALPNData}
		cfg.InsecureSkipVerify = false
		if msg.DestinationHostID != "" {
			cfg.ServerName = msg.DestinationHostID
		} else {
			host, _, _ := net.SplitHostPort(msg.DirectAddr)
			cfg.ServerName = host
		}
		if cfg.ServerName == "" {
			return nil, errors.New("direct transfer requires destination_host_id or valid direct_addr host")
		}
		raw, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", msg.DirectAddr)
		if err != nil {
			return nil, err
		}
		tc := tls.Client(raw, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, err
		}
		// 核验后量子 TLS 1.3 与对端节点证书身份与预期目标主机一致
		cs := tc.ConnectionState()
		if err := pki.VerifyPostQuantumTLS(cs); err != nil {
			_ = tc.Close()
			return nil, err
		}
		if len(cs.PeerCertificates) == 0 {
			_ = tc.Close()
			return nil, errors.New("direct peer presented no certificate")
		}
		peer, err := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
		if err != nil {
			_ = tc.Close()
			return nil, fmt.Errorf("direct peer identity invalid: %w", err)
		}
		if msg.DestinationHostID != "" && peer.HostID != msg.DestinationHostID {
			_ = tc.Close()
			return nil, fmt.Errorf("direct peer host_id mismatch: got %q want %q", peer.HostID, msg.DestinationHostID)
		}
		if err := protocol.WriteJSONFrame(tc, protocol.MsgTransferInit, map[string]string{"transfer_id": msg.TransferID}); err != nil {
			_ = tc.Close()
			return nil, err
		}
		return tc, nil
	default:
		return nil, fmt.Errorf("unsupported route mode: %s", msg.RouteMode)
	}
}

func (e *Executor) dialAndJoinRelay(ctx context.Context, addr, alpn string, ticket *protocol.SignedRelayTicket) (net.Conn, error) {
	tlsBase := e.getTLSConfig()
	if tlsBase == nil {
		return nil, errors.New("agent tls config unavailable")
	}
	var tk protocol.RelayTicket
	if err := json.Unmarshal(ticket.Payload, &tk); err != nil {
		return nil, fmt.Errorf("invalid relay ticket payload: %w", err)
	}

	raw, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	cfg := pki.EnforcePostQuantumTLS(tlsBase.Clone())
	cfg.NextProtos = []string{alpn}
	if alpn == protocol.ALPNRelay {
		if tk.RelayID == "" {
			_ = raw.Close()
			return nil, errors.New("relay ticket missing relay_host_id")
		}
		cfg.ServerName = tk.RelayID
		// P0-C：中继连接强制校验后量子 TLS 1.3 与对端证书身份严格匹配目标中继节点 tk.RelayID
		cfg.VerifyConnection = pki.WrapVerifyConnectionWithPostQuantum(func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("relay presented no certificate")
			}
			peer, perr := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
			if perr != nil {
				return fmt.Errorf("relay peer identity invalid: %w", perr)
			}
			if peer.HostID != tk.RelayID {
				return fmt.Errorf("relay peer host_id mismatch: got %q want %q", peer.HostID, tk.RelayID)
			}
			return nil
		})
	} else {
		host, _, _ := net.SplitHostPort(addr)
		cfg.ServerName = host
		if alpn == protocol.ALPNData {
			// P0-C：via_control 数据连接强制校验后量子 TLS 1.3 与控制面网关 URI SAN (hostmoon://control/gateway)
			cfg.VerifyConnection = pki.WrapVerifyConnectionWithPostQuantum(func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("control plane presented no certificate")
				}
				return pki.VerifyControlServerCert(cs.PeerCertificates[0])
			})
		}
	}
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("tls handshake %s: %w", addr, err)
	}
	if cfg.VerifyConnection != nil {
		if err := cfg.VerifyConnection(tc.ConnectionState()); err != nil {
			_ = tc.Close()
			return nil, fmt.Errorf("verify peer %s: %w", addr, err)
		}
	}
	if err := protocol.WriteJSONFrame(tc, protocol.MsgRelayJoin, protocol.RelayJoinMsg{Ticket: *ticket}); err != nil {
		_ = tc.Close()
		return nil, err
	}
	typ, payload, err := protocol.ReadFrame(tc)
	if err != nil {
		_ = tc.Close()
		return nil, fmt.Errorf("wait relay pair: %w", err)
	}
	if typ != protocol.MsgRelayPaired {
		_ = tc.Close()
		return nil, fmt.Errorf("relay rejected: %s", string(payload))
	}
	return tc, nil
}

func clampChunkSize(n int) int {
	if n <= 0 {
		return defaultChunkSize
	}
	if n < minChunkSize {
		return minChunkSize
	}
	if n > maxChunkSize {
		return maxChunkSize
	}
	return n
}

func hashFileSHA256(ctx context.Context, path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256*1024)
	var total int64
	for {
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", 0, rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

func hashOpenFileSHA256(f *os.File) (string, int64, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	h := sha256.New()
	buf := make([]byte, 256*1024)
	var total int64
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", 0, rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

func computeOverallSHA(manifest []protocol.TransferManifestEntry) string {
	var files []protocol.TransferManifestEntry
	for _, m := range manifest {
		if !m.IsDir {
			files = append(files, m)
		}
	}
	if len(files) == 1 && files[0].RelPath == "" {
		return files[0].SHA256
	}
	sort.Slice(files, func(i, j int) bool { return files[i].RelPath < files[j].RelPath })
	h := sha256.New()
	for _, f := range files {
		_, _ = io.WriteString(h, f.RelPath)
		_, _ = io.WriteString(h, ":")
		_, _ = io.WriteString(h, f.SHA256)
		_, _ = io.WriteString(h, "\n")
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (e *Executor) sendPath(ctx context.Context, conn net.Conn, msg protocol.TransferInitMsg) protocol.TransferReceiptMsg {
	rec := protocol.TransferReceiptMsg{TransferID: msg.TransferID, RunID: msg.RunID}
	info, err := os.Lstat(msg.Path)
	if err != nil {
		rec.Error = fmt.Sprintf("stat source %s: %v", msg.Path, err)
		return rec
	}
	if info.Mode()&os.ModeSymlink != 0 {
		rec.Error = "refusing to transfer symlink directly"
		return rec
	}

	type sendJob struct {
		absPath string
		entry   protocol.TransferManifestEntry
	}
	var jobs []sendJob
	var manifest []protocol.TransferManifestEntry
	var totalBytes int64
	var totalFiles int

	if info.IsDir() {
		err = filepath.WalkDir(msg.Path, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("symlink unsupported in transfer: %s", p)
			}
			rel, err := filepath.Rel(msg.Path, p)
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			if d.IsDir() {
				ent := protocol.TransferManifestEntry{
					RelPath:     filepath.ToSlash(rel),
					ModTimeUnix: fi.ModTime().Unix(),
					Mode:        uint32(fi.Mode().Perm()),
					IsDir:       true,
				}
				manifest = append(manifest, ent)
				jobs = append(jobs, sendJob{absPath: p, entry: ent})
				return nil
			}
			sum, hashedLen, err := hashFileSHA256(ctx, p)
			if err != nil {
				return err
			}
			if hashedLen != fi.Size() {
				return fmt.Errorf("source file %s size changed during manifest scan", p)
			}
			ent := protocol.TransferManifestEntry{
				RelPath:     filepath.ToSlash(rel),
				Size:        fi.Size(),
				ModTimeUnix: fi.ModTime().Unix(),
				SHA256:      sum,
				Mode:        uint32(fi.Mode().Perm()),
			}
			manifest = append(manifest, ent)
			jobs = append(jobs, sendJob{absPath: p, entry: ent})
			totalBytes += fi.Size()
			totalFiles++
			return nil
		})
		if err != nil {
			rec.Error = err.Error()
			return rec
		}
	} else {
		sum, hashedLen, err := hashFileSHA256(ctx, msg.Path)
		if err != nil {
			rec.Error = err.Error()
			return rec
		}
		if hashedLen != info.Size() {
			rec.Error = "source file size changed during manifest scan"
			return rec
		}
		ent := protocol.TransferManifestEntry{
			RelPath:     "",
			Size:        info.Size(),
			ModTimeUnix: info.ModTime().Unix(),
			SHA256:      sum,
			Mode:        uint32(info.Mode().Perm()),
		}
		manifest = append(manifest, ent)
		jobs = append(jobs, sendJob{absPath: msg.Path, entry: ent})
		totalBytes = info.Size()
		totalFiles = 1
	}

	if msg.MaxBytes > 0 && totalBytes > msg.MaxBytes {
		rec.Error = fmt.Sprintf("transfer size %d exceeds max_bytes %d", totalBytes, msg.MaxBytes)
		return rec
	}

	// 将源端预计算完整 Manifest 填入 TransferInitMsg 发给接收端对齐续传偏移
	wireInit := msg
	wireInit.TotalBytes = totalBytes
	wireInit.TotalFiles = totalFiles
	wireInit.Manifest = manifest
	if err := protocol.WriteJSONFrame(conn, protocol.MsgTransferInit, wireInit); err != nil {
		rec.Error = fmt.Sprintf("send transfer manifest: %v", err)
		return rec
	}

	// 等待接收端回复续传基线（或若已提交则直接回传持久回执）
	rtyp, rpay, err := protocol.ReadFrame(conn)
	if err != nil {
		rec.Error = fmt.Sprintf("read receiver resume reply: %v", err)
		return rec
	}
	if rtyp == protocol.MsgTransferReceipt {
		var committedRec protocol.TransferReceiptMsg
		if err := json.Unmarshal(rpay, &committedRec); err != nil {
			rec.Error = err.Error()
			return rec
		}
		return committedRec
	}
	if rtyp != protocol.MsgTransferReady {
		rec.Error = "unexpected frame waiting for receiver resume reply"
		return rec
	}
	var resumeReply transferResumeReply
	if err := json.Unmarshal(rpay, &resumeReply); err != nil {
		rec.Error = err.Error()
		return rec
	}

	chunkSize := clampChunkSize(msg.ChunkSize)
	buf := make([]byte, chunkSize)

	for _, job := range jobs {
		if ctx.Err() != nil {
			rec.Error = "cancelled"
			return rec
		}
		if job.entry.IsDir {
			if err := protocol.WriteJSONFrame(conn, protocol.MsgTransferReady, protocol.TransferFileMeta{
				RelPath: job.entry.RelPath,
				Mode:    job.entry.Mode,
				IsDir:   true,
			}); err != nil {
				rec.Error = err.Error()
				return rec
			}
			continue
		}

		if resumeReply.Completed != nil && resumeReply.Completed[job.entry.RelPath] {
			// 多文件续传中该文件已由接收端原子提交，直接跳过
			continue
		}

		resumeOff := int64(0)
		if resumeReply.ResumeOffsets != nil {
			if off, ok := resumeReply.ResumeOffsets[job.entry.RelPath]; ok && off > 0 && off <= job.entry.Size {
				resumeOff = off
			}
		}

		f, err := os.Open(job.absPath)
		if err != nil {
			rec.Error = err.Error()
			return rec
		}
		if resumeOff > 0 {
			if _, err := f.Seek(resumeOff, io.SeekStart); err != nil {
				_ = f.Close()
				rec.Error = fmt.Sprintf("seek source to %d: %v", resumeOff, err)
				return rec
			}
		}
		if err := protocol.WriteJSONFrame(conn, protocol.MsgTransferReady, protocol.TransferFileMeta{
			RelPath:   job.entry.RelPath,
			Size:      job.entry.Size,
			Mode:      job.entry.Mode,
			SHA256:    job.entry.SHA256,
			ResumeOff: resumeOff,
		}); err != nil {
			_ = f.Close()
			rec.Error = err.Error()
			return rec
		}

		sent := resumeOff
		for sent < job.entry.Size {
			if ctx.Err() != nil {
				_ = f.Close()
				rec.Error = "cancelled"
				return rec
			}
			toRead := int64(len(buf))
			if remain := job.entry.Size - sent; remain < toRead {
				toRead = remain
			}
			n, rerr := f.Read(buf[:toRead])
			if n > 0 {
				if err := protocol.WriteRawFrame(conn, protocol.MsgTransferChunk, buf[:n]); err != nil {
					_ = f.Close()
					rec.Error = err.Error()
					return rec
				}
				sent += int64(n)
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = f.Close()
				rec.Error = rerr.Error()
				return rec
			}
		}
		_ = f.Close()

		if sent != job.entry.Size {
			rec.Error = fmt.Sprintf("short read on source %s: sent %d want %d", job.absPath, sent, job.entry.Size)
			return rec
		}
		// A-20：传输完毕后二次 stat 校验源文件未被并发改写
		afterInfo, err := os.Lstat(job.absPath)
		if err != nil {
			rec.Error = fmt.Sprintf("post-transfer stat source %s: %v", job.absPath, err)
			return rec
		}
		if afterInfo.Size() != job.entry.Size || afterInfo.ModTime().Unix() != job.entry.ModTimeUnix {
			rec.Error = fmt.Sprintf("source file modified concurrently during transfer: %s", job.absPath)
			return rec
		}

		// 发送预计算校验的 SHA-256 确认帧
		if err := protocol.WriteJSONFrame(conn, protocol.MsgTransferAck, map[string]any{
			"rel_path": job.entry.RelPath,
			"sha256":   job.entry.SHA256,
			"size":     job.entry.Size,
		}); err != nil {
			rec.Error = err.Error()
			return rec
		}
	}

	overallSHA := computeOverallSHA(manifest)
	if err := protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, protocol.TransferReceiptMsg{
		TransferID: msg.TransferID,
		RunID:      msg.RunID,
		OK:         true,
		Files:      totalFiles,
		Bytes:      totalBytes,
		SHA256:     overallSHA,
	}); err != nil {
		rec.Error = err.Error()
		return rec
	}

	typ, payload, err := protocol.ReadFrame(conn)
	if err != nil || typ != protocol.MsgTransferReceipt {
		rec.Error = fmt.Sprintf("missing receiver commit receipt: %v", err)
		return rec
	}
	var dstRec protocol.TransferReceiptMsg
	if err := json.Unmarshal(payload, &dstRec); err != nil {
		rec.Error = err.Error()
		return rec
	}
	return dstRec
}

func validateDestBasePath(p string) error {
	if p == "" {
		return errors.New("destination path is empty")
	}
	if strings.ContainsRune(p, '\x00') {
		return errors.New("destination path contains NUL byte")
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("destination path must be absolute: %q", p)
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return fmt.Errorf("destination path contains traversal segment: %q", p)
		}
	}
	return nil
}

func resolveSafeTargetPath(basePath, relPath string) (string, error) {
	if err := validateDestBasePath(basePath); err != nil {
		return "", err
	}
	cleanBase := filepath.Clean(basePath)
	if relPath == "" {
		return cleanBase, nil
	}
	// P1-4：拒绝反斜杠、NUL、"." 以及任何 ".." 穿越段，同时避免误杀合法文件名如 "..foo"
	if strings.ContainsAny(relPath, "\\\x00") {
		return "", fmt.Errorf("invalid characters in rel_path: %q", relPath)
	}
	for _, seg := range strings.Split(relPath, "/") {
		if seg == ".." {
			return "", fmt.Errorf("path traversal blocked: %q", relPath)
		}
	}
	cleanRel := filepath.Clean(filepath.FromSlash(relPath))
	if cleanRel == "." || cleanRel == "" || cleanRel == ".." ||
		strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(cleanRel) {
		return "", fmt.Errorf("path traversal blocked: %q", relPath)
	}
	target := filepath.Join(cleanBase, cleanRel)
	relCheck, err := filepath.Rel(cleanBase, target)
	if err != nil || relCheck == "." || relCheck == ".." ||
		strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path traversal blocked: %q", relPath)
	}
	return target, nil
}

// verifyNoSymlinkComponents 从 cleanBase 开始逐段检查目标及各级父目录是否存在符号链接穿越（P1-4）。
func verifyNoSymlinkComponents(basePath, targetPath string, checkLeaf bool) error {
	cleanBase := filepath.Clean(basePath)
	cleanTarget := filepath.Clean(targetPath)

	// 检查直接父目录与基目录本身是否为符号链接
	if cleanTarget == cleanBase {
		parent := filepath.Dir(cleanBase)
		if parent != cleanBase {
			if st, err := os.Lstat(parent); err == nil && st.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("parent directory symlink traversal blocked: %s", parent)
			}
		}
		if checkLeaf {
			if st, err := os.Lstat(cleanBase); err == nil && st.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing to overwrite symlink: %s", cleanBase)
			}
		}
		return nil
	}

	if st, err := os.Lstat(cleanBase); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("destination root symlink traversal blocked: %s", cleanBase)
	}
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path traversal blocked: %s", targetPath)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	cur := cleanBase
	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		isLeaf := i == len(parts)-1
		if isLeaf && !checkLeaf {
			continue
		}
		if st, err := os.Lstat(cur); err == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("symlink traversal blocked at %s", cur)
			}
			if !isLeaf && !st.IsDir() {
				return fmt.Errorf("parent path is not a directory: %s", cur)
			}
		}
	}
	return nil
}

func partAndStatePaths(targetPath, transferID, relPath string) (partPath, statePath string) {
	dir := filepath.Dir(targetPath)
	safeID := sanitizeFileToken(transferID)
	if relPath == "" {
		base := ".hm-" + safeID
		return filepath.Join(dir, base+".part"), filepath.Join(dir, base+".hmstate")
	}
	h := sha256.Sum256([]byte(relPath))
	base := fmt.Sprintf(".hm-%s-%s", safeID, hex.EncodeToString(h[:8]))
	return filepath.Join(dir, base+".part"), filepath.Join(dir, base+".hmstate")
}

func (e *Executor) receivePath(ctx context.Context, conn net.Conn, msg protocol.TransferInitMsg, onProgress func(protocol.TransferProgressMsg)) protocol.TransferReceiptMsg {
	rec := protocol.TransferReceiptMsg{TransferID: msg.TransferID, RunID: msg.RunID}
	if err := validateDestBasePath(msg.Path); err != nil {
		rec.Error = err.Error()
		_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rec)
		return rec
	}

	// 1. 读取发送端预计算清单帧
	initTyp, initPayload, err := protocol.ReadFrame(conn)
	if err != nil || initTyp != protocol.MsgTransferInit {
		rec.Error = fmt.Sprintf("expected transfer manifest init frame: %v", err)
		return rec
	}
	var srcInit protocol.TransferInitMsg
	if err := json.Unmarshal(initPayload, &srcInit); err != nil {
		rec.Error = fmt.Sprintf("decode transfer manifest: %v", err)
		return rec
	}

	e.txMu.Lock()
	syncEvery := e.syncEveryBytes
	progInterval := e.progressInterval
	e.txMu.Unlock()
	if syncEvery <= 0 {
		syncEvery = defaultSyncEveryBytes
	}
	if progInterval <= 0 {
		progInterval = defaultProgressInterval
	}

	// 2. 幂等回执检查：若该 transfer_id 已提交（例如前次丢 ACK），直接返回已持久化回执不重传！
	if existingRec, ok := e.loadTransferReceipt(msg.TransferID); ok && existingRec.Receipt.OK {
		rc := existingRec.Receipt
		emitTransferProgress(onProgress, msg, model.TransferProgress{
			Type: "transfer_progress", TransferID: msg.TransferID, RouteMode: string(msg.RouteMode),
			Phase: "committed", FilesDone: rc.Files, TotalFiles: rc.Files,
			BytesDone: rc.Bytes, TotalBytes: rc.Bytes, Percent: 100, SHA256: rc.SHA256,
		})
		_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rc)
		return rc
	}

	if msg.MaxBytes > 0 && srcInit.TotalBytes > msg.MaxBytes {
		rec.Error = fmt.Sprintf("transfer size %d exceeds max_bytes %d", srcInit.TotalBytes, msg.MaxBytes)
		_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rec)
		return rec
	}

	// 3. 核对本地断点续传水位，组装回复
	reply := transferResumeReply{
		TransferID:    msg.TransferID,
		ResumeOffsets: make(map[string]int64),
		Completed:     make(map[string]bool),
	}
	prevIndex, hasIndex := e.loadTransferIndexState(msg.TransferID)
	completedFiles := make(map[string]bool)
	if hasIndex && prevIndex.CompletedFiles != nil {
		for k, v := range prevIndex.CompletedFiles {
			if v {
				completedFiles[k] = true
			}
		}
	}

	var completedBytes int64
	var filesDone int
	var completedEntries []protocol.TransferManifestEntry

	for _, ent := range srcInit.Manifest {
		if ent.IsDir {
			continue
		}
		targetPath, err := resolveSafeTargetPath(msg.Path, ent.RelPath)
		if err != nil {
			rec.Error = err.Error()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rec)
			return rec
		}
		if err := verifyNoSymlinkComponents(msg.Path, targetPath, true); err != nil {
			rec.Error = err.Error()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rec)
			return rec
		}

		partPath, sidecarState := partAndStatePaths(targetPath, msg.TransferID, ent.RelPath)

		// P1-3：多文件跳过已存在文件前，强制核验非 symlink、非目录、大小相等且磁盘完整 SHA-256 严格匹配清单
		if completedFiles[ent.RelPath] {
			if ent.SHA256 != "" {
				if fi, serr := os.Lstat(targetPath); serr == nil && fi.Mode()&os.ModeSymlink == 0 && !fi.IsDir() && fi.Size() == ent.Size {
					if diskSum, _, herr := hashFileSHA256(ctx, targetPath); herr == nil && diskSum == ent.SHA256 {
						reply.Completed[ent.RelPath] = true
						completedBytes += ent.Size
						filesDone++
						completedEntries = append(completedEntries, ent)
						continue
					}
				}
			}
			delete(completedFiles, ent.RelPath)
		}

		// P1-3：严格核对 .hmstate 元数据（TransferID / RelPath / TargetPath / Size / SHA256）；
		// 若 .hmstate 存在但冲突或损坏，立即清理旧 .part 与 .hmstate 并从 0 重传，绝不盲目落回 msg.ResumeOffset！
		if _, statErr := os.Lstat(sidecarState); statErr == nil {
			st, ok := loadPartStateFile(sidecarState)
			matched := ok &&
				st.TransferID == msg.TransferID &&
				st.RelPath == ent.RelPath &&
				filepath.Clean(st.TargetPath) == filepath.Clean(targetPath) &&
				st.ExpectedSize == ent.Size &&
				st.ExpectedSHA256 != "" && ent.SHA256 != "" &&
				st.ExpectedSHA256 == ent.SHA256 &&
				st.Offset > 0 && st.Offset <= ent.Size
			if matched {
				if fi, serr := os.Lstat(partPath); serr == nil && fi.Mode()&os.ModeSymlink == 0 && !fi.IsDir() && fi.Size() >= st.Offset {
					reply.ResumeOffsets[ent.RelPath] = st.Offset
					continue
				}
			}
			// 状态冲突或已失效：清理旧断点文件，禁止落入 msg.ResumeOffset 拼脏数据
			_ = os.Remove(partPath)
			_ = os.Remove(sidecarState)
			continue
		}

		// 多文件目录断点续传兜底（#16）：若目标文件已落盘、无未完成 .part 且完整 SHA-256 与源端清单一致，直接跳过重传
		if ent.RelPath != "" && ent.SHA256 != "" {
			if _, perr := os.Lstat(partPath); errors.Is(perr, os.ErrNotExist) {
				if fi, serr := os.Lstat(targetPath); serr == nil && fi.Mode()&os.ModeSymlink == 0 && !fi.IsDir() && fi.Size() == ent.Size {
					if diskSum, _, herr := hashFileSHA256(ctx, targetPath); herr == nil && diskSum == ent.SHA256 {
						reply.Completed[ent.RelPath] = true
						completedFiles[ent.RelPath] = true
						completedBytes += ent.Size
						filesDone++
						completedEntries = append(completedEntries, ent)
						continue
					}
				}
			}
		}

		// 仅在不存在冲突 .hmstate 时，兼容控制面主动下发的单文件 ResumeOffset
		if ent.RelPath == "" && msg.ResumeOffset > 0 && msg.ResumeOffset <= ent.Size {
			if fi, serr := os.Lstat(partPath); serr == nil && fi.Mode()&os.ModeSymlink == 0 && !fi.IsDir() && fi.Size() >= msg.ResumeOffset {
				reply.ResumeOffsets[ent.RelPath] = msg.ResumeOffset
			}
		}
	}

	if err := protocol.WriteJSONFrame(conn, protocol.MsgTransferReady, reply); err != nil {
		rec.Error = fmt.Sprintf("send resume reply: %v", err)
		return rec
	}

	startAt := time.Now()
	lastProgAt := time.Time{}
	var sessionBytesReceived int64
	totalBytesExpected := srcInit.TotalBytes
	totalFilesExpected := srcInit.TotalFiles
	if totalFilesExpected <= 0 {
		for _, m := range srcInit.Manifest {
			if !m.IsDir {
				totalFilesExpected++
			}
		}
	}

	reportProgress := func(phase, lastFile string, curFileBytes int64, force bool) {
		if onProgress == nil {
			return
		}
		now := time.Now()
		if !force && !lastProgAt.IsZero() && now.Sub(lastProgAt) < progInterval {
			return
		}
		lastProgAt = now
		doneBytes := completedBytes + curFileBytes
		if totalBytesExpected > 0 && doneBytes > totalBytesExpected {
			doneBytes = totalBytesExpected
		}
		elapsed := now.Sub(startAt).Seconds()
		var bps, eta, pct float64
		if elapsed > 0.01 && sessionBytesReceived > 0 {
			bps = float64(sessionBytesReceived) / elapsed
			if totalBytesExpected > doneBytes && bps > 0 {
				eta = float64(totalBytesExpected-doneBytes) / bps
			}
		}
		if totalBytesExpected > 0 {
			pct = float64(doneBytes) * 100.0 / float64(totalBytesExpected)
			if pct > 100 {
				pct = 100
			}
		}
		emitTransferProgress(onProgress, msg, model.TransferProgress{
			Type:           "transfer_progress",
			TransferID:     msg.TransferID,
			RouteMode:      string(msg.RouteMode),
			Phase:          phase,
			FilesDone:      filesDone,
			TotalFiles:     totalFilesExpected,
			BytesDone:      doneBytes,
			TotalBytes:     totalBytesExpected,
			BytesPerSecond: bps,
			ETASeconds:     eta,
			Percent:        pct,
			LastFile:       lastFile,
		})
	}

	reportProgress("streaming", filepath.Base(msg.Path), 0, true)

	// 4. 逐文件接收、每 64 MiB fsync、完整回读 SHA-256 校验与原子 rename 提交
	for {
		if ctx.Err() != nil {
			rec.Error = "cancelled"
			return rec
		}
		typ, payload, err := protocol.ReadFrame(conn)
		if err != nil {
			rec.Error = fmt.Sprintf("read transfer frame: %v", err)
			return rec
		}
		if typ == protocol.MsgTransferReceipt {
			var srcSummary protocol.TransferReceiptMsg
			_ = json.Unmarshal(payload, &srcSummary)
			if totalFilesExpected > 0 && filesDone != totalFilesExpected {
				rec.Error = fmt.Sprintf("incomplete file count: got %d want %d", filesDone, totalFilesExpected)
				_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rec)
				return rec
			}
			gotOverall := computeOverallSHA(completedEntries)
			if srcSummary.SHA256 != "" && srcSummary.SHA256 != gotOverall {
				rec.Error = fmt.Sprintf("overall sha256 mismatch: got %s want %s", gotOverall, srcSummary.SHA256)
				_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rec)
				return rec
			}
			rec.OK = true
			rec.Files = filesDone
			rec.Bytes = completedBytes
			rec.SHA256 = gotOverall

			// 先持久化 7 天提交回执，再清除中间状态并回复发送端（即使 ACK 丢失，MsgTransferQuery 仍返回 committed！）
			e.saveTransferReceipt(rec)
			e.removeTransferIndexState(msg.TransferID)

			emitTransferProgress(onProgress, msg, model.TransferProgress{
				Type: "transfer_progress", TransferID: msg.TransferID, RouteMode: string(msg.RouteMode),
				Phase: "committed", FilesDone: filesDone, TotalFiles: totalFilesExpected,
				BytesDone: completedBytes, TotalBytes: totalBytesExpected, Percent: 100, SHA256: gotOverall,
			})
			_ = protocol.WriteJSONFrame(conn, protocol.MsgTransferReceipt, rec)
			return rec
		}
		if typ != protocol.MsgTransferReady {
			rec.Error = "unexpected frame type waiting for file header"
			return rec
		}
		var fm protocol.TransferFileMeta
		if err := json.Unmarshal(payload, &fm); err != nil {
			rec.Error = err.Error()
			return rec
		}
		targetPath, err := resolveSafeTargetPath(msg.Path, fm.RelPath)
		if err != nil {
			rec.Error = err.Error()
			return rec
		}
		// P1-4：创建目录或打开文件前逐段校验父目录及目标不存在符号链接穿越
		if err := verifyNoSymlinkComponents(msg.Path, targetPath, true); err != nil {
			rec.Error = err.Error()
			return rec
		}
		if fm.IsDir {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				rec.Error = err.Error()
				return rec
			}
			continue
		}

		// P1-3：在打开 .part 前即校验文件大小与 MaxBytes 上限（防 ResumeOff==Size 绕过）
		if fm.Size < 0 || fm.ResumeOff < 0 || fm.ResumeOff > fm.Size {
			rec.Error = fmt.Sprintf("invalid file size/resume offset: size=%d resume=%d", fm.Size, fm.ResumeOff)
			return rec
		}
		if msg.MaxBytes > 0 && completedBytes+fm.Size > msg.MaxBytes {
			rec.Error = "transfer exceeded max_bytes"
			return rec
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			rec.Error = err.Error()
			return rec
		}
		if err := verifyNoSymlinkComponents(msg.Path, targetPath, true); err != nil {
			rec.Error = err.Error()
			return rec
		}
		if st, err := os.Lstat(targetPath); err == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				rec.Error = "refusing to overwrite symlink: " + targetPath
				return rec
			}
			if st.IsDir() {
				rec.Error = "refusing to overwrite existing directory with file: " + targetPath
				return rec
			}
		}

		partPath, sidecarState := partAndStatePaths(targetPath, msg.TransferID, fm.RelPath)
		// 末段文件强制 O_NOFOLLOW 防符号链接覆盖攻击
		f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			rec.Error = fmt.Sprintf("open part file %s: %v", partPath, err)
			return rec
		}

		var got int64
		if fm.ResumeOff > 0 {
			fi, serr := f.Stat()
			if serr != nil || fi.Size() < fm.ResumeOff {
				_ = f.Close()
				rec.Error = fmt.Sprintf("resume offset %d exceeds local part size", fm.ResumeOff)
				return rec
			}
			if err := f.Truncate(fm.ResumeOff); err != nil {
				_ = f.Close()
				rec.Error = err.Error()
				return rec
			}
			if _, err := f.Seek(fm.ResumeOff, io.SeekStart); err != nil {
				_ = f.Close()
				rec.Error = err.Error()
				return rec
			}
			got = fm.ResumeOff
		} else {
			if err := f.Truncate(0); err != nil {
				_ = f.Close()
				rec.Error = err.Error()
				return rec
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				_ = f.Close()
				rec.Error = err.Error()
				return rec
			}
		}

		persistCheckpoint := func(offset int64) {
			st := transferPartState{
				TransferID:     msg.TransferID,
				TargetPath:     targetPath,
				PartPath:       partPath,
				RelPath:        fm.RelPath,
				Offset:         offset,
				ExpectedSize:   fm.Size,
				ExpectedSHA256: fm.SHA256,
				TotalBytes:     totalBytesExpected,
				CompletedFiles: completedFiles,
				UpdatedAt:      time.Now().UTC(),
			}
			_ = savePartStateFile(sidecarState, st)
			e.saveTransferIndexState(st)
		}

		cleanupPart := func() {
			_ = os.Remove(partPath)
			_ = os.Remove(sidecarState)
		}

		displayFile := fm.RelPath
		if displayFile == "" {
			displayFile = filepath.Base(targetPath)
		}

		var sinceSync int64
		for got < fm.Size {
			if ctx.Err() != nil {
				// 显式取消时刷盘当前偏移并立即停写
				_ = f.Sync()
				persistCheckpoint(got)
				_ = f.Close()
				rec.Error = "cancelled"
				return rec
			}
			ctyp, cdata, rerr := protocol.ReadFrame(conn)
			if rerr != nil || ctyp != protocol.MsgTransferChunk {
				// 网络断连或中继中断：落盘已写偏移并保留 .part / .hmstate，供恢复后无缝续传！
				_ = f.Sync()
				persistCheckpoint(got)
				_ = f.Close()
				rec.Error = fmt.Sprintf("read chunk error: %v", rerr)
				return rec
			}
			if got+int64(len(cdata)) > fm.Size {
				_ = f.Close()
				cleanupPart()
				rec.Error = "received chunk exceeds declared file size"
				return rec
			}
			if msg.MaxBytes > 0 && completedBytes+got+int64(len(cdata)) > msg.MaxBytes {
				_ = f.Close()
				cleanupPart()
				rec.Error = "transfer exceeded max_bytes"
				return rec
			}
			if _, werr := f.Write(cdata); werr != nil {
				_ = f.Close()
				if isDiskFullError(werr) {
					// 验收红线 7：磁盘写满时报失败并彻底清理临时文件
					cleanupPart()
					e.removeTransferIndexState(msg.TransferID)
				} else {
					persistCheckpoint(got)
				}
				rec.Error = werr.Error()
				return rec
			}
			n := int64(len(cdata))
			got += n
			sinceSync += n
			sessionBytesReceived += n

			if sinceSync >= syncEvery {
				if serr := f.Sync(); serr != nil {
					_ = f.Close()
					if isDiskFullError(serr) {
						cleanupPart()
						e.removeTransferIndexState(msg.TransferID)
					}
					rec.Error = serr.Error()
					return rec
				}
				persistCheckpoint(got)
				sinceSync = 0
			}
			reportProgress("streaming", displayFile, got, false)
		}

		// 读取单文件 SHA-256 确认帧
		atyp, apay, err := protocol.ReadFrame(conn)
		if err != nil || atyp != protocol.MsgTransferAck {
			_ = f.Sync()
			persistCheckpoint(got)
			_ = f.Close()
			rec.Error = "missing file sha256 ack"
			return rec
		}
		var fack struct {
			SHA256 string `json:"sha256"`
		}
		_ = json.Unmarshal(apay, &fack)

		expectedSHA := fm.SHA256
		if expectedSHA == "" {
			expectedSHA = fack.SHA256
		}
		if expectedSHA != "" && fack.SHA256 != "" && expectedSHA != fack.SHA256 {
			_ = f.Close()
			cleanupPart()
			rec.Error = fmt.Sprintf("manifest/ack sha256 conflict for %s", targetPath)
			return rec
		}

		// A-20：全量写完后先 fsync，再从磁盘完整回读计算 SHA-256，校验落盘字节 100% 完整无损
		reportProgress("verifying", displayFile, got, true)
		if err := f.Sync(); err != nil {
			_ = f.Close()
			if isDiskFullError(err) {
				cleanupPart()
				e.removeTransferIndexState(msg.TransferID)
			}
			rec.Error = err.Error()
			return rec
		}
		diskHash, diskBytes, err := hashOpenFileSHA256(f)
		if err != nil {
			_ = f.Close()
			rec.Error = fmt.Sprintf("verify disk sha256: %v", err)
			return rec
		}
		if diskBytes != fm.Size {
			_ = f.Close()
			cleanupPart()
			rec.Error = fmt.Sprintf("disk size mismatch for %s: got %d want %d", targetPath, diskBytes, fm.Size)
			return rec
		}
		if expectedSHA != "" && diskHash != expectedSHA {
			_ = f.Close()
			cleanupPart()
			rec.Error = fmt.Sprintf("file sha256 mismatch for %s: got %s want %s", targetPath, diskHash, expectedSHA)
			return rec
		}
		if fm.Mode != 0 {
			_ = f.Chmod(os.FileMode(fm.Mode) & 0o777)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			rec.Error = err.Error()
			return rec
		}
		if err := f.Close(); err != nil {
			rec.Error = err.Error()
			return rec
		}

		// 再次逐段校验父目录与目标非符号链接后执行同文件系统原子 rename 提交，并 fsync 父目录保证崩溃持久性（P1-4）
		if err := verifyNoSymlinkComponents(msg.Path, targetPath, true); err != nil {
			cleanupPart()
			rec.Error = err.Error()
			return rec
		}
		if err := os.Rename(partPath, targetPath); err != nil {
			cleanupPart()
			rec.Error = err.Error()
			return rec
		}
		if err := lifecycle.SyncDir(filepath.Dir(targetPath)); err != nil {
			rec.Error = fmt.Sprintf("fsync destination dir: %v", err)
			return rec
		}
		_ = os.Remove(sidecarState)

		filesDone++
		completedBytes += fm.Size
		completedFiles[fm.RelPath] = true
		completedEntries = append(completedEntries, protocol.TransferManifestEntry{
			RelPath: fm.RelPath,
			Size:    fm.Size,
			SHA256:  diskHash,
			Mode:    fm.Mode,
		})
		e.saveTransferIndexState(transferPartState{
			TransferID:     msg.TransferID,
			TargetPath:     msg.Path,
			Offset:         completedBytes,
			TotalBytes:     totalBytesExpected,
			CompletedFiles: completedFiles,
			UpdatedAt:      time.Now().UTC(),
		})
	}
}

func emitTransferProgress(fn func(protocol.TransferProgressMsg), msg protocol.TransferInitMsg, prog model.TransferProgress) {
	if fn == nil {
		return
	}
	fn(protocol.TransferProgressMsg{
		TransferID: msg.TransferID,
		RunID:      msg.RunID,
		AttemptID:  msg.AttemptID,
		Progress:   prog,
	})
}

func isDiskFullError(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

func savePartStateFile(path string, st transferPartState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return lifecycle.WriteFileAtomic(path, raw, 0o600)
}

func loadPartStateFile(path string) (transferPartState, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return transferPartState{}, false
	}
	var st transferPartState
	if err := json.Unmarshal(raw, &st); err != nil {
		return transferPartState{}, false
	}
	return st, true
}

func (e *Executor) transferIndexStatePath(transferID string) string {
	return filepath.Join(e.dataDir, "transfers", sanitizeFileToken(transferID)+".hmstate")
}

func (e *Executor) saveTransferIndexState(st transferPartState) {
	if e.dataDir == "" || st.TransferID == "" {
		return
	}
	_ = savePartStateFile(e.transferIndexStatePath(st.TransferID), st)
}

func (e *Executor) loadTransferIndexState(transferID string) (transferPartState, bool) {
	if e.dataDir == "" || transferID == "" {
		return transferPartState{}, false
	}
	return loadPartStateFile(e.transferIndexStatePath(transferID))
}

func (e *Executor) removeTransferIndexState(transferID string) {
	if e.dataDir == "" || transferID == "" {
		return
	}
	_ = os.Remove(e.transferIndexStatePath(transferID))
}

func (e *Executor) transferReceiptPath(transferID string) string {
	return filepath.Join(e.dataDir, "receipts", sanitizeFileToken(transferID)+".json")
}

func (e *Executor) saveTransferReceipt(rec protocol.TransferReceiptMsg) {
	if e.dataDir == "" || rec.TransferID == "" {
		return
	}
	raw, err := json.Marshal(transferReceiptRecord{
		Receipt:     rec,
		CommittedAt: time.Now().UTC(),
	})
	if err != nil {
		return
	}
	_ = lifecycle.WriteFileAtomic(e.transferReceiptPath(rec.TransferID), raw, 0o600)

	now := time.Now()
	e.txMu.Lock()
	shouldClean := now.Sub(e.lastTxCleanup) > 30*time.Minute
	if shouldClean {
		e.lastTxCleanup = now
	}
	e.txMu.Unlock()
	if shouldClean {
		cleanupDirOlderThan(filepath.Join(e.dataDir, "receipts"), receiptLedgerRetention)
		cleanupDirOlderThan(filepath.Join(e.dataDir, "transfers"), receiptLedgerRetention)
	}
}

func (e *Executor) loadTransferReceipt(transferID string) (transferReceiptRecord, bool) {
	if e.dataDir == "" || transferID == "" {
		return transferReceiptRecord{}, false
	}
	raw, err := os.ReadFile(e.transferReceiptPath(transferID))
	if err != nil {
		return transferReceiptRecord{}, false
	}
	var rec transferReceiptRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return transferReceiptRecord{}, false
	}
	return rec, true
}
