//go:build linux || darwin

package directssh

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/pkg/sftp"
)

// SFTPStartOptions 启动隔离 SFTP 子系统会话的参数。
type SFTPStartOptions struct {
	ConnectionID string
	TargetUser   string
	LauncherPath string // 生产环境指向 hostmoon-agent 自身路径，用于独立降权子进程 _sftp-serve
}

// SFTPStarter 允许在测试中注入自定义 SFTP 启动器；生产默认使用 StartSFTP。
type SFTPStarter func(opts SFTPStartOptions) (*SFTPSession, error)

// SFTPSession 表示一个正在运行的隔离 SFTP 子系统会话（子进程或同 UID 测试会话）。
type SFTPSession struct {
	Stdin          io.WriteCloser
	Stdout         io.ReadCloser
	TargetUser     string
	TargetUID      uint32
	ScopeName      string
	LoginUIDStatus string

	cmd          *exec.Cmd
	pgid         int
	inProcServer *sftp.Server
	done         chan struct{}

	mu       sync.Mutex
	closedIO bool
	waitErr  error
	exitCode int
}

type stdioReadWriteCloser struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (s *stdioReadWriteCloser) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *stdioReadWriteCloser) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *stdioReadWriteCloser) Close() error {
	e1 := s.r.Close()
	e2 := s.w.Close()
	if e1 != nil {
		return e1
	}
	return e2
}

// serveSFTPOnStdio 在当前（已降权）进程的 stdin/stdout 上提供标准 SFTP v3 服务。
func serveSFTPOnStdio() error {
	srv, err := sftp.NewServer(
		&stdioReadWriteCloser{r: os.Stdin, w: os.Stdout},
		sftp.WithAllocator(),
		sftp.WithMaxTxPacket(128<<10),
	)
	if err != nil {
		return fmt.Errorf("init sftp server: %w", err)
	}
	defer srv.Close()
	if err := srv.Serve(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// startInProcessSFTP 仅允许在非跨用户场景（当前进程 euid 严格等于目标账户 UID）下启动进程内 SFTP（主要用于单测与非 root 同用户环境）。
func startInProcessSFTP(acc *targetAccount) (*SFTPSession, error) {
	if uint32(os.Geteuid()) != acc.UID {
		return nil, fmt.Errorf("refused: in-process sftp requires euid=%d matching target uid=%d (set LauncherPath for privilege drop)", os.Geteuid(), acc.UID)
	}
	srvRead, cliWrite := io.Pipe()
	cliRead, srvWrite := io.Pipe()

	opts := []sftp.ServerOption{
		sftp.WithAllocator(),
		sftp.WithMaxTxPacket(128 << 10),
	}
	if acc.WorkDir != "" {
		opts = append(opts, sftp.WithServerWorkingDirectory(acc.WorkDir))
	}
	srv, err := sftp.NewServer(&stdioReadWriteCloser{r: srvRead, w: srvWrite}, opts...)
	if err != nil {
		_ = srvRead.Close()
		_ = cliWrite.Close()
		_ = cliRead.Close()
		_ = srvWrite.Close()
		return nil, fmt.Errorf("init in-process sftp: %w", err)
	}

	sess := &SFTPSession{
		Stdin:          cliWrite,
		Stdout:         cliRead,
		TargetUser:     acc.Username,
		TargetUID:      acc.UID,
		LoginUIDStatus: "in_process_same_uid",
		inProcServer:   srv,
		done:           make(chan struct{}),
	}
	go func() {
		err := srv.Serve()
		_ = srv.Close()
		_ = srvWrite.Close()
		_ = srvRead.Close()
		code := 0
		if err != nil && !errors.Is(err, io.EOF) {
			code = 1
		}
		sess.mu.Lock()
		sess.waitErr = err
		sess.exitCode = code
		sess.mu.Unlock()
		close(sess.done)
	}()
	return sess, nil
}

func newRunningSFTPSession(cmd *exec.Cmd, stdin io.WriteCloser, stdout io.ReadCloser, acc *targetAccount, scopeName, loginUIDStatus string) *SFTPSession {
	sess := &SFTPSession{
		Stdin:          stdin,
		Stdout:         stdout,
		TargetUser:     acc.Username,
		TargetUID:      acc.UID,
		ScopeName:      scopeName,
		LoginUIDStatus: loginUIDStatus,
		cmd:            cmd,
		pgid:           cmd.Process.Pid,
		done:           make(chan struct{}),
	}
	go func() {
		err := cmd.Wait()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ProcessState != nil {
				if ws, ok := ee.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					code = 128 + int(ws.Signal())
				} else {
					code = ee.ProcessState.ExitCode()
				}
			} else {
				code = 1
			}
		}
		sess.mu.Lock()
		sess.waitErr = err
		sess.exitCode = code
		sess.mu.Unlock()
		close(sess.done)
	}()
	return sess
}

func (s *SFTPSession) Done() <-chan struct{} {
	return s.done
}

func (s *SFTPSession) Wait() (int, error) {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.waitErr
}

func (s *SFTPSession) CloseIO() {
	s.mu.Lock()
	already := s.closedIO
	s.closedIO = true
	s.mu.Unlock()
	if already {
		return
	}
	if s.Stdin != nil {
		_ = s.Stdin.Close()
	}
	if s.Stdout != nil {
		_ = s.Stdout.Close()
	}
	if s.inProcServer != nil {
		_ = s.inProcServer.Close()
	}
}

func (s *SFTPSession) TerminateAndReap() bool {
	s.CloseIO()
	if s.inProcServer != nil {
		<-s.done
		return s.TargetUID != 0
	}
	reaped := false
	if s.ScopeName != "" {
		reaped = stopSystemdScope(s.ScopeName, s.done)
	} else {
		reaped = terminateProcessGroup(s.pgid, s.done)
	}
	if s.TargetUID == 0 {
		return false
	}
	return reaped
}
