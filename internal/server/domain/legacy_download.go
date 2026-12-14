package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/internal/filesnapshot"
	"hostmoon/pkg/protocol"
)

const (
	legacyIndexLimit = 8
	legacyPageBytes  = 256 << 10
	legacyPageLimit  = 65536 // 每层最多 2 MiB 摘要，int64 文件长度最多三层。
	legacyIndexTTL   = 5 * time.Minute
)

// 同一主机重新安装后，即使路径及大小相同也不能复用旧安装实例的校验索引。
// 每个位置只保留一个已确认版本，续读还必须严格匹配该版本的整文件摘要。
type legacyFileKey struct {
	hostID, installID string
	pathHash          [sha256.Size]byte
	size              int64
}

type legacyFileIndex struct {
	sha256 string
	root   *legacyPages
}

// 超过 16 GiB 时扩大上层页长。校验大页时顺手构建下层摘要，只保留最近使用的一页。
// 顺序下载后续小块能直接核对下层摘要，避免每块都重传同一个大页。
type legacyPages struct {
	start, end, step int64
	sums             [][sha256.Size]byte
	child            atomic.Pointer[legacyPages]
}

// builder 只在扫描期间存在，缓存只接收完成校验的 legacyPages。
type legacyPageBuilder struct {
	pages *legacyPages
	pos   int64
	h     hash.Hash
}

func newLegacyPageBuilder(start, end int64) *legacyPageBuilder {
	size := end - start
	step := int64(legacyPageBytes)
	for (size-1)/step >= legacyPageLimit {
		step *= 2
	}
	return &legacyPageBuilder{
		pages: &legacyPages{start: start, end: end, step: step, sums: make([][sha256.Size]byte, (size-1)/step+1)},
		pos:   start, h: sha256.New(),
	}
}

func (b *legacyPageBuilder) add(data []byte) {
	for len(data) > 0 {
		relative := b.pos - b.pages.start
		i := relative / b.pages.step
		n := min(int64(len(data)), b.pages.step-relative%b.pages.step)
		_, _ = b.h.Write(data[:n])
		b.pos += n
		data = data[n:]
		if (b.pos-b.pages.start)%b.pages.step == 0 || b.pos == b.pages.end {
			b.h.Sum(b.pages.sums[i][:0])
			b.h.Reset()
		}
	}
}

type legacyFileSource struct {
	legacyFileKey
	svc    *Service
	caller Caller
	path   string
}

// verifyLegacyFileChunk 仅处理没有 file_sha256 的旧 Agent 大文件。
// 首轮扫描核对整份 SHA-256 后才发布页摘要。所有请求（包括首块）都校验实际交付的字节。
func (s *Service) verifyLegacyFileChunk(ctx context.Context, caller Caller, hostID, installID string, req protocol.FileOpRequest, chunk protocol.FileOpResponse) (protocol.FileOpResponse, error) {
	var zero protocol.FileOpResponse
	name := path.Clean(req.Path)
	if installID == "" || chunk.Path != name {
		return zero, filesnapshot.ErrChanged
	}
	src := legacyFileSource{
		legacyFileKey: legacyFileKey{hostID: hostID, installID: installID, pathHash: sha256.Sum256([]byte(name)), size: chunk.Size},
		svc:           s, caller: caller, path: name,
	}
	select {
	case legacyReadSlots <- struct{}{}:
		defer func() { <-legacyReadSlots }()
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	if err := src.check(ctx); err != nil {
		return zero, err
	}
	want := strings.ToLower(strings.TrimSpace(req.ExpectedSHA256))
	idx, err := src.index(ctx, want)
	if err != nil {
		return zero, err
	}
	if err := src.verify(ctx, idx.root, chunk.Offset, chunk.Data); err != nil {
		if errors.Is(err, filesnapshot.ErrChanged) {
			legacyIndexes.remove(src.legacyFileKey, idx)
		}
		return zero, err
	}
	if err := src.check(ctx); err != nil {
		return zero, err
	}
	chunk.FileSHA256 = idx.sha256
	return chunk, nil
}

func (src *legacyFileSource) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if id, ok := src.svc.GW.ActiveInstallationID(src.hostID); !ok || id != src.installID {
		return filesnapshot.ErrChanged
	}
	if _, err := src.svc.authorizeHostFileOp(src.caller, src.hostID); err != nil {
		return err
	}
	// hm:if mcp
	if err := src.svc.RecheckMCPSource(src.caller); err != nil {
		return err
	}
	// hm:end
	return nil
}

func (src *legacyFileSource) fetch(ctx context.Context, req protocol.FileOpRequest) (protocol.FileOpResponse, error) {
	var zero protocol.FileOpResponse
	if err := src.check(ctx); err != nil {
		return zero, err
	}
	req.Path = src.path
	resp, err := src.svc.GW.FileOp(ctx, src.hostID, req)
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	if err != nil {
		if resp.Error != "" {
			return zero, filesnapshot.ErrChanged
		}
		return zero, err
	}
	if !resp.OK || !resp.Exists || resp.IsDir || resp.Path != src.path || resp.Size != src.size || resp.HashPending {
		return zero, filesnapshot.ErrChanged
	}
	if id, ok := src.svc.GW.ActiveInstallationID(src.hostID); !ok || id != src.installID {
		return zero, filesnapshot.ErrChanged
	}
	return resp, nil
}

// scan 将 [start,end) 按旧协议的单次上限读回，只向散列计算器提供已通过单块校验的字节。
func (src *legacyFileSource) scan(ctx context.Context, start, end int64, feed func([]byte)) error {
	for start < end {
		n := int(min(end-start, maxHostFileChunk))
		resp, err := src.fetch(ctx, protocol.FileOpRequest{Action: "read", Offset: start, MaxBytes: n})
		if err != nil {
			return err
		}
		if err := checkFileChunk(resp, start, n); err != nil {
			return err
		}
		feed(resp.Data)
		start += int64(n)
	}
	return nil
}

func (src *legacyFileSource) build(ctx context.Context, want string, previous *legacyFileIndex) (*legacyFileIndex, error) {
	stat, err := src.fetch(ctx, protocol.FileOpRequest{Action: "stat", WithHash: true})
	if err != nil {
		return nil, err
	}
	sum, err := filesnapshot.ExpectedSHA256(stat.SHA256, 0)
	if err != nil || sum == "" || (want != "" && want != sum) {
		return nil, filesnapshot.ErrChanged
	}
	if previous != nil && previous.sha256 == sum {
		return previous, nil
	}
	builder := newLegacyPageBuilder(0, src.size)
	whole := sha256.New()
	err = src.scan(ctx, 0, src.size, func(data []byte) {
		_, _ = whole.Write(data)
		builder.add(data)
	})
	if err != nil {
		return nil, err
	}
	if builder.pos != src.size || hex.EncodeToString(whole.Sum(nil)) != sum {
		return nil, filesnapshot.ErrChanged
	}
	if err := src.check(ctx); err != nil {
		return nil, err
	}
	return &legacyFileIndex{sha256: sum, root: builder.pages}, nil
}

// 按页覆盖实际请求范围，非对齐请求只补读首尾缺失的字节。即使补读时文件轮换，
// 包含原始请求字节的完整页也必须匹配已核验版本，不能仅凭两次 stat 放行。
func (src *legacyFileSource) verify(ctx context.Context, pages *legacyPages, offset int64, data []byte) error {
	if offset < pages.start || int64(len(data)) > pages.end-offset {
		return filesnapshot.ErrChanged
	}
	for len(data) > 0 {
		i := (offset - pages.start) / pages.step
		start := pages.start + i*pages.step
		end := start + min(pages.step, pages.end-start)
		n := min(int64(len(data)), end-offset)
		if child := pages.child.Load(); child != nil && child.start == start {
			if err := src.verify(ctx, child, offset, data[:n]); err != nil {
				return err
			}
		} else if n == end-start {
			if sha256.Sum256(data[:n]) != pages.sums[i] {
				return filesnapshot.ErrChanged
			}
		} else {
			child, err := src.verifyPartialPage(ctx, pages.sums[i], start, end, offset, data[:n])
			if err != nil {
				return err
			}
			if child != nil {
				pages.child.Store(child)
			}
		}
		offset += n
		data = data[n:]
	}
	return nil
}

func (src *legacyFileSource) verifyPartialPage(ctx context.Context, expected [sha256.Size]byte, start, end, offset int64, data []byte) (*legacyPages, error) {
	h := sha256.New()
	var builder *legacyPageBuilder
	if end-start > legacyPageBytes {
		builder = newLegacyPageBuilder(start, end)
	}
	feed := func(b []byte) {
		_, _ = h.Write(b)
		if builder != nil {
			builder.add(b)
		}
	}
	if err := src.scan(ctx, start, offset, feed); err != nil {
		return nil, err
	}
	feed(data)
	if err := src.scan(ctx, offset+int64(len(data)), end, feed); err != nil {
		return nil, err
	}
	var got [sha256.Size]byte
	h.Sum(got[:0])
	if got != expected {
		return nil, filesnapshot.ErrChanged
	}
	if builder != nil {
		return builder.pages, nil
	}
	return nil, nil
}

// 缓存中不保存请求、调用方、文件明文或打开的描述符。并发扫描共用一次结果；
// 等待者可单独取消，失败或取消的扫描不发布部分索引。
type legacyIndexEntry struct {
	index *legacyFileIndex
	used  time.Time
	done  chan struct{}
}

type legacyIndexCache struct {
	sync.Mutex
	entries map[legacyFileKey]*legacyIndexEntry
	reaper  *time.Timer
}

var (
	legacyReadSlots = make(chan struct{}, 4)
	legacyIndexes   = legacyIndexCache{entries: make(map[legacyFileKey]*legacyIndexEntry)}
)

func (src *legacyFileSource) index(ctx context.Context, want string) (*legacyFileIndex, error) {
	cache, key := &legacyIndexes, src.legacyFileKey
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cache.Lock()
		now := time.Now()
		old := cache.entries[key]
		if old != nil && old.done != nil {
			done := old.done
			cache.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
				// 发布后索引只读。若构建者取消或版本不匹配，按当前请求重新判定。
				if old.index != nil && (want == "" || old.index.sha256 == want) {
					return old.index, nil
				}
				continue
			}
		}
		var previous *legacyFileIndex
		if old != nil && now.Sub(old.used) < legacyIndexTTL {
			previous = old.index
			if want != "" && previous.sha256 == want {
				old.used = now
				cache.Unlock()
				return previous, nil
			}
		}
		entry := &legacyIndexEntry{done: make(chan struct{})}
		if old == nil && len(cache.entries) >= legacyIndexLimit {
			cache.evictOldest()
		}
		cache.entries[key] = entry
		cache.Unlock()

		idx, err := src.build(ctx, want, previous)
		cache.Lock()
		if err != nil {
			// 错误的 expected_sha256 或取消的新请求不能驱逐其他下载仍在使用的版本。
			if previous != nil {
				cache.entries[key] = old
			} else {
				delete(cache.entries, key)
			}
		} else {
			entry.index, entry.used = idx, time.Now()
			if cache.reaper == nil {
				cache.reaper = time.AfterFunc(legacyIndexTTL, cache.expire)
			}
		}
		close(entry.done)
		entry.done = nil
		cache.Unlock()
		return idx, err
	}
}

func (c *legacyIndexCache) evictOldest() {
	var oldest legacyFileKey
	var used time.Time
	for key, item := range c.entries {
		if item.done == nil && (used.IsZero() || item.used.Before(used)) {
			oldest, used = key, item.used
		}
	}
	delete(c.entries, oldest)
}

func (c *legacyIndexCache) remove(key legacyFileKey, idx *legacyFileIndex) {
	c.Lock()
	defer c.Unlock()
	if entry := c.entries[key]; entry != nil && entry.index == idx {
		delete(c.entries, key)
	}
}

func (c *legacyIndexCache) expire() {
	c.Lock()
	defer c.Unlock()
	next := legacyIndexTTL
	now := time.Now()
	for k, e := range c.entries {
		if e.done != nil {
			continue
		}
		if remaining := legacyIndexTTL - now.Sub(e.used); remaining <= 0 {
			delete(c.entries, k)
		} else {
			next = min(next, remaining)
		}
	}
	if len(c.entries) == 0 {
		c.reaper = nil
	} else {
		c.reaper.Reset(next)
	}
}
