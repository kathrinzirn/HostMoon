package domain

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"hostmoon/internal/filesnapshot"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	streamUploadChunkSize   = 1536 * 1024       // 1.5 MiB 原始分块（JSON base64 后约 2 MiB，远低于 4 MiB 控制帧限额）
	streamDownloadChunkSize = 512 * 1024        // 512 KiB 下载分块
	maxStreamUploadBytes    = 512 * 1024 * 1024 // REST 流式上传安全上限 512 MiB
)

func (s *Service) authorizeHostFileOp(caller Caller, hostID string) (*model.Host, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, hostID); err != nil {
		return nil, err
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	if h.Kind != model.HostKindAgent || !h.Modules.Ops {
		return nil, fmt.Errorf("%w: 目标主机未启用运维模块 (ops)", ErrForbidden)
	}
	if s.GW == nil || !s.GW.IsOnline(hostID) {
		return nil, fmt.Errorf("%w: 目标主机当前离线", ErrBadRequest)
	}
	return h, nil
}

// HostFileOp 在单台纳管主机上执行原生 mTLS 文件操作（stat/list/read/write/mkdir/delete），含完整权限校验与审计。
func (s *Service) HostFileOp(ctx context.Context, caller Caller, hostID string, req protocol.FileOpRequest) (protocol.FileOpResponse, error) {
	if _, err := s.authorizeHostFileOp(caller, hostID); err != nil {
		return protocol.FileOpResponse{}, err
	}
	req.Action = strings.TrimSpace(req.Action)
	req.Path = strings.TrimSpace(req.Path)
	if req.Action == "" || req.Path == "" {
		return protocol.FileOpResponse{}, fmt.Errorf("%w: 缺少 action 或 path", ErrBadRequest)
	}

	var resp protocol.FileOpResponse
	var err error
	if req.Action == "read" && (req.WithHash || req.ExpectedSHA256 != "" || caller.Via == "mcp") {
		installID, _ := s.GW.ActiveInstallationID(hostID)
		resp, err = s.readHostFileChunk(ctx, caller, hostID, req)
		if errors.Is(err, errLegacyDownload) {
			resp, err = s.verifyLegacyFileChunk(ctx, caller, hostID, installID, req, resp)
		}
	} else {
		resp, err = s.GW.FileOp(ctx, hostID, req)
	}
	auditAction := "host_file." + req.Action
	if req.Action == "write" && req.Stage != "" && req.Stage != "single" {
		auditAction += "." + req.Stage
	}
	if err != nil {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, auditAction, hostID, req.Path, "error:"+err.Error())
		return resp, err
	}
	if req.Action != "write" || req.Stage != "append" {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, auditAction, hostID, req.Path, "ok")
	}
	return resp, nil
}

// StreamUploadHostFile 将任意大文件流式分块上传至单台纳管主机，并在远端校验整文件 SHA256 后原子落盘。
func (s *Service) StreamUploadHostFile(
	ctx context.Context,
	caller Caller,
	hostID, dstPath string,
	mode uint32,
	expectedSHA256 string,
	createParents bool,
	r io.Reader,
) (protocol.FileOpResponse, error) {
	if _, err := s.authorizeHostFileOp(caller, hostID); err != nil {
		return protocol.FileOpResponse{}, err
	}
	dstPath = strings.TrimSpace(dstPath)
	if dstPath == "" {
		return protocol.FileOpResponse{}, fmt.Errorf("%w: 缺少目标路径 path", ErrBadRequest)
	}
	expectedSHA256 = strings.ToLower(strings.TrimSpace(expectedSHA256))

	var idBytes [10]byte
	_, _ = rand.Read(idBytes[:])
	uploadID := "up_" + hex.EncodeToString(idBytes[:])

	hasher := sha256.New()
	limited := io.LimitReader(r, maxStreamUploadBytes+1)
	buf := make([]byte, streamUploadChunkSize)

	var total int64
	started := false
	aborted := false
	abortUpload := func() {
		if started && !aborted {
			aborted = true
			_, _ = s.GW.FileOp(context.Background(), hostID, protocol.FileOpRequest{
				Action:   "write",
				Path:     dstPath,
				Stage:    "abort",
				UploadID: uploadID,
			})
		}
	}

	for {
		n, rerr := io.ReadFull(limited, buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			abortUpload()
			return protocol.FileOpResponse{}, rerr
		}
		total += int64(n)
		if total > maxStreamUploadBytes {
			abortUpload()
			return protocol.FileOpResponse{}, fmt.Errorf("%w: 上传文件超过 %d 字节上限", ErrBadRequest, maxStreamUploadBytes)
		}
		chunk := buf[:n]
		_, _ = hasher.Write(chunk)
		isEOF := errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF)

		if !started && isEOF {
			// 单块即可完成：直接原子写入
			gotHash := hex.EncodeToString(hasher.Sum(nil))
			if expectedSHA256 != "" && expectedSHA256 != gotHash {
				return protocol.FileOpResponse{}, fmt.Errorf("%w: SHA256 不匹配 (got=%s want=%s)", ErrBadRequest, gotHash, expectedSHA256)
			}
			resp, err := s.GW.FileOp(ctx, hostID, protocol.FileOpRequest{
				Action:         "write",
				Path:           dstPath,
				Stage:          "single",
				Data:           chunk,
				Mode:           mode,
				CreateParents:  createParents,
				ExpectedSHA256: gotHash,
			})
			if err != nil {
				s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host_file.upload", hostID, dstPath, "error:"+err.Error())
				return resp, err
			}
			s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host_file.upload", hostID, dstPath, fmt.Sprintf("ok:%dB", resp.Size))
			return resp, nil
		}

		if !started {
			started = true
			if _, err := s.GW.FileOp(ctx, hostID, protocol.FileOpRequest{
				Action:        "write",
				Path:          dstPath,
				Stage:         "begin",
				UploadID:      uploadID,
				Data:          chunk,
				Mode:          mode,
				CreateParents: createParents,
			}); err != nil {
				s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host_file.upload", hostID, dstPath, "error:"+err.Error())
				return protocol.FileOpResponse{}, err
			}
			continue
		}

		if !isEOF {
			if _, err := s.GW.FileOp(ctx, hostID, protocol.FileOpRequest{
				Action:   "write",
				Path:     dstPath,
				Stage:    "append",
				UploadID: uploadID,
				Offset:   total - int64(n),
				Data:     chunk,
			}); err != nil {
				abortUpload()
				s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host_file.upload", hostID, dstPath, "error:"+err.Error())
				return protocol.FileOpResponse{}, err
			}
			continue
		}

		// 最后一块（可能为 0 字节）：校验整文件 SHA256 并原子 commit
		gotHash := hex.EncodeToString(hasher.Sum(nil))
		if expectedSHA256 != "" && expectedSHA256 != gotHash {
			abortUpload()
			return protocol.FileOpResponse{}, fmt.Errorf("%w: SHA256 不匹配 (got=%s want=%s)", ErrBadRequest, gotHash, expectedSHA256)
		}
		resp, err := s.GW.FileOp(ctx, hostID, protocol.FileOpRequest{
			Action:         "write",
			Path:           dstPath,
			Stage:          "commit",
			UploadID:       uploadID,
			Offset:         total - int64(n),
			Data:           chunk,
			Mode:           mode,
			ExpectedSHA256: gotHash,
		})
		if err != nil {
			abortUpload()
			s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host_file.upload", hostID, dstPath, "error:"+err.Error())
			return resp, err
		}
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host_file.upload", hostID, dstPath, fmt.Sprintf("ok:%dB", resp.Size))
		return resp, nil
	}
}

const maxHostFileChunk = 1 << 20

var errLegacyDownload = errors.New("旧版 Agent 的分块需要服务端校验整文件版本")

func checkFileChunk(resp protocol.FileOpResponse, offset int64, limit int) error {
	n := int64(len(resp.Data))
	if !resp.OK || !resp.Exists || resp.IsDir || resp.Offset != offset || resp.Size < offset ||
		n != min(int64(limit), resp.Size-offset) || resp.EOF != (offset+n == resp.Size) {
		return filesnapshot.ErrChanged
	}
	sum := sha256.Sum256(resp.Data)
	if resp.SHA256 != hex.EncodeToString(sum[:]) {
		return errors.New("收到的 Agent 分块 SHA-256 校验失败")
	}
	return nil
}

// readHostFileChunk 的调用者须先通过 authorizeHostFileOp。新 Agent 按版本校验并返回分块。
// 旧 Agent 忽略 with_hash。单次可读回时在服务端切片，否则由调用方校验页索引或流式摘要。
func (s *Service) readHostFileChunk(ctx context.Context, caller Caller, hostID string, req protocol.FileOpRequest) (protocol.FileOpResponse, error) {
	var zero protocol.FileOpResponse
	want, err := filesnapshot.ExpectedSHA256(req.ExpectedSHA256, req.Offset)
	if err != nil {
		return zero, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	req.WithHash, req.ExpectedSHA256 = true, want
	if req.MaxBytes <= 0 {
		req.MaxBytes = 256 << 10
	}
	req.MaxBytes = min(req.MaxBytes, maxHostFileChunk)
	var resp protocol.FileOpResponse
	for {
		resp, err = s.GW.FileOp(ctx, hostID, req)
		if err != nil {
			if want != "" && resp.Error != "" && !strings.Contains(resp.Error, "offset=0") {
				return zero, fmt.Errorf("%w: %v", filesnapshot.ErrChanged, err)
			}
			return zero, err
		}
		if !resp.HashPending {
			break
		}
		// 允许慢盘或超大文件分多次 RPC 生成索引，同时避免异常 Agent 令服务端空转。
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if _, err := s.authorizeHostFileOp(caller, hostID); err != nil {
			return zero, err
		}
		// hm:if mcp
		if err := s.RecheckMCPSource(caller); err != nil {
			return zero, err
		}
		// hm:end
	}
	if err := checkFileChunk(resp, req.Offset, req.MaxBytes); err != nil {
		return zero, err
	}
	if resp.FileSHA256 == "" {
		if resp.Size > maxHostFileChunk {
			// 原始分块只交给内部校验器，不得在校验成功前返回给调用方。
			return resp, errLegacyDownload
		}
		if req.Offset != 0 || !resp.EOF {
			resp, err = s.GW.FileOp(ctx, hostID, protocol.FileOpRequest{Action: "read", Path: req.Path, MaxBytes: maxHostFileChunk})
			if err != nil {
				return zero, err
			}
			if err := checkFileChunk(resp, 0, maxHostFileChunk); err != nil {
				return zero, err
			}
			if !resp.EOF || req.Offset > resp.Size {
				return zero, filesnapshot.ErrChanged
			}
		}
		resp.FileSHA256 = resp.SHA256
		resp.Offset = req.Offset
		end := min(req.Offset+int64(req.MaxBytes), resp.Size)
		resp.Data = resp.Data[req.Offset:end]
		resp.EOF = end == resp.Size
		sum := sha256.Sum256(resp.Data)
		resp.SHA256 = hex.EncodeToString(sum[:])
	}
	got, err := filesnapshot.ExpectedSHA256(resp.FileSHA256, 0)
	if err != nil || got == "" || (want != "" && got != want) || (req.Offset == 0 && resp.EOF && got != resp.SHA256) {
		return zero, filesnapshot.ErrChanged
	}
	// hm:if mcp
	if err := s.RecheckMCPSource(caller); err != nil {
		return zero, err
	}
	// hm:end
	return resp, nil
}

// StreamDownloadHostFile 先确定整文件版本再发送响应头。HTTP 另做流式整文件校验，
// 旧 Agent 即使不能绑定单块版本，也只有在最终摘要一致时才发送尾块、满足 Content-Length。
func (s *Service) StreamDownloadHostFile(
	ctx context.Context,
	caller Caller,
	hostID, srcPath string,
	onMeta func(meta protocol.FileOpResponse),
	w io.Writer,
) error {
	if _, err := s.authorizeHostFileOp(caller, hostID); err != nil {
		return err
	}
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return fmt.Errorf("%w: 缺少源路径 path", ErrBadRequest)
	}
	req := protocol.FileOpRequest{Action: "read", Path: srcPath, MaxBytes: streamDownloadChunkSize}
	chunk, err := s.readHostFileChunk(ctx, caller, hostID, req)
	legacy := errors.Is(err, errLegacyDownload)
	meta := chunk
	if legacy {
		meta, err = s.GW.FileOp(ctx, hostID, protocol.FileOpRequest{Action: "stat", Path: srcPath, WithHash: true})
		if err == nil {
			chunk, err = s.GW.FileOp(ctx, hostID, req)
		}
	} else {
		meta.Data, meta.SHA256 = nil, chunk.FileSHA256
	}
	if err != nil {
		// 保持原有 HTTP 404 语义，成功路径避免额外的 stat 全文件校验。
		if ctx.Err() == nil {
			if stat, statErr := s.GW.FileOp(ctx, hostID, protocol.FileOpRequest{Action: "stat", Path: srcPath}); statErr == nil && stat.OK && !stat.Exists {
				return fmt.Errorf("%w: 远端文件不存在", ErrNotFound)
			}
		}
		return err
	}
	if !meta.Exists || meta.IsDir || meta.SHA256 == "" {
		return filesnapshot.ErrChanged
	}
	req.ExpectedSHA256 = meta.SHA256
	digest := sha256.New()
	for {
		if err != nil {
			return err
		}
		if chunk.Size != meta.Size {
			return filesnapshot.ErrChanged
		}
		if legacy {
			if err := checkFileChunk(chunk, req.Offset, req.MaxBytes); err != nil {
				return err
			}
		}
		_, _ = digest.Write(chunk.Data)
		if chunk.EOF && hex.EncodeToString(digest.Sum(nil)) != meta.SHA256 {
			return filesnapshot.ErrChanged
		}
		if req.Offset == 0 && onMeta != nil {
			onMeta(meta)
		}
		if len(chunk.Data) > 0 {
			n, err := w.Write(chunk.Data)
			if err != nil {
				return err
			}
			if n != len(chunk.Data) {
				return io.ErrShortWrite
			}
			req.Offset += int64(n)
		}
		if chunk.EOF {
			break
		}
		if legacy {
			chunk, err = s.GW.FileOp(ctx, hostID, req)
		} else {
			chunk, err = s.readHostFileChunk(ctx, caller, hostID, req)
		}
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host_file.download", hostID, srcPath, fmt.Sprintf("ok:%dB", req.Offset))
	return nil
}
