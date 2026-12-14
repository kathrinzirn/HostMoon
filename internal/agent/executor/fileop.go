package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"hostmoon/internal/filesnapshot"
	"hostmoon/pkg/protocol"
)

const (
	MaxFileOpReadBytes  = 1 * 1024 * 1024 // 单次 read 上限 1 MiB
	MaxFileOpWriteBytes = 2 * 1024 * 1024 // 单次 write 原始载荷上限 2 MiB（JSON base64 后 < 4 MiB 控制帧限额）
	maxFileOpListCount  = 500
	autoHashSizeLimit   = 64 * 1024 * 1024
)

var validUploadIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)

func validateAbsFilePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", errors.New("文件路径为空或包含非法空字节")
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("文件路径必须为绝对路径")
	}
	return filepath.Clean(p), nil
}

func partFilePath(targetPath, uploadID string) (string, error) {
	if !validUploadIDRe.MatchString(uploadID) {
		return "", errors.New("upload_id 格式无效（需为 4~64 位字母数字或 _-）")
	}
	dir := filepath.Dir(targetPath)
	return filepath.Join(dir, ".hostmoon-upload-"+uploadID+".part"), nil
}

func hashFilePathSHA256(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// HandleFileOp 以纯 Go 零 Shell 注入方式在 Agent 本机执行单机文件读写、分块原子上传、列目录与安全删除。
func HandleFileOp(req protocol.FileOpRequest) protocol.FileOpResponse {
	cleanPath, err := validateAbsFilePath(req.Path)
	if err != nil {
		return protocol.FileOpResponse{Error: err.Error()}
	}

	switch req.Action {
	case "stat":
		fi, err := os.Stat(cleanPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return protocol.FileOpResponse{OK: true, Path: cleanPath, Exists: false}
			}
			return protocol.FileOpResponse{Error: err.Error()}
		}
		resp := protocol.FileOpResponse{
			OK:      true,
			Path:    cleanPath,
			Exists:  true,
			IsDir:   fi.IsDir(),
			Size:    fi.Size(),
			Mode:    fmt.Sprintf("%04o", fi.Mode().Perm()),
			ModTime: fi.ModTime().Unix(),
		}
		if fi.Mode().IsRegular() && (req.WithHash || fi.Size() <= autoHashSizeLimit) {
			if digest, _, herr := hashFilePathSHA256(cleanPath); herr == nil {
				resp.SHA256 = digest
			}
		}
		return resp

	case "list":
		dirEntries, err := os.ReadDir(cleanPath)
		if err != nil {
			return protocol.FileOpResponse{Error: err.Error()}
		}
		entries := make([]protocol.FileOpEntry, 0, min(len(dirEntries), maxFileOpListCount))
		for _, de := range dirEntries {
			fi, ierr := de.Info()
			if ierr != nil {
				continue
			}
			entries = append(entries, protocol.FileOpEntry{
				Name:    de.Name(),
				Path:    filepath.Join(cleanPath, de.Name()),
				IsDir:   fi.IsDir(),
				Size:    fi.Size(),
				Mode:    fmt.Sprintf("%04o", fi.Mode().Perm()),
				ModTime: fi.ModTime().Unix(),
			})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			return entries[i].Name < entries[j].Name
		})
		if len(entries) > maxFileOpListCount {
			entries = entries[:maxFileOpListCount]
		}
		return protocol.FileOpResponse{
			OK:      true,
			Path:    cleanPath,
			Exists:  true,
			IsDir:   true,
			Entries: entries,
		}

	case "read":
		if req.Offset < 0 {
			return protocol.FileOpResponse{Error: "offset 不能为负数"}
		}
		maxB := req.MaxBytes
		if maxB <= 0 {
			maxB = 256 * 1024
		}
		if maxB > MaxFileOpReadBytes {
			maxB = MaxFileOpReadBytes
		}
		if req.WithHash || req.ExpectedSHA256 != "" {
			// 网关单次 RPC 上限 30 秒。大文件可在下次请求中继续构建索引。
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			chunk, err := filesnapshot.Read(ctx, cleanPath, req.Offset, maxB, req.ExpectedSHA256)
			if errors.Is(err, context.DeadlineExceeded) {
				return protocol.FileOpResponse{OK: true, HashPending: true}
			}
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			sum := sha256.Sum256(chunk.Data)
			return protocol.FileOpResponse{
				OK: true, Path: cleanPath, Exists: true, Size: chunk.Size,
				Mode: fmt.Sprintf("%04o", chunk.Mode), ModTime: chunk.ModTime,
				Offset: req.Offset, EOF: req.Offset+int64(len(chunk.Data)) == chunk.Size,
				Data: chunk.Data, SHA256: hex.EncodeToString(sum[:]), FileSHA256: chunk.SHA256,
			}
		}
		// 兼容旧控制面按偏移读取文本片段的请求，版本化下载由 with_hash 显式启用。
		f, err := os.Open(cleanPath)
		if err != nil {
			return protocol.FileOpResponse{Error: err.Error()}
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return protocol.FileOpResponse{Error: err.Error()}
		}
		if fi.IsDir() {
			return protocol.FileOpResponse{Error: "目标路径是目录，请使用 list 操作"}
		}
		if req.Offset > 0 {
			if _, err = f.Seek(req.Offset, io.SeekStart); err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
		}
		buf := make([]byte, maxB)
		n, rerr := io.ReadFull(f, buf)
		eof := false
		if rerr != nil {
			if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
				eof = true
			} else {
				return protocol.FileOpResponse{Error: rerr.Error()}
			}
		}
		chunk := buf[:n]
		if !eof && req.Offset+int64(n) >= fi.Size() {
			eof = true
		}
		sum := sha256.Sum256(chunk)
		return protocol.FileOpResponse{
			OK:      true,
			Path:    cleanPath,
			Exists:  true,
			Size:    fi.Size(),
			Mode:    fmt.Sprintf("%04o", fi.Mode().Perm()),
			ModTime: fi.ModTime().Unix(),
			Offset:  req.Offset,
			EOF:     eof,
			Data:    chunk,
			SHA256:  hex.EncodeToString(sum[:]),
		}

	case "write":
		if len(req.Data) > MaxFileOpWriteBytes {
			return protocol.FileOpResponse{Error: fmt.Sprintf("单次写入数据超出 %d 字节上限，请使用分块上传", MaxFileOpWriteBytes)}
		}
		mode := os.FileMode(req.Mode & 0o777)
		if mode == 0 {
			mode = 0o644
		}
		stage := strings.TrimSpace(req.Stage)
		if stage == "" {
			stage = "single"
		}
		parentDir := filepath.Dir(cleanPath)
		if req.CreateParents {
			if err := os.MkdirAll(parentDir, 0o755); err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
		}

		switch stage {
		case "abort":
			partPath, err := partFilePath(cleanPath, req.UploadID)
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			_ = os.Remove(partPath)
			return protocol.FileOpResponse{OK: true, Path: cleanPath}

		case "single":
			tmp, err := os.CreateTemp(parentDir, ".hostmoon-write-*.tmp")
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			tmpPath := tmp.Name()
			cleanup := true
			defer func() {
				if cleanup {
					_ = os.Remove(tmpPath)
				}
			}()
			if _, err := tmp.Write(req.Data); err != nil {
				_ = tmp.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if err := tmp.Chmod(mode); err != nil {
				_ = tmp.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if err := tmp.Sync(); err != nil {
				_ = tmp.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if err := tmp.Close(); err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			sum := sha256.Sum256(req.Data)
			gotHash := hex.EncodeToString(sum[:])
			if want := strings.ToLower(strings.TrimSpace(req.ExpectedSHA256)); want != "" && want != gotHash {
				return protocol.FileOpResponse{Error: fmt.Sprintf("SHA256 校验失败: got=%s want=%s", gotHash, want)}
			}
			if err := os.Rename(tmpPath, cleanPath); err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			cleanup = false
			return protocol.FileOpResponse{
				OK:      true,
				Path:    cleanPath,
				Exists:  true,
				Size:    int64(len(req.Data)),
				Written: int64(len(req.Data)),
				Mode:    fmt.Sprintf("%04o", mode),
				SHA256:  gotHash,
			}

		case "begin":
			partPath, err := partFilePath(cleanPath, req.UploadID)
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			f, err := os.OpenFile(partPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			n, werr := f.Write(req.Data)
			cerr := f.Close()
			if werr != nil {
				_ = os.Remove(partPath)
				return protocol.FileOpResponse{Error: werr.Error()}
			}
			if cerr != nil {
				_ = os.Remove(partPath)
				return protocol.FileOpResponse{Error: cerr.Error()}
			}
			return protocol.FileOpResponse{
				OK:      true,
				Path:    cleanPath,
				Offset:  int64(n),
				Written: int64(n),
				Size:    int64(n),
			}

		case "append":
			partPath, err := partFilePath(cleanPath, req.UploadID)
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			f, err := os.OpenFile(partPath, os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			fi, err := f.Stat()
			if err != nil {
				_ = f.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if req.Offset > 0 && req.Offset != fi.Size() {
				_ = f.Close()
				return protocol.FileOpResponse{Error: fmt.Sprintf("分片偏移不连续: offset=%d current_size=%d", req.Offset, fi.Size())}
			}
			if _, err = f.Seek(0, io.SeekEnd); err != nil {
				_ = f.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			n, werr := f.Write(req.Data)
			cerr := f.Close()
			if werr != nil {
				return protocol.FileOpResponse{Error: werr.Error()}
			}
			if cerr != nil {
				return protocol.FileOpResponse{Error: cerr.Error()}
			}
			newSize := fi.Size() + int64(n)
			return protocol.FileOpResponse{
				OK:      true,
				Path:    cleanPath,
				Offset:  newSize,
				Written: int64(n),
				Size:    newSize,
			}

		case "commit":
			partPath, err := partFilePath(cleanPath, req.UploadID)
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			f, err := os.OpenFile(partPath, os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
			if err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if len(req.Data) > 0 {
				fi, serr := f.Stat()
				if serr != nil {
					_ = f.Close()
					return protocol.FileOpResponse{Error: serr.Error()}
				}
				if req.Offset > 0 && req.Offset != fi.Size() {
					_ = f.Close()
					return protocol.FileOpResponse{Error: fmt.Sprintf("尾片偏移不连续: offset=%d current_size=%d", req.Offset, fi.Size())}
				}
				if _, serr = f.Seek(0, io.SeekEnd); serr != nil {
					_ = f.Close()
					return protocol.FileOpResponse{Error: serr.Error()}
				}
				if _, werr := f.Write(req.Data); werr != nil {
					_ = f.Close()
					return protocol.FileOpResponse{Error: werr.Error()}
				}
			}
			if _, err = f.Seek(0, io.SeekStart); err != nil {
				_ = f.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			h := sha256.New()
			totalSize, err := io.Copy(h, f)
			if err != nil {
				_ = f.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			gotHash := hex.EncodeToString(h.Sum(nil))
			if want := strings.ToLower(strings.TrimSpace(req.ExpectedSHA256)); want != "" && want != gotHash {
				_ = f.Close()
				_ = os.Remove(partPath)
				return protocol.FileOpResponse{Error: fmt.Sprintf("SHA256 校验失败，已清理临时分片: got=%s want=%s", gotHash, want)}
			}
			if err := f.Chmod(mode); err != nil {
				_ = f.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if err := f.Sync(); err != nil {
				_ = f.Close()
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if err := f.Close(); err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			if err := os.Rename(partPath, cleanPath); err != nil {
				return protocol.FileOpResponse{Error: err.Error()}
			}
			return protocol.FileOpResponse{
				OK:      true,
				Path:    cleanPath,
				Exists:  true,
				Size:    totalSize,
				Written: int64(len(req.Data)),
				Mode:    fmt.Sprintf("%04o", mode),
				SHA256:  gotHash,
			}

		default:
			return protocol.FileOpResponse{Error: fmt.Sprintf("不支持的写入阶段 stage=%q", stage)}
		}

	case "mkdir":
		mode := os.FileMode(req.Mode & 0o777)
		if mode == 0 {
			mode = 0o755
		}
		if err := os.MkdirAll(cleanPath, mode); err != nil {
			return protocol.FileOpResponse{Error: err.Error()}
		}
		return protocol.FileOpResponse{OK: true, Path: cleanPath, Exists: true, IsDir: true, Mode: fmt.Sprintf("%04o", mode)}

	case "delete":
		if cleanPath == "/" || cleanPath == "/etc" || cleanPath == "/usr" || cleanPath == "/var" || cleanPath == "/bin" || cleanPath == "/sbin" || cleanPath == "/opt" || cleanPath == "/root" || cleanPath == "/home" {
			return protocol.FileOpResponse{Error: "拒绝删除关键系统根目录"}
		}
		if err := os.Remove(cleanPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return protocol.FileOpResponse{OK: true, Path: cleanPath, Exists: false}
			}
			return protocol.FileOpResponse{Error: err.Error()}
		}
		return protocol.FileOpResponse{OK: true, Path: cleanPath, Exists: false}

	default:
		return protocol.FileOpResponse{Error: fmt.Sprintf("不支持的文件操作 action=%q", req.Action)}
	}
}
