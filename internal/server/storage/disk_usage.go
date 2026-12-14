package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

const diskUsageTTL = time.Minute

// DiskUsageSnapshot 仅保存磁盘上的字节数。主机名称、保留策略和待写行数由领域层实时附加。
type DiskUsageSnapshot struct {
	Entries   []model.StorageUsageEntry
	ScannedAt time.Time
}

type diskScan struct {
	done    chan struct{}
	result  *DiskUsageSnapshot
	err     error
	invalid bool
}

func (m *MetricsStore) invalidateDiskUsage() {
	u := &m.usage
	u.mu.Lock()
	u.current = nil
	if u.scan != nil {
		u.scan.invalid = true
	}
	u.mu.Unlock()
}

type diskUsageCache struct {
	mu         sync.Mutex
	current    *DiskUsageSnapshot
	scan       *diskScan
	wake       chan struct{}
	lastAccess time.Time
}

// DiskUsage 同时到达的普通查询和手动重新核算共用一次目录扫描，均不触发刷盘。
// 快照由多个调用方共享，调用方只能读。
func (m *MetricsStore) DiskUsage(ctx context.Context, refresh bool) (*DiskUsageSnapshot, error) {
	u := &m.usage
	u.mu.Lock()
	u.lastAccess = time.Now()
	if current := u.current; !refresh && current != nil && time.Since(current.ScannedAt) < diskUsageTTL {
		u.mu.Unlock()
		return current, nil
	}
	if u.scan == nil {
		u.scan = &diskScan{done: make(chan struct{})}
		u.wake <- struct{}{}
	}
	scan := u.scan
	u.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.stopCh:
		return nil, errors.New("metrics store closed")
	case <-scan.done:
		return scan.result, scan.err
	}
}

func (m *MetricsStore) refreshDiskUsage() {
	defer m.bgWG.Done()
	u := &m.usage
	ticker := time.NewTicker(diskUsageTTL)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-u.wake:
		case <-ticker.C:
			u.mu.Lock()
			if u.scan != nil || time.Since(u.lastAccess) >= 5*diskUsageTTL {
				u.mu.Unlock()
				continue
			}
			u.scan = &diskScan{done: make(chan struct{})}
			u.mu.Unlock()
		}
		entries, err := m.scanDiskUsage()
		u.mu.Lock()
		if u.scan.invalid {
			// 清理与扫描重叠，核算完成前重新读取一次，避免发布已删除分片的大小。
			u.scan.invalid = false
			u.wake <- struct{}{}
			u.mu.Unlock()
			continue
		}
		if err == nil {
			u.current = &DiskUsageSnapshot{Entries: entries, ScannedAt: time.Now()}
			u.scan.result = u.current
		} else {
			u.scan.err = err
		}
		close(u.scan.done)
		u.scan = nil
		u.mu.Unlock()
		ticker.Reset(diskUsageTTL)
	}
}

func (m *MetricsStore) scanDiskUsage() ([]model.StorageUsageEntry, error) {
	byID := make(map[string]int)
	var out []model.StorageUsageEntry
	for _, group := range []string{"hosts", "network"} {
		root := filepath.Join(m.baseDir, group)
		dirs, err := os.ReadDir(root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			id := d.Name()
			files, err := os.ReadDir(filepath.Join(root, id))
			if os.IsNotExist(err) {
				continue // 与正在进行的清理重叠
			}
			if err != nil {
				return nil, err
			}
			idx, exists := byID[id]
			if !exists {
				idx = len(out)
				byID[id] = idx
				out = append(out, model.StorageUsageEntry{HostID: id})
			}
			e := &out[idx]
			for _, file := range files {
				if file.IsDir() {
					continue
				}
				info, err := file.Info()
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					return nil, err
				}
				e.ShardCount++
				e.TotalBytes += info.Size()
				if group == "hosts" {
					e.HostBytes += info.Size()
				} else {
					e.NetBytes += info.Size()
				}
			}
		}
	}
	return out, nil
}
