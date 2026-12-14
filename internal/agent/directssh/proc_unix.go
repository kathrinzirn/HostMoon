//go:build linux || darwin

package directssh

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"hostmoon/pkg/model"
)

var safeTermPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

type targetAccount struct {
	Username  string
	UID       uint32
	GID       uint32
	Groups    []uint32
	GroupsInt []int
	HomeDir   string
	WorkDir   string
	ShellPath string
}

// ShellStartOptions 启动交互 PTY Shell 的参数。
type ShellStartOptions struct {
	ConnectionID string
	TargetUser   string
	Term         string
	Cols         uint16
	Rows         uint16
	LauncherPath string // 可选：Linux systemd-run --scope 内部启动器路径
}

// ShellSession 表示一个正在运行的隔离交互 Shell 会话。
type ShellSession struct {
	PTY            *PTY
	TargetUser     string
	TargetUID      uint32
	HomeDir        string
	ScopeName      string
	LoginUIDStatus string

	cmd  *exec.Cmd
	pgid int
	done chan struct{}

	mu       sync.Mutex
	closedIO bool
	waitErr  error
	exitCode int
}

func sanitizeTerm(term string) string {
	t := strings.TrimSpace(term)
	if safeTermPattern.MatchString(t) {
		return t
	}
	return "xterm-256color"
}

func resolveTargetAccount(username string) (*targetAccount, error) {
	uName := strings.TrimSpace(username)
	if !model.ValidSSHUsername(uName) {
		return nil, fmt.Errorf("invalid target ssh username: %q", uName)
	}
	u, err := user.Lookup(uName)
	if err != nil {
		return nil, fmt.Errorf("lookup target user %q: %w", uName, err)
	}
	uid64, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("invalid uid %q for %q: %w", u.Uid, uName, err)
	}
	// P1-4：严禁非 root 账户名映射到 UID 0
	if uid64 == 0 && u.Username != "root" {
		return nil, fmt.Errorf("refused: non-root account %q maps to uid 0", u.Username)
	}
	gid64, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("invalid gid %q for %q: %w", u.Gid, uName, err)
	}

	gids, gerr := u.GroupIds()
	if gerr != nil {
		return nil, fmt.Errorf("lookup groups for %q: %w", uName, gerr)
	}
	seen := make(map[uint32]struct{}, len(gids)+1)
	groups := make([]uint32, 0, len(gids)+1)
	groupsInt := make([]int, 0, len(gids)+1)
	for _, gs := range gids {
		gv, perr := strconv.ParseUint(gs, 10, 32)
		if perr != nil {
			continue
		}
		g32 := uint32(gv)
		if _, ok := seen[g32]; !ok {
			seen[g32] = struct{}{}
			groups = append(groups, g32)
			groupsInt = append(groupsInt, int(g32))
		}
	}
	primaryGid := uint32(gid64)
	if _, ok := seen[primaryGid]; !ok {
		groups = append(groups, primaryGid)
		groupsInt = append(groupsInt, int(primaryGid))
	}

	// 非 root 进程运行时，禁止越权切换到其他 UID，防止静默退回当前用户
	curUID := uint32(os.Geteuid())
	if curUID != 0 && curUID != uint32(uid64) {
		return nil, fmt.Errorf("agent running as uid %d cannot switch to target user %q (uid %d)", curUID, uName, uid64)
	}

	workDir := "/tmp"
	if u.HomeDir != "" {
		if fi, serr := os.Stat(u.HomeDir); serr == nil && fi.IsDir() {
			workDir = u.HomeDir
		}
	}

	shellPath, err := resolveUserShell(uName)
	if err != nil {
		return nil, err
	}
	return &targetAccount{
		Username:  u.Username,
		UID:       uint32(uid64),
		GID:       primaryGid,
		Groups:    groups,
		GroupsInt: groupsInt,
		HomeDir:   u.HomeDir,
		WorkDir:   workDir,
		ShellPath: shellPath,
	}, nil
}

func resolveUserShell(username string) (string, error) {
	sh, denied := lookupPasswdShell(username)
	if denied {
		return "", fmt.Errorf("refused: login disabled by system shell for account %q", username)
	}
	if sh != "" && isExecutableFile(sh) {
		return sh, nil
	}
	candidates := []string{"/bin/bash", "/bin/sh"}
	if runtime.GOOS == "darwin" {
		candidates = []string{"/bin/zsh", "/bin/bash", "/bin/sh"}
	}
	for _, c := range candidates {
		if isExecutableFile(c) {
			return c, nil
		}
	}
	return "/bin/sh", nil
}

func lookupPasswdShell(username string) (shell string, loginDenied bool) {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) >= 7 && parts[0] == username {
			sh := strings.TrimSpace(parts[6])
			if sh == "" {
				return "", false
			}
			// P1-4：显式识别 nologin / false 禁登录账户，直接拒绝绝不回退可用 Shell
			base := filepath.Base(sh)
			if base == "nologin" || base == "false" || strings.HasSuffix(base, "nologin") {
				return "", true
			}
			return sh, false
		}
	}
	return "", false
}

func isExecutableFile(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	return fi.Mode().Perm()&0o111 != 0
}

func buildCleanShellEnv(acc *targetAccount, term string) []string {
	home := acc.HomeDir
	if home == "" {
		home = acc.WorkDir
	}
	return []string{
		"HOME=" + home,
		"USER=" + acc.Username,
		"LOGNAME=" + acc.Username,
		"SHELL=" + acc.ShellPath,
		"TERM=" + sanitizeTerm(term),
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOSTMOON_SSH=1",
	}
}

func buildCredentialIfRoot(acc *targetAccount) *syscall.Credential {
	if os.Geteuid() != 0 {
		return nil
	}
	return &syscall.Credential{
		Uid:    acc.UID,
		Gid:    acc.GID,
		Groups: acc.Groups,
	}
}

func preparePTYForAccount(pty *PTY, acc *targetAccount, cols, rows uint16) error {
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	_ = pty.SetWinSize(cols, rows)
	if os.Geteuid() == 0 && pty.SlavePath != "" {
		if err := os.Chown(pty.SlavePath, int(acc.UID), int(acc.GID)); err != nil {
			return fmt.Errorf("chown pty slave %s: %w", pty.SlavePath, err)
		}
		if err := os.Chmod(pty.SlavePath, 0o600); err != nil {
			return fmt.Errorf("chmod pty slave %s: %w", pty.SlavePath, err)
		}
	}
	return nil
}

func newRunningShellSession(cmd *exec.Cmd, pty *PTY, acc *targetAccount, scopeName, loginUIDStatus string) *ShellSession {
	pty.CloseSlave()
	homeDir := acc.HomeDir
	if homeDir == "" {
		homeDir = acc.WorkDir
	}
	sess := &ShellSession{
		PTY:            pty,
		TargetUser:     acc.Username,
		TargetUID:      acc.UID,
		HomeDir:        homeDir,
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

// Done 在 Shell 主进程退出后关闭。
func (s *ShellSession) Done() <-chan struct{} {
	return s.done
}

// Wait 阻塞等待 Shell 退出并返回退出码。
func (s *ShellSession) Wait() (int, error) {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.waitErr
}

// SetWinSize 同步终端窗口尺寸。
func (s *ShellSession) SetWinSize(cols, rows uint16) error {
	return s.PTY.SetWinSize(cols, rows)
}

// CloseIO 立即关闭 PTY master fd，切断交互 I/O 并触发 SIGHUP。
func (s *ShellSession) CloseIO() {
	s.mu.Lock()
	already := s.closedIO
	s.closedIO = true
	s.mu.Unlock()
	if !already && s.PTY != nil {
		s.PTY.Close()
	}
}

// TerminateAndReap 切断 I/O 并尽力回收会话进程/Scope，诚实返回 procsReaped。
// 按 Opus P1-e 边界：root (UID 0) 可逃逸 scope 或留下持久化，故 root 会话始终返回 procsReaped=false。
func (s *ShellSession) TerminateAndReap() bool {
	s.CloseIO()

	reaped := false
	if s.ScopeName != "" {
		reaped = stopSystemdScope(s.ScopeName, s.done)
	} else {
		reaped = terminateProcessGroup(s.pgid, s.done)
	}

	// Opus P1-e：回收保证不适用于 root
	if s.TargetUID == 0 {
		return false
	}
	return reaped
}

func terminateProcessGroup(pgid int, done <-chan struct{}) bool {
	if pgid <= 0 {
		return false
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(400 * time.Millisecond):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(600 * time.Millisecond):
			return false
		}
	}
	// 复查整个进程组是否已清空
	err := syscall.Kill(-pgid, 0)
	return errors.Is(err, syscall.ESRCH)
}
