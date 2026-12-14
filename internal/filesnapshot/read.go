// Package filesnapshot 用整文件 SHA-256 标识下载版本，并逐页校验实际返回的字节。
package filesnapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxIndexes = 8
	maxPages   = 65536 // 单个索引最多 2 MiB 页摘要，超大文件按比例增大页长
	idleTTL    = 5 * time.Minute
)

var ErrChanged = errors.New("文件版本已变化或不可用，请从 offset=0 重新开始下载")

// Chunk 的 SHA256 始终是整个文件的摘要。
type Chunk struct {
	Data    []byte
	SHA256  string
	Size    int64
	Mode    os.FileMode
	ModTime int64
}

// ExpectedSHA256 校验整文件摘要，防止续传时意外切换版本。
func ExpectedSHA256(raw string, offset int64) (string, error) {
	if offset < 0 {
		return "", errors.New("offset 不能为负数")
	}
	want := strings.ToLower(strings.TrimSpace(raw))
	if want == "" {
		if offset > 0 {
			return "", errors.New("续传须提供首块 file_sha256 作为 expected_sha256，请从 offset=0 重新开始下载")
		}
		return "", nil
	}
	if len(want) == sha256.Size*2 {
		if _, err := hex.DecodeString(want); err == nil {
			return want, nil
		}
	}
	return "", errors.New("expected_sha256 必须是 64 位十六进制整文件 SHA-256")
}

// 只缓存校验索引。每次都按当前权限重新打开原文件，不留文件描述符、内容副本或临时文件。
type index struct {
	stat      unix.Stat_t
	pageSize  int64
	pages     [][sha256.Size]byte
	completed int
	digest    hash.Hash
	sum       string
	gate      chan struct{}
	used      time.Time
}

var (
	slots   = make(chan struct{}, 4)
	mu      sync.Mutex
	indexes = make(map[string]*index)
	reaper  *time.Timer
)

func (idx *index) same(st *unix.Stat_t) bool {
	a := &idx.stat
	return a.Dev == st.Dev && a.Ino == st.Ino && a.Size == st.Size && a.Mtim == st.Mtim && a.Ctim == st.Ctim
}

func reapIdle() {
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	next := idleTTL
	for path, item := range indexes {
		if remaining := idleTTL - now.Sub(item.used); remaining <= 0 {
			delete(indexes, path)
		} else {
			next = min(next, remaining)
		}
	}
	if len(indexes) == 0 {
		reaper = nil
	} else {
		reaper.Reset(next)
	}
}

func lookup(path string, st unix.Stat_t) *index {
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	var oldest string
	for key, item := range indexes {
		if now.Sub(item.used) >= idleTTL {
			delete(indexes, key)
		} else if oldest == "" || item.used.Before(indexes[oldest].used) {
			oldest = key
		}
	}
	if item := indexes[path]; item != nil && item.same(&st) {
		item.used = now
		return item
	}
	delete(indexes, path)
	if len(indexes) >= maxIndexes {
		delete(indexes, oldest)
	}
	pageSize := max(256<<10, (st.Size-1)/maxPages+1)
	item := &index{
		stat:     st,
		pageSize: pageSize,
		pages:    make([][sha256.Size]byte, (st.Size-1)/pageSize+1),
		digest:   sha256.New(),
		gate:     make(chan struct{}, 1),
		used:     now,
	}
	indexes[path] = item
	if reaper == nil {
		reaper = time.AfterFunc(idleTTL, reapIdle)
	}
	return item
}

// page 对同一遍读出的数据做摘要和切片，不能先校验再按路径二次读取。
func (idx *index) page(f *os.File, i int, scratch []byte, offset int64, out []byte) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	pos := int64(i) * idx.pageSize
	end := pos + min(idx.pageSize, idx.stat.Size-pos)
	h := sha256.New()
	for pos < end {
		buf := scratch[:min(int64(len(scratch)), end-pos)]
		if _, err := f.ReadAt(buf, pos); err != nil {
			return sum, err
		}
		_, _ = h.Write(buf)
		if idx.digest != nil {
			_, _ = idx.digest.Write(buf)
		}
		next := pos + int64(len(buf))
		if from := max(pos, offset); from < next && from-offset < int64(len(out)) {
			copy(out[from-offset:], buf[from-pos:])
		}
		pos = next
	}
	h.Sum(sum[:0])
	return sum, nil
}

func (idx *index) read(ctx context.Context, f *os.File, offset int64, out []byte, want string) error {
	buf := make([]byte, 64<<10)
	// 首次扫描可跨多次短 RPC 接续。仅在完整页边界暂停，缓存淘汰后重新生成并核对整文件摘要。
	if idx.digest != nil {
		for idx.completed < len(idx.pages) {
			if err := ctx.Err(); err != nil {
				return err
			}
			sum, err := idx.page(f, idx.completed, buf, 0, nil)
			if err != nil {
				return err
			}
			idx.pages[idx.completed] = sum
			idx.completed++
		}
		idx.sum = hex.EncodeToString(idx.digest.Sum(nil))
		idx.digest = nil
	}
	if want != "" && idx.sum != want {
		return ErrChanged
	}
	if len(out) == 0 {
		return nil
	}
	first, last := offset/idx.pageSize, (offset+int64(len(out))-1)/idx.pageSize
	for i := int(first); i <= int(last); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		sum, err := idx.page(f, i, buf, offset, out)
		if err != nil {
			return err
		}
		if sum != idx.pages[i] {
			return ErrChanged
		}
	}
	return nil
}

// Read 返回同一版本的元信息和指定范围。limit=0 只返回元信息；非零偏移必须指定整文件摘要。
func Read(ctx context.Context, path string, offset int64, limit int, expected string) (Chunk, error) {
	want, err := ExpectedSHA256(expected, offset)
	if err != nil {
		return Chunk{}, err
	}
	if limit < 0 {
		return Chunk{}, errors.New("max_bytes 不能为负数")
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return Chunk{}, ctx.Err()
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		if want != "" {
			return Chunk{}, fmt.Errorf("%w: %v", ErrChanged, err)
		}
		return Chunk{}, err
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return Chunk{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size < 0 {
		return Chunk{}, errors.New("仅支持普通文件分块下载")
	}
	if err := ctx.Err(); err != nil {
		return Chunk{}, err
	}
	chunk := Chunk{Size: st.Size, Mode: os.FileMode(st.Mode).Perm(), ModTime: st.Mtim.Sec}
	if st.Size <= 64<<10 {
		// procfs / sysfs 的普通文件可能报告大小 0 或 4096。单次完整读回后按实际长度切片。
		data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
		if err != nil {
			return Chunk{}, err
		}
		version := index{stat: st}
		var latest unix.Stat_t
		if unix.Stat(path, &latest) != nil || !version.same(&latest) || len(data) > 1<<20 || offset > int64(len(data)) {
			return Chunk{}, ErrChanged
		}
		sum := sha256.Sum256(data)
		chunk.SHA256 = hex.EncodeToString(sum[:])
		if want != "" && chunk.SHA256 != want {
			return Chunk{}, ErrChanged
		}
		chunk.Size = int64(len(data))
		chunk.Data = data[offset : offset+min(int64(limit), chunk.Size-offset)]
		return chunk, nil
	}
	if offset > st.Size {
		return Chunk{}, ErrChanged
	}
	idx := lookup(path, st)
	select {
	case idx.gate <- struct{}{}:
		defer func() { <-idx.gate }()
	case <-ctx.Done():
		return Chunk{}, ctx.Err()
	}
	data := make([]byte, min(int64(limit), st.Size-offset))
	err = idx.read(ctx, f, offset, data, want)
	var latest unix.Stat_t
	if unix.Stat(path, &latest) != nil || !idx.same(&latest) || errors.Is(err, io.EOF) {
		err = ErrChanged
	}
	if err != nil {
		// 传入的旧版本与新文件不符时，保留新文件的有效索引。
		wrongVersion := want != "" && idx.sum != "" && want != idx.sum
		if !wrongVersion && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			mu.Lock()
			if indexes[path] == idx {
				delete(indexes, path)
			}
			mu.Unlock()
		}
		return Chunk{}, err
	}
	chunk.Data, chunk.SHA256 = data, idx.sum
	return chunk, nil
}
