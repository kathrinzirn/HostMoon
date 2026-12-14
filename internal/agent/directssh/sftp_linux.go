//go:build linux

package directssh

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// StartSFTP 在 Linux 上以目标用户的真实系统权限启动独立 SFTP 子系统会话（零 PTY、二进制纯净通道）。
// root 运行时优先经 systemd-run --scope 归入 hostmoon-ssh.slice 并由 _sftp-serve 永久降权后启动 SFTP 服务。
func StartSFTP(opts SFTPStartOptions) (*SFTPSession, error) {
	acc, err := resolveTargetAccount(opts.TargetUser)
	if err != nil {
		return nil, err
	}
	cleanEnv := buildCleanShellEnv(acc, "dumb")

	// 1. Linux systemd 主机（root + 配置了内部启动器路径）：归入独立 scope 后由 _sftp-serve 设 loginuid 并降权提供 SFTP
	if os.Geteuid() == 0 && opts.LauncherPath != "" && hasSystemdRun() {
		scopeName := "hostmoon-sftp-" + sanitizeUnitToken(opts.ConnectionID) + ".scope"
		args := []string{
			"--scope",
			"--quiet",
			"--collect",
			"--unit=" + scopeName,
			"--slice=hostmoon-ssh.slice",
			"--",
			opts.LauncherPath,
			"_sftp-serve",
			"--user", acc.Username,
			"--uid", strconv.FormatUint(uint64(acc.UID), 10),
			"--gid", strconv.FormatUint(uint64(acc.GID), 10),
			"--dir", acc.WorkDir,
		}
		cmd := exec.Command("systemd-run", args...)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, fmt.Errorf("sftp stdin pipe: %w", err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdin.Close()
			return nil, fmt.Errorf("sftp stdout pipe: %w", err)
		}
		cmd.Stderr = io.Discard
		cmd.Env = cleanEnv
		cmd.Dir = acc.WorkDir
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			return nil, fmt.Errorf("start systemd scope sftp: %w", err)
		}
		return newRunningSFTPSession(cmd, stdin, stdout, acc, scopeName, "delegated_to_launcher"), nil
	}

	// 2. 非 systemd Linux 且具备内部启动器：独立短命线程设 loginuid + SysProcAttr.Credential 降权派生 _sftp-serve
	if opts.LauncherPath != "" {
		type startRes struct {
			cmd            *exec.Cmd
			stdin          io.WriteCloser
			stdout         io.ReadCloser
			loginUIDStatus string
			err            error
		}
		ch := make(chan startRes, 1)
		go func() {
			runtime.LockOSThread()
			auidStatus := trySetThreadLoginUID(acc.UID)
			cmd := exec.Command(
				opts.LauncherPath,
				"_sftp-serve",
				"--serve-only",
				"--uid", strconv.FormatUint(uint64(acc.UID), 10),
				"--dir", acc.WorkDir,
			)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				ch <- startRes{err: err}
				return
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				_ = stdin.Close()
				ch <- startRes{err: err}
				return
			}
			cmd.Stderr = io.Discard
			cmd.Env = cleanEnv
			cmd.Dir = acc.WorkDir
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Setsid:     true,
				Credential: buildCredentialIfRoot(acc),
			}
			if err := cmd.Start(); err != nil {
				_ = stdin.Close()
				_ = stdout.Close()
				ch <- startRes{err: err}
				return
			}
			ch <- startRes{cmd: cmd, stdin: stdin, stdout: stdout, loginUIDStatus: auidStatus}
		}()
		res := <-ch
		if res.err != nil {
			return nil, fmt.Errorf("start sftp launcher: %w", res.err)
		}
		return newRunningSFTPSession(res.cmd, res.stdin, res.stdout, acc, "", res.loginUIDStatus), nil
	}

	// 3. 无外部启动器时仅允许同 UID 进程内 SFTP（单测或非 root 同账户）
	return startInProcessSFTP(acc)
}

// RunSFTPServe 为 `hostmoon-agent _sftp-serve` 内部启动器：
// 核对目标账户、设 loginuid、不可逆降权至目标 UID/GID/Groups 后在 stdin/stdout 提供标准 SFTP v3 服务。
func RunSFTPServe(args []string) error {
	fs := flag.NewFlagSet("_sftp-serve", flag.ContinueOnError)
	userName := fs.String("user", "", "target username")
	uidVal := fs.Uint64("uid", 0, "expected uid")
	gidVal := fs.Uint64("gid", 0, "expected gid")
	workDir := fs.String("dir", "/tmp", "working directory")
	serveOnly := fs.Bool("serve-only", false, "already dropped privileges via parent credential")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *serveOnly {
		if uint64(os.Geteuid()) != *uidVal {
			return fmt.Errorf("sftp serve-only euid mismatch: got %d want %d", os.Geteuid(), *uidVal)
		}
		if *workDir != "" {
			_ = os.Chdir(*workDir)
		}
		return serveSFTPOnStdio()
	}

	acc, err := resolveTargetAccount(*userName)
	if err != nil {
		return err
	}
	if uint64(acc.UID) != *uidVal || uint64(acc.GID) != *gidVal {
		return errors.New("sftp launcher uid/gid mismatch with resolved system account")
	}

	runtime.LockOSThread()
	_ = trySetThreadLoginUID(acc.UID)

	if *workDir != "" {
		_ = os.Chdir(*workDir)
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
	if uint32(os.Geteuid()) != acc.UID {
		return fmt.Errorf("sftp privilege drop verification failed: euid=%d want=%d", os.Geteuid(), acc.UID)
	}
	return serveSFTPOnStdio()
}
