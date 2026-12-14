//go:build linux

package directssh

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const unsetLoginUID = "4294967295"

func hasSystemdRun() bool {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return false
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return false
	}
	_, err := exec.LookPath("systemctl")
	return err == nil
}

// StartShell 在 Linux 上分配纯 Go PTY，优先经 systemd-run --scope 归入 hostmoon-ssh.slice 下独立 scope，
// 并按安全规则仅在 loginuid 未设置 (4294967295) 时设为目标 UID，随后降权执行干净环境登录 Shell。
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

	term := sanitizeTerm(opts.Term)
	cleanEnv := buildCleanShellEnv(acc, term)

	// 1. Linux systemd 主机（root + 配置了内部启动器路径）：先由 systemd-run --scope 归组，再执行 _ssh-exec
	if os.Geteuid() == 0 && opts.LauncherPath != "" && hasSystemdRun() {
		scopeName := "hostmoon-ssh-" + sanitizeUnitToken(opts.ConnectionID) + ".scope"
		args := []string{
			"--scope",
			"--quiet",
			"--collect",
			"--unit=" + scopeName,
			"--slice=hostmoon-ssh.slice",
			"--",
			opts.LauncherPath,
			"_ssh-exec",
			"--user", acc.Username,
			"--uid", strconv.FormatUint(uint64(acc.UID), 10),
			"--gid", strconv.FormatUint(uint64(acc.GID), 10),
			"--shell", acc.ShellPath,
			"--dir", acc.WorkDir,
			"--term", term,
		}
		cmd := exec.Command("systemd-run", args...)
		cmd.Stdin = pty.Slave
		cmd.Stdout = pty.Slave
		cmd.Stderr = pty.Slave
		cmd.Env = cleanEnv
		cmd.Dir = acc.WorkDir
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Setsid:  true,
			Setctty: true,
			Ctty:    0,
		}
		if err := cmd.Start(); err != nil {
			pty.Close()
			return nil, fmt.Errorf("start systemd scope shell: %w", err)
		}
		return newRunningShellSession(cmd, pty, acc, scopeName, "delegated_to_launcher"), nil
	}

	// 2. 非 systemd Linux（容器/精简环境/非 root 测试）：在独立锁定的短命 OS 线程上尝试设 loginuid 后直接派生 Shell
	type startRes struct {
		cmd            *exec.Cmd
		loginUIDStatus string
		err            error
	}
	ch := make(chan startRes, 1)
	go func() {
		// 绑定独立 OS 线程且绝不 Unlock，goroutine 返回后由 Go runtime 销毁该线程，绝不污染 Agent 主进程 loginuid
		runtime.LockOSThread()
		auidStatus := trySetThreadLoginUID(acc.UID)

		cmd := exec.Command(acc.ShellPath)
		cmd.Args = []string{"-" + filepath.Base(acc.ShellPath)}
		cmd.Stdin = pty.Slave
		cmd.Stdout = pty.Slave
		cmd.Stderr = pty.Slave
		cmd.Env = cleanEnv
		cmd.Dir = acc.WorkDir
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Setsid:     true,
			Setctty:    true,
			Ctty:       0,
			Credential: buildCredentialIfRoot(acc),
		}
		err := cmd.Start()
		ch <- startRes{cmd: cmd, loginUIDStatus: auidStatus, err: err}
	}()

	res := <-ch
	if res.err != nil {
		pty.Close()
		return nil, fmt.Errorf("start shell %s: %w", acc.ShellPath, res.err)
	}
	return newRunningShellSession(res.cmd, pty, acc, "", res.loginUIDStatus), nil
}

// trySetThreadLoginUID 仅在当前线程 loginuid 为 4294967295 (unset) 时设为目标 UID，绝不覆盖已有不同 AUID。
func trySetThreadLoginUID(targetUID uint32) string {
	path := fmt.Sprintf("/proc/self/task/%d/loginuid", unix.Gettid())
	raw, err := os.ReadFile(path)
	if err != nil {
		path = "/proc/self/loginuid"
		raw, err = os.ReadFile(path)
		if err != nil {
			return "unavailable"
		}
	}
	cur := strings.TrimSpace(string(raw))
	want := strconv.FormatUint(uint64(targetUID), 10)
	if cur == want {
		return "inherited_same"
	}
	if cur != unsetLoginUID {
		return "preserved_existing"
	}
	if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
		return "write_denied"
	}
	if check, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(check)) == want {
		return "set_" + want
	}
	return "verify_mismatch"
}

func stopSystemdScope(scopeName string, done <-chan struct{}) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "systemctl", "stop", scopeName).Run()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer kcancel()
		_ = exec.CommandContext(kctx, "systemctl", "kill", "--kill-who=all", "-s", "SIGKILL", scopeName).Run()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
		}
	}
	chkCtx, chkCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer chkCancel()
	// systemctl is-active 返回非 0 即代表 unit 已不再活跃（cgroup 清空）
	return exec.CommandContext(chkCtx, "systemctl", "is-active", "--quiet", scopeName).Run() != nil
}

// RunExecLauncher 为 `hostmoon-agent _ssh-exec` 内部固定启动器：
// 已由 systemd-run --scope 归入独立 scope 后，设置 loginuid、降权并原地 exec 登录 Shell。
func RunExecLauncher(args []string) error {
	fs := flag.NewFlagSet("_ssh-exec", flag.ContinueOnError)
	userName := fs.String("user", "", "target username")
	uidVal := fs.Uint64("uid", 0, "expected uid")
	gidVal := fs.Uint64("gid", 0, "expected gid")
	shellPath := fs.String("shell", "", "shell path")
	workDir := fs.String("dir", "/tmp", "working directory")
	term := fs.String("term", "xterm-256color", "terminal type")
	if err := fs.Parse(args); err != nil {
		return err
	}

	acc, err := resolveTargetAccount(*userName)
	if err != nil {
		return err
	}
	if uint64(acc.UID) != *uidVal || uint64(acc.GID) != *gidVal {
		return errors.New("launcher uid/gid mismatch with resolved system account")
	}

	runtime.LockOSThread()
	_ = trySetThreadLoginUID(acc.UID)

	if *workDir != "" {
		_ = os.Chdir(*workDir)
	}
	if *shellPath != "" && isExecutableFile(*shellPath) {
		acc.ShellPath = *shellPath
	}

	if os.Geteuid() == 0 {
		if err := unix.Setgroups(acc.GroupsInt); err != nil {
			return fmt.Errorf("setgroups: %w", err)
		}
		if err := unix.Setgid(int(acc.GID)); err != nil {
			return fmt.Errorf("setgid: %w", err)
		}
		if err := unix.Setuid(int(acc.UID)); err != nil {
			return fmt.Errorf("setuid: %w", err)
		}
	}

	env := buildCleanShellEnv(acc, *term)
	argv := []string{"-" + filepath.Base(acc.ShellPath)}
	return unix.Exec(acc.ShellPath, argv, env)
}

func sanitizeUnitToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if out == "" {
		return "sess"
	}
	if len(out) > 48 {
		return out[:48]
	}
	return out
}
