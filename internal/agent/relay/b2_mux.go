package relay

import (
	"bufio"
	"context"
	"crypto/tls"
	"net"
	"sync"
	"time"
)

const (
	defaultPeekTimeout   = 3 * time.Second
	defaultPeekMaxConns  = 128
	defaultPeekPerIPMax  = 16
	defaultTLSMaxConns   = 128
	defaultTLSPerIPMax   = 16
	defaultBudgetBuckets = 2048
)

var sshBannerPrefix = []byte("SSH-2.0-")

// B2SSHHandler 由 directssh.Server 实现，用于 B2 同端口首包分流的强门控与连接交接。
type B2SSHHandler interface {
	CanAcceptB2SSH() bool
	ServeConn(ctx context.Context, conn net.Conn)
}

// peekConn 用单一 bufio.Reader 包装底层 TCP 连接，确保首包预读字节无损交接给 tls.Server 或 ssh.NewServerConn。
type peekConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *peekConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}

func (c *peekConn) Unwrap() net.Conn {
	return c.Conn
}

// connBudget 极简有界并发与源 IP 桶预算器，用于将首包分类、未认证 TLS 握手、SSH KEX 与已认证业务彻底隔离。
type connBudget struct {
	sem        chan struct{}
	perIPMax   int
	maxBuckets int

	mu     sync.Mutex
	counts map[string]int
}

func newConnBudget(globalMax, perIPMax, maxBuckets int) *connBudget {
	return &connBudget{
		sem:        make(chan struct{}, globalMax),
		perIPMax:   perIPMax,
		maxBuckets: maxBuckets,
		counts:     make(map[string]int),
	}
}

func (b *connBudget) Acquire(ip string) bool {
	select {
	case b.sem <- struct{}{}:
	default:
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.counts[ip] >= b.perIPMax {
		<-b.sem
		return false
	}
	if len(b.counts) >= b.maxBuckets && b.counts[ip] == 0 {
		<-b.sem
		return false
	}
	b.counts[ip]++
	return true
}

func (b *connBudget) Release(ip string) {
	b.mu.Lock()
	if n := b.counts[ip]; n <= 1 {
		delete(b.counts, ip)
	} else {
		b.counts[ip] = n - 1
	}
	b.mu.Unlock()
	<-b.sem
}

func remoteHostIP(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	h, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return h
}

// handleB2RawConn 在启用 B2 SSH 复用模式时执行 3s 绝对 deadline 首包分流：
// - 首字节 0x16 且第 2 字节 0x03 -> tls.Server(peekConn, cfg)（完整保留 mTLS、热续签与三路 ALPN）
// - 首字节 'S' 逐字节匹配 "SSH-2.0-" -> 强门控（SSH 启用 + 未 Drain + 存在未过期 Prepared 槽），不满足立即 0 字节关连接
// - 其他任意首包 / 超时 / 错误 -> 立即 0 字节关连接
func (s *InboundServer) handleB2RawConn(ctx context.Context, raw net.Conn) {
	ip := remoteHostIP(raw.RemoteAddr())
	if !s.peekBudget.Acquire(ip) {
		_ = raw.Close()
		return
	}

	s.mu.RLock()
	peekTimeout := s.peekTimeout
	s.mu.RUnlock()
	if peekTimeout <= 0 {
		peekTimeout = defaultPeekTimeout
	}

	// 绝对 3s 首包 deadline，绝不续期，防慢速首包占满连接池
	_ = raw.SetReadDeadline(time.Now().Add(peekTimeout))
	br := bufio.NewReaderSize(raw, 256)
	pc := &peekConn{Conn: raw, br: br}

	b0, err := br.Peek(1)
	if err != nil || len(b0) == 0 {
		s.peekBudget.Release(ip)
		_ = raw.Close()
		return
	}

	switch b0[0] {
	case 0x16: // TLS Record Handshake
		hdr, err := br.Peek(2)
		if err != nil || len(hdr) < 2 || hdr[1] != 0x03 {
			s.peekBudget.Release(ip)
			_ = raw.Close()
			return
		}
		s.peekBudget.Release(ip)

		if !s.unauthTLSBudget.Acquire(ip) {
			_ = raw.Close()
			return
		}
		s.mu.RLock()
		tlsCfg := s.buildListenerTLSConfigLocked()
		s.mu.RUnlock()

		tc := tls.Server(pc, tlsCfg)
		s.handleTLSConn(ctx, tc, func() {
			s.unauthTLSBudget.Release(ip)
		})

	case 'S': // 逐字节匹配 "SSH-2.0-"，兼容 1B/2B/3B TCP 分片，错字节即刻断开
		for i := 1; i <= len(sshBannerPrefix); i++ {
			buf, err := br.Peek(i)
			if err != nil || len(buf) < i || buf[i-1] != sshBannerPrefix[i-1] {
				s.peekBudget.Release(ip)
				_ = raw.Close()
				return
			}
		}
		s.peekBudget.Release(ip)

		// 强门控：先验证 SSH 启用 + 未 Drain + 存在未过期 Prepared 槽，否则 0 字节立即关闭
		s.mu.RLock()
		sshActive := s.b2SSHActive
		handler := s.sshHandler
		s.mu.RUnlock()
		if !sshActive || s.IsDraining() || handler == nil || !handler.CanAcceptB2SSH() {
			_ = raw.Close()
			return
		}
		_ = raw.SetReadDeadline(time.Time{})
		handler.ServeConn(ctx, pc)

	default:
		s.peekBudget.Release(ip)
		_ = raw.Close()
	}
}
