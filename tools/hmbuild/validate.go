package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// Verify the finished tree, including metadata, paths and generated lockfiles.
// Patterns live in the excluded module, so a distribution carries no list of
// private paths, keywords or upstream module names.
func (s selection) verifyExport(root string) error {
	denied := make(map[string]*regexp.Regexp)
	for name, mod := range s.catalog {
		if mod.ExcludedPattern == "" {
			continue
		}
		rx, err := regexp.Compile(mod.ExcludedPattern)
		if err != nil {
			return fmt.Errorf("invalid exclusion for %s: %w", name, err)
		}
		if !s.enabled[name] {
			denied[name] = rx
		}
	}
	if len(denied) == 0 {
		return nil
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for mod, rx := range denied {
			if rx.MatchString(name) || rx.Match(b) {
				return fmt.Errorf("%s: contains a reference to excluded module %s", name, mod)
			}
		}
		return nil
	})
}
