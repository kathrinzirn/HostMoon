package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"hostmoon/modules"
)

// verifyAgentPackages checks the bind-mounted files as the actual service user.
func verifyAgentPackages(dir string) error {
	manifest, err := os.ReadFile(filepath.Join(dir, "AGENT_MODULES"))
	if err != nil {
		return err
	}
	expected := make(map[string]string, 4)
	list, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return err
	}
	want := fmt.Sprintf("%s\n%s\n%x\n", Version, modules.Agent(), sha256.Sum256(list))
	if string(manifest) != want {
		return fmt.Errorf("agent distribution does not match this build (version %s, modules %s) or its checksums", Version, modules.Agent())
	}
	for _, line := range strings.Split(strings.TrimSpace(string(list)), "\n") {
		parts := strings.Fields(line)
		if len(parts) != 2 || expected[parts[1]] != "" {
			return fmt.Errorf("invalid SHA256SUMS entry")
		}
		expected[parts[1]] = parts[0]
	}
	if len(expected) != 4 {
		return fmt.Errorf("expected four Agent packages")
	}
	for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		name := "hostmoon-agent-" + platform
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		digest := sha256.New()
		size, err := io.Copy(digest, f)
		f.Close()
		if err != nil {
			return err
		}
		if size == 0 || expected[name] != hex.EncodeToString(digest.Sum(nil)) {
			return fmt.Errorf("checksum mismatch for %s", name)
		}
	}
	return nil
}
