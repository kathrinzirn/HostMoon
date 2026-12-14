package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"hostmoon/modules"
)

type selection struct {
	catalog map[string]modules.Module
	enabled map[string]bool
	public  bool
}

var validName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func resolve(edition, include, exclude string) (selection, error) {
	all, err := modules.Catalog()
	s := selection{catalog: all, enabled: make(map[string]bool), public: edition == "oss"}
	if err != nil {
		return s, err
	}
	if edition != "full" && edition != "oss" {
		return s, fmt.Errorf("unknown EDITION %q, choose full or oss", edition)
	}
	if _, ok := all["core"]; !ok {
		return s, fmt.Errorf("missing core module")
	}
	// Validate the complete graph, including modules not selected in this build.
	visiting, checked := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		m, ok := all[name]
		if !ok || !validName.MatchString(name) || m.Title == "" || slices.Contains([]string{"all", "none", "site", "dev"}, name) {
			return fmt.Errorf("invalid or unavailable module %q", name)
		}
		if visiting[name] {
			return fmt.Errorf("dependency cycle at %s", name)
		}
		if checked[name] {
			return nil
		}
		visiting[name] = true
		for _, dep := range m.Requires {
			if err := visit(dep); err != nil {
				return fmt.Errorf("%s requires %w", name, err)
			}
			if !m.Private && all[dep].Private {
				return fmt.Errorf("%s requires a private component %s", name, dep)
			}
		}
		checked[name], visiting[name] = true, false
		return nil
	}
	for name := range all {
		if err := visit(name); err != nil {
			return s, err
		}
	}
	blocked := map[string]bool{}
	for name, m := range all {
		blocked[name] = s.public && m.Private
	}
	if exclude != "" {
		for _, item := range strings.Split(exclude, ",") {
			name := strings.TrimSpace(item)
			if _, ok := all[name]; !ok || name == "core" {
				return s, fmt.Errorf("cannot exclude %q", name)
			}
			blocked[name] = true
		}
	}
	var enable func(string) error
	enable = func(name string) error {
		if s.enabled[name] {
			return nil
		}
		m, ok := all[name]
		if !ok || blocked[name] {
			return fmt.Errorf("unavailable module %q", name)
		}
		for _, dep := range m.Requires {
			if err := enable(dep); err != nil {
				return fmt.Errorf("%s requires %w", name, err)
			}
		}
		s.enabled[name] = true
		return nil
	}
	if err := enable("core"); err != nil {
		return s, err
	}
	switch include {
	case "", "all":
		// Removing a dependency from the default set also removes its dependents.
		for _, name := range slices.Sorted(maps.Keys(all)) {
			_ = enable(name)
		}
	case "none":
	default:
		for _, item := range strings.Split(include, ",") {
			if err := enable(strings.TrimSpace(item)); err != nil {
				return s, err
			}
		}
	}
	return s, nil
}

func (s selection) names(agent bool) string {
	names := []string{"core"}
	for _, name := range slices.Sorted(maps.Keys(s.enabled)) {
		if name != "core" && (!agent || s.catalog[name].Agent) {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}

func (s selection) list() {
	for _, name := range slices.Sorted(maps.Keys(s.catalog)) {
		status := "−"
		if s.enabled[name] {
			status = "+"
		}
		m := s.catalog[name]
		req := ""
		if len(m.Requires) > 0 {
			req = "  → " + strings.Join(m.Requires, ",")
		}
		fmt.Printf("  %s %-10s %s%s\n", status, name, m.Title, req)
	}
	fmt.Println("Server ", s.names(false))
	fmt.Println("Agent  ", s.names(true))
}
