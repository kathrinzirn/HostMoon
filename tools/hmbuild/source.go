package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"hostmoon/modules"
)

// Each manifest lists files owned by a module. A file in two manifests
// participates only when both modules are present (e.g. an adapter).
type ownership struct {
	module   string
	file     string
	patterns []string
}

func ownershipFiles() ([]ownership, error) {
	files, err := filepath.Glob("modules/*/*.json")
	if err != nil {
		return nil, err
	}
	var rules []ownership
	for _, p := range files {
		if filepath.Base(p) == "module.json" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		r := ownership{module: filepath.Base(filepath.Dir(p)), file: filepath.ToSlash(p)}
		if err = json.Unmarshal(b, &r.patterns); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		for _, pat := range r.patterns {
			if _, err := path.Match(pat, ""); err != nil || !fs.ValidPath(strings.TrimSuffix(pat, "/")) || strings.Contains(pat, "\\") {
				return nil, fmt.Errorf("invalid module path %q in %s", pat, p)
			}
		}
		rules = append(rules, r)
	}
	return rules, nil
}

func matches(pat, name string) bool {
	if strings.HasSuffix(pat, "/") {
		return strings.HasPrefix(name, pat)
	}
	ok, _ := path.Match(pat, name)
	return ok
}

// Release sources are independent of local caches and credentials. Inside
// Git the index is the inventory. An unpacked archive works without Git.
func (s selection) sourcePaths() ([]string, error) {
	var paths []string
	if _, err := os.Stat(".git"); err == nil {
		b, err := exec.Command("git", "ls-files", "-z", "--cached").Output()
		if err != nil {
			return nil, err
		}
		paths = strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
	} else {
		err := filepath.WalkDir(".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if name != "." && (slices.Contains([]string{"data", "dist", "node_modules", "testdata", "tests", "backups", "releases"}, d.Name()) || strings.HasPrefix(d.Name(), ".") && d.Name() != ".github") {
					return filepath.SkipDir
				}
			} else {
				paths = append(paths, filepath.ToSlash(name))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return slices.DeleteFunc(paths, func(name string) bool {
		if name == "internal/server/webembed/dist/.gitkeep" {
			return true
		} // recreated in every stage
		if strings.HasSuffix(name, "_test.go") || strings.Contains(path.Base(name), ".test.") {
			return true
		}
		for _, seg := range strings.Split(name, "/") {
			if slices.Contains([]string{"dist", "node_modules", "testdata", "tests", "data", "backups", "releases"}, seg) {
				return true
			}
		}
		return !s.sourceFile(name)
	}), nil
}

func (s selection) sourceFile(name string) bool {
	switch name {
	case "Makefile", "go.mod", "go.sum", "README.md", "README.zh-CN.md", "LICENSE", "NOTICE", ".gitignore", ".github/workflows/build.yml":
		return true
	}
	root, _, _ := strings.Cut(name, "/")
	switch root {
	case "internal", "cmd", "pkg", "modules", "tools", "build", "web", "docs", "deploy":
	default:
		for _, m := range s.catalog {
			if m.Package == root {
				return path.Ext(name) == ".mjs" || path.Base(name) == "package.json" || path.Base(name) == "package-lock.json"
			}
		}
		return false
	}
	if strings.HasPrefix(path.Base(name), ".") {
		return false
	}
	if strings.HasSuffix(name, "-LICENSE") {
		return true
	}
	switch path.Ext(name) {
	case ".go", ".ts", ".tsx", ".mts", ".js", ".mjs", ".css", ".svg", ".ico", ".png", ".html", ".webmanifest", ".json", ".md", ".mk", ".txt", ".conf", ".service", ".yml", ".server", ".dockerignore":
		return true
	}
	return false
}

// Only standalone comment lines are directives. Both the master source and
// the result remain valid language files. Keep markers of retained modules
// so a downstream checkout can select a smaller set without this repository.
var imageDefault = regexp.MustCompile(`(HOSTMOON_VERSION:-)[^}]+}`)

var markerPrefix = regexp.MustCompile(`^(?://|#|/\*|\{/\*|<!--)\s*hm:`)
var directive = regexp.MustCompile(`^(?://|#|/\*|\{/\*|<!--)\s*hm:(if\s+([a-z0-9_]+)|end)\s*(?:\*/\}?|-->)?$`)

func (s selection) render(name string, b []byte) ([]byte, error) {
	if !bytes.Contains(b, []byte("hm:")) {
		return b, nil
	}
	stack := []bool{true}
	var out bytes.Buffer
	lineNo := 0
	for line := range bytes.Lines(b) {
		lineNo++
		text := strings.TrimSpace(string(line))
		top := stack[len(stack)-1]
		m := directive.FindStringSubmatch(text)
		if m == nil {
			if markerPrefix.MatchString(text) {
				return nil, fmt.Errorf("%s:%d: malformed module directive", name, lineNo)
			}
			if top {
				out.Write(line)
			}
			continue
		}
		if m[1] == "end" {
			if len(stack) == 1 {
				return nil, fmt.Errorf("%s:%d: unexpected end", name, lineNo)
			}
			stack = stack[:len(stack)-1]
		} else {
			mod := m[2]
			enabled := s.enabled[mod]
			_, known := s.catalog[mod]
			switch mod {
			case "site":
				enabled = !s.public
			case "dev":
				enabled = false
			default:
				if !known {
					return nil, fmt.Errorf("%s:%d: unknown module %s", name, lineNo, mod)
				}
			}
			top = top && enabled
			stack = append(stack, top)
		}
		if top {
			out.Write(line)
		}
	}
	if len(stack) != 1 {
		return nil, fmt.Errorf("%s: unterminated module block", name)
	}
	if strings.HasSuffix(name, ".go") {
		src, err := format.Source(out.Bytes())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return src, nil
	}
	return out.Bytes(), nil
}

func writeFile(root, name string, b []byte) error {
	dest := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	return os.WriteFile(dest, b, 0644)
}

func (s selection) materialize(dest string) error {
	rules, err := ownershipFiles()
	if err != nil {
		return err
	}
	files, err := s.sourcePaths()
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	seen := map[string]bool{}
	for _, f := range files {
		if !fs.ValidPath(f) {
			return fmt.Errorf("invalid source path: %s", f)
		}
		if strings.HasPrefix(f, "modules/") && strings.Count(f, "/") > 1 {
			mod := strings.Split(f, "/")[1]
			if _, ok := s.catalog[mod]; !ok {
				return fmt.Errorf("missing module.json for %s", mod)
			}
			if !s.enabled[mod] || path.Base(f) != "module.json" {
				continue
			}
		}
		keep := true
		for _, rule := range rules {
			for _, pat := range rule.patterns {
				if matches(pat, f) {
					seen[pat] = true
					keep = keep && s.enabled[rule.module]
				}
			}
		}
		if !keep {
			continue
		}
		info, err := os.Lstat(f)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected regular source: %s", f)
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if f == "deploy/docker/docker-compose.yml" {
			// Give each composition an independent default image tag. An
			// operator's HOSTMOON_VERSION override remains authoritative.
			variant := strings.ReplaceAll(s.names(false), ",", "-")
			raw = imageDefault.ReplaceAll(raw, []byte("${1}"+modules.Version+"-"+variant+"}"))
		}
		b, err := s.render(f, raw)
		if err != nil {
			return err
		}
		if err := writeFile(dest, f, b); err != nil {
			return err
		}
		kept[f] = true
	}
	for _, rule := range rules {
		var deps []string
		for _, pat := range rule.patterns {
			if !seen[pat] {
				return fmt.Errorf("%s: pattern %q did not match any source", rule.file, pat)
			}
			if !s.enabled[rule.module] {
				continue
			}
			for f := range kept {
				if matches(pat, f) {
					deps = append(deps, pat)
					break
				}
			}
		}
		if len(deps) > 0 {
			b, err := json.MarshalIndent(deps, "", "  ")
			if err != nil {
				return err
			}
			if err := writeFile(dest, rule.file, append(b, '\n')); err != nil {
				return err
			}
		}
	}
	if err := writeFile(dest, "internal/server/webembed/dist/.gitkeep", nil); err != nil {
		return err
	}
	if err := s.dependencies(dest); err != nil {
		return err
	}
	return s.verifyExport(dest)
}
