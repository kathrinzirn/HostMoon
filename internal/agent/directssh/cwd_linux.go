//go:build linux

package directssh

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// readShellForegroundCWD 通过 PTY 主设备的 TIOCGPGRP 优先获取当前前台交互进程（含子 shell）的工作目录，
// 失败时回退读取会话首进程 PID 的 /proc/<pid>/cwd，全程只读零侵入。
func readShellForegroundCWD(sess *ShellSession) string {
	if sess == nil || sess.PTY == nil || sess.PTY.Master == nil {
		return ""
	}
	if fgPID, err := unix.IoctlGetInt(int(sess.PTY.Master.Fd()), unix.TIOCGPGRP); err == nil && fgPID > 0 {
		if cwd, rerr := os.Readlink(fmt.Sprintf("/proc/%d/cwd", fgPID)); rerr == nil && cwd != "" {
			return cwd
		}
	}
	if sess.pgid > 0 {
		if cwd, rerr := os.Readlink(fmt.Sprintf("/proc/%d/cwd", sess.pgid)); rerr == nil && cwd != "" {
			return cwd
		}
	}
	return ""
}
