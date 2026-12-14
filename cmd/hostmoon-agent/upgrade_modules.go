package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"hostmoon/modules"
	"hostmoon/pkg/protocol"
)

var errModuleMigration = errors.New("请先使用原构建迁移并清理相关资源")

func checkRetainedModules(next []string) error {
	if !slices.Contains(protocol.NormalizeBuildModules(next), "core") {
		return errors.New("目标 Agent 模块清单缺少 core")
	}
	current := strings.Split(modules.Agent(), ",")
	if removed := protocol.RemovedBuildModules(current, next); modules.NeedsMigration(removed) {
		return fmt.Errorf("目标构建将移除模块 %s，%w", strings.Join(removed, ","), errModuleMigration)
	}
	return nil
}

// 只执行已经通过签名、摘要、版本及平台检查的暂存文件。旧控制面可能没有目标清单，
// 此时仍需核对实际包中的能力，避免替换后丢失清理本机资源所需的实现。
func checkStagedModules(ctx context.Context, path, version string, target []string) error {
	out, err := exec.CommandContext(ctx, path, "modules").CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		var exitErr *exec.ExitError
		if len(target) == 0 && legacyAgentRelease(version) && errors.As(err, &exitErr) && exitErr.ExitCode() == 1 &&
			strings.HasSuffix(text, "unknown subcommand: modules") {
			return nil
		}
		return fmt.Errorf("无法核验升级包的模块清单: %w", err)
	}
	actual := strings.Split(text, ",")
	if len(target) > 0 && !protocol.SameBuildModules(actual, target) {
		return errors.New("升级包的模块清单与控制面指定的目标不一致")
	}
	return checkRetainedModules(actual)
}

// 1.4.23 之前的正式版本没有 modules 子命令。版本不明时不能按旧版放行。
func legacyAgentRelease(version string) bool {
	parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(version, "v"), "V"), ".")
	if len(parts) != 3 {
		return false
	}
	var parsed [3]uint64
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return false
		}
		parsed[i] = n
	}
	return slices.Compare(parsed[:], []uint64{1, 4, 22}) <= 0
}
