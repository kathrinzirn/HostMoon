package directssh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

type b1State uint8

const (
	b1Closed b1State = iota
	b1Binding
	b1Listening
	b1Idle
)

const defaultB1IdleTimeout = 5 * time.Minute

type bindAttempt struct {
	done chan struct{}
	err  error
}

// b1Manager 实现 B1 独立端口按需监听状态机：
// Closed -> Binding -> Listening -> Idle(5min) -> Closed
// PrepareGrant 时实际 bind 成功才 ACK；并发请求共享同一次绑定；旧空闲计时器按代次失效绝不误关新一代监听。
type b1Manager struct {
	mu          sync.Mutex
	state       b1State
	targetAddr  string
	ln          net.Listener
	cancel      context.CancelFunc
	gen         uint64
	idleTimer   *time.Timer
	idleTimeout time.Duration
	binding     *bindAttempt

	onAccept func(ctx context.Context, conn net.Conn)
	isIdleFn func() bool
}

func newB1Manager(idleTimeout time.Duration, onAccept func(context.Context, net.Conn), isIdleFn func() bool) *b1Manager {
	if idleTimeout <= 0 {
		idleTimeout = defaultB1IdleTimeout
	}
	return &b1Manager{
		state:       b1Closed,
		idleTimeout: idleTimeout,
		onAccept:    onAccept,
		isIdleFn:    isIdleFn,
	}
}

// Configure 更新 B1 目标监听地址。若当前已在监听且地址变化：
// 先试绑新地址，成功再关闭旧监听；试绑失败时仅在 keepOldIfAllowed 为 true 时保留旧监听。
func (m *b1Manager) Configure(targetAddr string, keepOldIfAllowed bool) error {
	m.mu.Lock()
	if targetAddr == "" {
		m.stopLocked()
		m.targetAddr = ""
		m.mu.Unlock()
		return nil
	}
	if m.targetAddr == targetAddr || (m.ln != nil && m.ln.Addr().String() == targetAddr) {
		m.targetAddr = targetAddr
		m.mu.Unlock()
		return nil
	}
	// 尚未监听时仅记录目标地址，等待 PrepareGrant 按需绑定
	if m.ln == nil {
		m.targetAddr = targetAddr
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	// 当前已在监听：先试绑新地址，避免换地址失败失联
	newLn, err := net.Listen("tcp", targetAddr)
	if err != nil {
		m.mu.Lock()
		if !keepOldIfAllowed {
			m.stopLocked()
			m.targetAddr = targetAddr
		}
		m.mu.Unlock()
		return fmt.Errorf("bind b1 ssh %s failed: %w", targetAddr, err)
	}

	m.mu.Lock()
	m.stopLocked()
	m.targetAddr = targetAddr
	m.startWithListenerLocked(newLn)
	m.mu.Unlock()
	return nil
}

// EnsureListening 在 PrepareGrant 时按需执行真实 bind，确保监听已就绪才允许 ACK。
func (m *b1Manager) EnsureListening() (addr string, port int, err error) {
	for {
		m.mu.Lock()
		if m.targetAddr == "" {
			m.mu.Unlock()
			return "", 0, errors.New("b1 ssh listen address not configured")
		}
		switch m.state {
		case b1Listening, b1Idle:
			if m.idleTimer != nil {
				m.idleTimer.Stop()
				m.idleTimer = nil
			}
			m.state = b1Listening
			actual := m.ln.Addr().String()
			p := extractTCPPort(m.ln.Addr())
			m.mu.Unlock()
			return actual, p, nil

		case b1Binding:
			ba := m.binding
			m.mu.Unlock()
			<-ba.done
			if ba.err != nil {
				return "", 0, ba.err
			}
			// 唤醒后回到循环读取新建立的 listener

		case b1Closed:
			m.state = b1Binding
			bindAddr := m.targetAddr
			ba := &bindAttempt{done: make(chan struct{})}
			m.binding = ba
			m.mu.Unlock()

			ln, bindErr := net.Listen("tcp", bindAddr)
			m.mu.Lock()
			if bindErr != nil {
				m.state = b1Closed
				m.binding = nil
				ba.err = fmt.Errorf("bind b1 ssh %s: %w", bindAddr, bindErr)
				m.mu.Unlock()
				close(ba.done)
				return "", 0, ba.err
			}
			// 若在 bind 期间目标地址已被禁用清空，立刻关闭并返回错误
			if m.targetAddr == "" {
				_ = ln.Close()
				m.state = b1Closed
				m.binding = nil
				ba.err = errors.New("b1 ssh disabled during bind")
				m.mu.Unlock()
				close(ba.done)
				return "", 0, ba.err
			}
			m.startWithListenerLocked(ln)
			m.binding = nil
			actual := ln.Addr().String()
			p := extractTCPPort(ln.Addr())
			m.mu.Unlock()
			close(ba.done)
			return actual, p, nil
		}
	}
}

// MaybeEnterIdle 在槽位/连接归零时由 Server 调用：若当前无活跃槽也无活跃连接，则进入 Idle(5min) 定时关闭。
func (m *b1Manager) MaybeEnterIdle() {
	if m.isIdleFn == nil || !m.isIdleFn() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != b1Listening || m.ln == nil {
		return
	}
	m.state = b1Idle
	gen := m.gen
	if m.idleTimer != nil {
		m.idleTimer.Stop()
	}
	m.idleTimer = time.AfterFunc(m.idleTimeout, func() {
		m.onIdleTimeout(gen)
	})
}

func (m *b1Manager) onIdleTimeout(gen uint64) {
	if m.isIdleFn != nil && !m.isIdleFn() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen != gen || m.state != b1Idle {
		return
	}
	if m.isIdleFn != nil && !m.isIdleFn() {
		m.state = b1Listening
		return
	}
	m.stopLocked()
}

func (m *b1Manager) ActualAddr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ln != nil {
		return m.ln.Addr().String()
	}
	return ""
}

func (m *b1Manager) StateName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch m.state {
	case b1Binding:
		return "binding"
	case b1Listening:
		return "listening"
	case b1Idle:
		return "idle"
	default:
		return "closed"
	}
}

func (m *b1Manager) Stop() {
	m.mu.Lock()
	m.stopLocked()
	m.mu.Unlock()
}

func (m *b1Manager) startWithListenerLocked(ln net.Listener) {
	m.gen++
	ctx, cancel := context.WithCancel(context.Background())
	m.ln = ln
	m.cancel = cancel
	m.state = b1Listening
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	go m.acceptLoop(ctx, ln)
}

func (m *b1Manager) stopLocked() {
	m.gen++
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.ln != nil {
		_ = m.ln.Close()
		m.ln = nil
	}
	m.state = b1Closed
}

func (m *b1Manager) acceptLoop(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		if m.onAccept != nil {
			go m.onAccept(ctx, conn)
		} else {
			_ = conn.Close()
		}
	}
}

func extractTCPPort(addr net.Addr) int {
	if ta, ok := addr.(*net.TCPAddr); ok {
		return ta.Port
	}
	return 0
}
