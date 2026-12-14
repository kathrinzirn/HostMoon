package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hostmoon/pkg/protocol"
)

const systemdUnit = "hostmoon-agent.service"

var launchdLabel = "org.hostmoon.agent"

func launchdPlistPath() string {
	return "/Library/LaunchDaemons/" + launchdLabel + ".plist"
}

type cleanupPlan struct {
	platform, unit, dir, binary string
}

func newCleanupPlan(dir string) (cleanupPlan, error) {
	if dir == "" {
		dir = "/etc/hostmoon-agent"
	}
	abs, err := filepath.Abs(dir)
	if err != nil || abs == "/" || filepath.Clean(dir) == "." {
		return cleanupPlan{}, errors.New("invalid agent data directory")
	}
	if st, err := os.Lstat(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return cleanupPlan{}, err
	} else if st != nil && !st.IsDir() {
		// RemoveAll 对符号链接只删除链接本身，不能据此声明配置和证书已清除。
		return cleanupPlan{}, errors.New("agent data directory is not a physical directory")
	}
	bin, err := os.Executable()
	if err != nil {
		return cleanupPlan{}, err
	}
	if path, err := filepath.EvalSymlinks(bin); err == nil {
		bin = path
	}
	p := cleanupPlan{platform: runtime.GOOS, dir: abs, binary: bin}
	var marker string
	switch runtime.GOOS {
	case "linux":
		p.unit = "/etc/systemd/system/" + systemdUnit
		marker = " run --data-dir " + abs + "\n"
	case "darwin":
		p.unit = launchdPlistPath()
		marker = "<string>" + abs + "</string>"
	default:
		return p, nil
	}
	raw, err := os.ReadFile(p.unit)
	if errors.Is(err, os.ErrNotExist) {
		p.unit = "" // --foreground / --no-service
		return p, nil
	}
	if err != nil {
		return cleanupPlan{}, err
	}
	if !strings.Contains(string(raw), marker) {
		return cleanupPlan{}, errors.New("service belongs to a different agent data directory")
	}
	return p, nil
}

func cleanupLabel(pid int) string {
	return launchdLabel + ".cleanup." + strconv.Itoa(pid)
}

func (p cleanupPlan) command(pid int, install string, req protocol.SelfUninstallMsg) []string {
	args := []string{p.binary, "_uninstall", "--data-dir", p.dir, "--installation-id", install,
		"--purge=" + strconv.FormatBool(req.Purge), "--request-id", req.RequestID}
	if p.unit == "" {
		return args
	}
	args = append(args, "--service-pid", strconv.Itoa(pid))
	if p.platform == "darwin" {
		return append([]string{"/bin/launchctl", "submit", "-l", cleanupLabel(pid), "--"}, args...)
	}
	// 必须另建 transient service。普通子进程仍会随原 unit 的 cgroup 一起被终止。
	return append([]string{"systemd-run", "--no-ask-password", "--collect", "--property=Type=exec", "--"}, args...)
}

func runServiceCommand(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, args[0], args[1:]...).Run(); err != nil {
		return fmt.Errorf("%s %s: %w", args[0], args[1], err)
	}
	return nil
}

// LaunchUninstall 仅使用本机已有的安装路径。无服务的前台进程直接切换到清理入口。
func LaunchUninstall(dir, install string, req protocol.SelfUninstallMsg) error {
	p, err := newCleanupPlan(dir)
	if err != nil {
		return err
	}
	args := p.command(os.Getpid(), install, req)
	if p.unit == "" {
		return syscall.Exec(p.binary, args, os.Environ())
	}
	return runServiceCommand(args...)
}

// 只移除本次 launchctl submit 创建的临时任务。调用前已完成原服务清理和回执。
func FinishUninstallJob(servicePID int) {
	if runtime.GOOS == "darwin" && servicePID > 0 {
		_ = runServiceCommand("/bin/launchctl", "remove", cleanupLabel(servicePID))
	}
}

func checkInstallation(dir, install string) error {
	if install == "" { // 本机 uninstall 子命令不依赖有效证书。
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return err
	}
	var cfg LocalConfig
	if json.Unmarshal(raw, &cfg) != nil || cfg.InstallationID != install {
		return errors.New("agent installation changed during cleanup")
	}
	return nil
}

func removeAndCheck(path string, recursive bool) error {
	remove := os.Remove
	if recursive {
		remove = os.RemoveAll
	}
	if err := remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		return fmt.Errorf("agent cleanup incomplete: %s still present", path)
	}
	return err
}

func (p cleanupPlan) clean(purge bool, install string, servicePID int, run func(...string) error) error {
	if err := checkInstallation(p.dir, install); err != nil {
		return err
	}
	if servicePID > 0 && p.unit == "" {
		return errors.New("service definition disappeared before cleanup")
	}
	if p.unit != "" {
		var err error
		if p.platform == "linux" {
			err = run("systemctl", "disable", "--now", systemdUnit)
		} else {
			err = run("/bin/launchctl", "bootout", "system/"+launchdLabel)
		}
		if err != nil {
			return err
		}
		if servicePID > 0 {
			deadline := time.Now().Add(5 * time.Second)
			for !errors.Is(syscall.Kill(servicePID, 0), syscall.ESRCH) {
				if time.Now().After(deadline) {
					return errors.New("original agent process still present")
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		if err := checkInstallation(p.dir, install); err != nil {
			return err
		}
		if err := removeAndCheck(p.unit, false); err != nil {
			return err
		}
		if p.platform == "linux" {
			if err := run("systemctl", "daemon-reload"); err != nil {
				return err
			}
		}
	}
	// 等待服务退出后再次核验，避免回收并发重装后写入的目录。
	if err := checkInstallation(p.dir, install); err != nil {
		return err
	}
	if !purge {
		return nil
	}
	if !strings.HasPrefix(filepath.Base(p.binary), "hostmoon-agent") && install != "" {
		return errors.New("unrecognized agent executable, manual cleanup required")
	}
	if err := checkInstallation(p.dir, install); err != nil {
		return err
	}
	if err := removeAndCheck(p.dir, true); err != nil {
		return err
	}
	if strings.HasPrefix(filepath.Base(p.binary), "hostmoon-agent") {
		return removeAndCheck(p.binary, false)
	}
	return nil
}

func Uninstall(dataDir string, purge bool) error {
	return UninstallInstallation(dataDir, purge, "", 0)
}

func UninstallInstallation(dir string, purge bool, install string, servicePID int) error {
	p, err := newCleanupPlan(dir)
	if err != nil {
		return err
	}
	return p.clean(purge, install, servicePID, runServiceCommand)
}
