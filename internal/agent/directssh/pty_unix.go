//go:build linux || darwin

package directssh

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// PTY 封装跨平台零 CGO 分配的伪终端主从句柄。
type PTY struct {
	Master    *os.File
	Slave     *os.File
	SlavePath string

	closeMasterOnce sync.Once
	closeSlaveOnce  sync.Once
}

// SetWinSize 同步终端窗口尺寸并触发内核向子进程前台组投递 SIGWINCH。
func (p *PTY) SetWinSize(cols, rows uint16) error {
	if p == nil || p.Master == nil {
		return nil
	}
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	ws := &unix.Winsize{
		Row: rows,
		Col: cols,
	}
	return unix.IoctlSetWinsize(int(p.Master.Fd()), unix.TIOCSWINSZ, ws)
}

// Close 安全关闭主从 fd（不覆写指针字段，避免与并发 io.Copy 产生数据竞争）。
func (p *PTY) Close() {
	if p == nil {
		return
	}
	p.CloseSlave()
	p.closeMasterOnce.Do(func() {
		if p.Master != nil {
			_ = p.Master.Close()
		}
	})
}

// CloseSlave 仅关闭父进程持有的 slave fd（子进程 Start 后调用，确保子进程退出时 Master 读到 EOF）。
func (p *PTY) CloseSlave() {
	if p == nil {
		return
	}
	p.closeSlaveOnce.Do(func() {
		if p.Slave != nil {
			_ = p.Slave.Close()
		}
	})
}
