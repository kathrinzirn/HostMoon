package protocol

import (
	"slices"
	"strings"
)

// NormalizeBuildModules 使用副本比较构建清单，保留原始上报顺序以及本版本不认识的模块。
func NormalizeBuildModules(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func SameBuildModules(a, b []string) bool {
	return slices.Equal(NormalizeBuildModules(a), NormalizeBuildModules(b))
}

// RemovedBuildModules 返回当前构建中会因升级而丢失的模块，便于迁移前明确列出。
func RemovedBuildModules(current, target []string) []string {
	next := NormalizeBuildModules(target)
	return slices.DeleteFunc(NormalizeBuildModules(current), func(name string) bool {
		_, found := slices.BinarySearch(next, name)
		return found
	})
}
