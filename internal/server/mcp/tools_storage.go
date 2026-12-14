package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

const (
	metaBackupSnapshotTTL    = 5 * time.Minute
	maxMetaBackupSnapshots   = 4
	defaultMetaBackupChunkSz = 512 << 10
	maxMetaBackupChunkSz     = 2 << 20
)

type metaBackupSnapshot struct {
	ID        string
	Path      string
	Size      int64
	SHA256    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

func storageTools() []toolDef {
	return []toolDef{
		{
			Name:     "storage_retention_manage",
			MinScope: model.ScopeReadOnly,
			Description: "存储治理与数据保留全量工具：查询全集群/单机磁盘分片占用与有效保留期（get_usage）、" +
				"读写全局默认保留策略（get_retention / set_retention）、读写单机保留覆写（get_host_retention / set_host_retention）、" +
				"立即执行超期分片回收（enforce_retention）以及在线一致性元库热备份（backup_meta，支持分块 base64 + snapshot_id 一致性校验或 output_path 落盘）。" +
				"写操作与热备份需 admin_full 权限。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"refresh": map[string]any{"type": "boolean", "description": "get_usage 可选。true 立即重新核算已落盘文件，默认复用 60 秒内的磁盘快照。均不强制刷盘，scanned_at_ms 为扫描完成时间，ingest 实时读取。"},
					"action": map[string]any{
						"type": "string",
						"enum": []string{
							"get_usage",
							"get_retention",
							"set_retention",
							"get_host_retention",
							"set_host_retention",
							"enforce_retention",
							"backup_meta",
						},
					},
					"host_id": map[string]any{"type": "string", "description": "单机保留策略目标主机 ID"},
					"policy": map[string]any{
						"type":        "object",
						"description": "全局保留策略（default_metrics_keep_days / default_network_keep_days / host_overrides）或单机覆写（metrics_keep_days / network_keep_days，0 或 null 表示继承全局）",
					},
					"snapshot_id": map[string]any{"type": "string", "description": "backup_meta 续传分块时传入首次返回的 snapshot_id 以确保同一一致性快照"},
					"offset":      map[string]any{"type": "integer", "description": "backup_meta 分块读取起始字节偏移（默认 0）"},
					"max_bytes":   map[string]any{"type": "integer", "description": "backup_meta 单次分块最大字节数（默认 524288，上限 2097152）"},
					"output_path": map[string]any{"type": "string", "description": "backup_meta 可选：直接将一致性热备 SQLite 写入控制面指定绝对路径并返回大小与 SHA-256"},
					"release":     map[string]any{"type": "boolean", "description": "backup_meta 可选：设为 true 立即释放指定 snapshot_id 临时快照"},
				},
			},
		},
	}
}

func (s *Server) handleStorageRetentionManage(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action     string          `json:"action"`
		Refresh    bool            `json:"refresh"`
		HostID     string          `json:"host_id"`
		Policy     json.RawMessage `json:"policy"`
		SnapshotID string          `json:"snapshot_id"`
		Offset     int64           `json:"offset"`
		MaxBytes   int             `json:"max_bytes"`
		OutputPath string          `json:"output_path"`
		Release    bool            `json:"release"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "get_usage":
		return wrapErr(s.svc.StorageUsageOverview(ctx, caller, a.Refresh))

	case "get_retention":
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeReadOnly); err != nil {
			return wrapErr(nil, err)
		}
		return s.svc.GetStorageRetention(), false

	case "set_retention":
		var req model.StorageRetentionConfig
		if len(a.Policy) == 0 || string(a.Policy) == "null" {
			return wrapErr(nil, errors.New("policy is required"))
		}
		if err := json.Unmarshal(a.Policy, &req); err != nil {
			return wrapErr(nil, err)
		}
		updated, err := s.svc.UpdateStorageRetention(caller, req)
		return wrapErr(updated, err)

	case "get_host_retention":
		hostID := strings.TrimSpace(a.HostID)
		if !model.ValidID(hostID) {
			return wrapErr(nil, errors.New("invalid host id"))
		}
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, hostID); err != nil {
			return wrapErr(nil, err)
		}
		cfg := s.svc.GetStorageRetention()
		effM, effN, customM, customN := cfg.EffectiveForHost(hostID)
		ov := cfg.HostOverrides[hostID]
		return map[string]any{
			"host_id":                   hostID,
			"default_metrics_keep_days": cfg.DefaultMetricsKeepDays,
			"default_network_keep_days": cfg.DefaultNetworkKeepDays,
			"metrics_keep_days":         ov.MetricsKeepDays,
			"network_keep_days":         ov.NetworkKeepDays,
			"effective_metrics_days":    effM,
			"effective_network_days":    effN,
			"custom_metrics":            customM,
			"custom_network":            customN,
		}, false

	case "set_host_retention":
		hostID := strings.TrimSpace(a.HostID)
		if !model.ValidID(hostID) {
			return wrapErr(nil, errors.New("invalid host id"))
		}
		var req model.HostRetentionPolicy
		if len(a.Policy) > 0 && string(a.Policy) != "null" {
			if err := json.Unmarshal(a.Policy, &req); err != nil {
				return wrapErr(nil, err)
			}
		}
		updated, err := s.svc.UpdateHostStorageRetention(caller, hostID, req)
		if err != nil {
			return wrapErr(nil, err)
		}
		if caller.IsHostScoped() {
			scoped := updated
			scoped.HostOverrides = map[string]model.HostRetentionPolicy{}
			if ov, ok := updated.HostOverrides[hostID]; ok {
				scoped.HostOverrides[hostID] = ov
			}
			return scoped, false
		}
		return updated, false

	case "enforce_retention":
		reclaimed, removed, err := s.svc.EnforceStorageRetention(caller)
		return wrapErr(map[string]any{
			"reclaimed_bytes": reclaimed,
			"removed_files":   removed,
		}, err)

	case "backup_meta":
		return s.runMetaBackup(ctx, caller, a.SnapshotID, a.Offset, a.MaxBytes, a.OutputPath, a.Release)
	}
	return map[string]any{"error": "unsupported storage action: " + a.Action}, true
}

func (s *Server) runMetaBackup(ctx context.Context, caller domain.Caller, snapshotID string, offset int64, maxBytes int, outputPath string, release bool) (any, bool) {
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return wrapErr(nil, err)
	}
	snapshotID = strings.TrimSpace(snapshotID)
	outputPath = strings.TrimSpace(outputPath)

	if release {
		if snapshotID == "" {
			return wrapErr(nil, errors.New("snapshot_id is required when release=true"))
		}
		s.backupMu.Lock()
		if snap, ok := s.backupSnapshots[snapshotID]; ok {
			_ = os.Remove(snap.Path)
			delete(s.backupSnapshots, snapshotID)
		}
		s.backupMu.Unlock()
		return map[string]any{"released": true, "snapshot_id": snapshotID}, false
	}

	if outputPath != "" {
		if !filepath.IsAbs(outputPath) {
			return wrapErr(nil, errors.New("output_path must be an absolute path"))
		}
		cleanOut := filepath.Clean(outputPath)
		if err := os.MkdirAll(filepath.Dir(cleanOut), 0o750); err != nil {
			return wrapErr(nil, err)
		}
		tmp := cleanOut + fmt.Sprintf(".tmp-%d", time.Now().UnixNano())
		defer os.Remove(tmp)
		if err := s.svc.Meta.BackupTo(ctx, tmp); err != nil {
			return wrapErr(nil, err)
		}
		size, sumHex, err := fileSizeAndSHA256(tmp)
		if err != nil {
			return wrapErr(nil, err)
		}
		if err := os.Chmod(tmp, 0o600); err != nil {
			return wrapErr(nil, err)
		}
		if err := os.Rename(tmp, cleanOut); err != nil {
			return wrapErr(nil, err)
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "backup.meta", "hostmoon.db", fmt.Sprintf("output_path=%s size=%d", cleanOut, size), "ok")
		return map[string]any{
			"filename":    "hostmoon-meta.db",
			"output_path": cleanOut,
			"size_bytes":  size,
			"sha256":      sumHex,
			"eof":         true,
		}, false
	}

	if offset < 0 {
		return wrapErr(nil, errors.New("offset must be >= 0"))
	}
	if maxBytes <= 0 {
		maxBytes = defaultMetaBackupChunkSz
	}
	if maxBytes > maxMetaBackupChunkSz {
		maxBytes = maxMetaBackupChunkSz
	}

	now := time.Now().UTC()
	var snap *metaBackupSnapshot

	s.backupMu.Lock()
	for id, old := range s.backupSnapshots {
		if now.After(old.ExpiresAt) {
			_ = os.Remove(old.Path)
			delete(s.backupSnapshots, id)
		}
	}
	if snapshotID != "" {
		if existing, ok := s.backupSnapshots[snapshotID]; ok {
			existing.ExpiresAt = now.Add(metaBackupSnapshotTTL)
			cp := *existing
			snap = &cp
		} else {
			s.backupMu.Unlock()
			return wrapErr(nil, errors.New("snapshot_id expired or not found; omit snapshot_id to create a new backup snapshot"))
		}
	}
	s.backupMu.Unlock()

	if snap == nil {
		var idBuf [8]byte
		_, _ = rand.Read(idBuf[:])
		newID := "bk_" + hex.EncodeToString(idBuf[:])
		tmp := filepath.Join(os.TempDir(), fmt.Sprintf("hostmoon-mcp-backup-%s.db", newID))
		if err := s.svc.Meta.BackupTo(ctx, tmp); err != nil {
			_ = os.Remove(tmp)
			return wrapErr(nil, err)
		}
		_ = os.Chmod(tmp, 0o600)
		size, sumHex, err := fileSizeAndSHA256(tmp)
		if err != nil {
			_ = os.Remove(tmp)
			return wrapErr(nil, err)
		}
		entry := &metaBackupSnapshot{
			ID:        newID,
			Path:      tmp,
			Size:      size,
			SHA256:    sumHex,
			CreatedAt: now,
			ExpiresAt: now.Add(metaBackupSnapshotTTL),
		}
		s.backupMu.Lock()
		for len(s.backupSnapshots) >= maxMetaBackupSnapshots {
			var oldestID string
			var oldestTime time.Time
			for id, item := range s.backupSnapshots {
				if oldestID == "" || item.CreatedAt.Before(oldestTime) {
					oldestID = id
					oldestTime = item.CreatedAt
				}
			}
			if oldestID == "" {
				break
			}
			_ = os.Remove(s.backupSnapshots[oldestID].Path)
			delete(s.backupSnapshots, oldestID)
		}
		s.backupSnapshots[newID] = entry
		s.backupMu.Unlock()
		cp := *entry
		snap = &cp
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "backup.meta", "hostmoon.db", fmt.Sprintf("snapshot_id=%s size=%d", newID, size), "ok")
	}

	if offset > snap.Size {
		return wrapErr(nil, fmt.Errorf("offset %d exceeds backup size %d", offset, snap.Size))
	}
	f, err := os.Open(snap.Path)
	if err != nil {
		return wrapErr(nil, err)
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return wrapErr(nil, err)
	}
	buf := make([]byte, maxBytes)
	n, rerr := io.ReadFull(f, buf)
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		return wrapErr(nil, rerr)
	}
	chunk := buf[:n]
	nextOffset := offset + int64(n)
	eof := nextOffset >= snap.Size
	chunkSum := sha256.Sum256(chunk)

	if eof {
		s.backupMu.Lock()
		if cur, ok := s.backupSnapshots[snap.ID]; ok {
			_ = os.Remove(cur.Path)
			delete(s.backupSnapshots, snap.ID)
		}
		s.backupMu.Unlock()
	}

	return map[string]any{
		"filename":     "hostmoon-meta.db",
		"snapshot_id":  snap.ID,
		"size_bytes":   snap.Size,
		"sha256":       snap.SHA256,
		"offset":       offset,
		"bytes_read":   n,
		"next_offset":  nextOffset,
		"eof":          eof,
		"encoding":     "base64",
		"chunk_sha256": hex.EncodeToString(chunkSum[:]),
		"content":      base64.StdEncoding.EncodeToString(chunk),
		"expires_at":   snap.ExpiresAt,
	}, false
}

func fileSizeAndSHA256(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
