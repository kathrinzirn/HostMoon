package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// Use npm's lock resolver offline: removing a direct dependency also drops
// transitive packages that have no surviving consumer, without upgrading any.
func (s selection) dependencies(dir string) error {
	var remove []string
	var packages = []string{"web"}
	for name, m := range s.catalog {
		if !s.enabled[name] {
			remove = append(remove, m.NPM...)
		} else if m.Package != "" {
			packages = append(packages, m.Package)
		}
	}
	for _, p := range packages {
		root := filepath.Join(dir, p)
		name := filepath.Join(root, "package.json")
		src, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(src, &doc); err != nil {
			return err
		}
		changed := false
		for _, key := range []string{"scripts", "dependencies", "devDependencies"} {
			if doc[key] == nil {
				continue
			}
			var entries map[string]string
			if err := json.Unmarshal(doc[key], &entries); err != nil {
				return err
			}
			if key == "scripts" {
				delete(entries, "test")
			} else if p == "web" {
				for pkg := range entries {
					if slices.ContainsFunc(remove, func(pat string) bool { return matches(pat, pkg) }) {
						delete(entries, pkg)
						changed = true
					}
				}
			}
			doc[key], err = json.Marshal(entries)
			if err != nil {
				return err
			}
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(name, append(b, '\n'), 0644); err != nil {
			return err
		}
		if changed {
			if err := run(root, "npm", "install", "--package-lock-only", "--offline", "--ignore-scripts", "--no-fund", "--no-audit"); err != nil {
				return fmt.Errorf("update npm lock: %w", err)
			}
		}
	}
	return run(dir, "go", "mod", "tidy")
}
