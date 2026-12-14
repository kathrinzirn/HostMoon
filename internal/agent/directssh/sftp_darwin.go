//go:build darwin

package directssh

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// StartSFTP 在 macOS (Darwin) 上启动隔离 SFTP 子系统会话。
func StartSFTP(opts SFTPStartOptions) (*SFTPSession, error) {
	acc, err := resolveTargetAccount(opts.TargetUser)
	if err != nil {
		return nil, err
	}

	if opts.LauncherPath != "" {
		cmd := exec.Command(
			opts.LauncherPath,
			"_sftp-serve",
			"--serve-only",
			"--uid", strconv.FormatUint(uint64(acc.UID), 10),
			"--dir", acc.WorkDir,
		)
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
		cmd.Env = buildCleanShellEnv(acc, "dumb")
		cmd.Dir = acc.WorkDir
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Setsid:     true,
			Credential: buildCredentialIfRoot(acc),
		}
		if err := cmd.Start(); err != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			return nil, fmt.Errorf("start darwin sftp launcher: %w", err)
		}
		return newRunningSFTPSession(cmd, stdin, stdout, acc, "", "not_applicable_darwin"), nil
	}

	return startInProcessSFTP(acc)
}

// RunSFTPServe 在 macOS 子进程中运行纯 Go SFTP 服务端（父进程通过 Credential 降权）。
func RunSFTPServe(args []string) error {
	fs := flag.NewFlagSet("_sftp-serve", flag.ContinueOnError)
	uidVal := fs.Uint64("uid", 0, "expected uid")
	workDir := fs.String("dir", "/tmp", "working directory")
	_ = fs.Bool("serve-only", true, "already dropped privileges")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if uint64(os.Geteuid()) != *uidVal {
		return fmt.Errorf("sftp euid mismatch: got %d want %d", os.Geteuid(), *uidVal)
	}
	if *workDir != "" {
		_ = os.Chdir(*workDir)
	}
	return serveSFTPOnStdio()
}
