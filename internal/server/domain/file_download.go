package domain

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"hostmoon/internal/filesnapshot"
)

func (s *Service) agentBinaryPath(goos, goarch string) (name, path string, err error) {
	if !slices.Contains([]string{"linux", "darwin"}, goos) || !slices.Contains([]string{"amd64", "arm64"}, goarch) {
		return "", "", fmt.Errorf("unsupported platform: %s/%s", goos, goarch)
	}
	name = fmt.Sprintf("hostmoon-agent-%s-%s", goos, goarch)
	return name, filepath.Join(s.Cfg.BinDistDir, name), nil
}

// ReadAgentBinary 对实际读取的版本签名，防止分发目录轮换时使用旧路径缓存中的摘要或签名。
func (s *Service) ReadAgentBinary(ctx context.Context, goos, goarch string, offset int64, limit int, expected string) (filesnapshot.Chunk, string, error) {
	name, path, err := s.agentBinaryPath(goos, goarch)
	if err != nil {
		return filesnapshot.Chunk{}, "", err
	}
	chunk, err := filesnapshot.Read(ctx, path, offset, limit, expected)
	if err != nil {
		return filesnapshot.Chunk{}, "", err
	}
	return chunk, s.Auth.SignReleaseDigest([]byte(name + ":" + chunk.SHA256)), nil
}
