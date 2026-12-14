//go:build darwin

package directssh

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"syscall"
)

// StartShell 在 macOS (Darwin) 上以纯 Go 零 CGO 分配 PTY 并启动独立会话登录 Shell。
func StartShell(opts ShellStartOptions) (*ShellSession, error) {
	acc, err := resolveTargetAccount(opts.TargetUser)
	if err != nil {
		return nil, err
	}
	pty, err := OpenPTY()
	if err != nil {
		return nil, err
	}
	if err := preparePTYForAccount(pty, acc, opts.Cols, opts.Rows); err != nil {
		pty.Close()
		return nil, err
	}

	cmd := exec.Command(acc.ShellPath)
	cmd.Args = []string{"-" + filepath.Base(acc.ShellPath)}
	cmd.Stdin = pty.Slave
	cmd.Stdout = pty.Slave
	cmd.Stderr = pty.Slave
	cmd.Env = buildCleanShellEnv(acc, opts.Term)
	cmd.Dir = acc.WorkDir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:     true,
		Setctty:    true,
		Ctty:       0,
		Credential: buildCredentialIfRoot(acc),
	}
	if err := cmd.Start(); err != nil {
		pty.Close()
		return nil, fmt.Errorf("start shell %s: %w", acc.ShellPath, err)
	}
	return newRunningShellSession(cmd, pty, acc, "", "not_applicable_darwin"), nil
}

func stopSystemdScope(_ string, _ <-chan struct{}) bool {
	return false
}

// RunExecLauncher 仅在 Linux systemd scope 场景使用。
func RunExecLauncher(_ []string) error {
	return errors.New("_ssh-exec launcher is only supported on Linux")
}
