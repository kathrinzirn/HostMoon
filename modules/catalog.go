// Package modules describes the components present in this source distribution.
// A smaller distribution carries only the manifests it can actually build.
package modules

import (
	"embed"
	"encoding/json"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
)

const Version = "1.4.31"

//go:embed */module.json
var manifests embed.FS

type Module struct {
	ExcludedPattern string   `json:"excludedPattern,omitempty"`
	Title           string   `json:"title"`
	Requires        []string `json:"requires,omitempty"`
	Agent           bool     `json:"agent,omitempty"`
	Persistent      bool     `json:"persistent,omitempty"`
	Private         bool     `json:"private,omitempty"`
	Package         string   `json:"package,omitempty"`
	NPM             []string `json:"npm,omitempty"`
}

// Catalog returns the build manifest, keyed by component name.
func Catalog() (map[string]Module, error) {
	paths, err := fs.Glob(manifests, "*/module.json")
	if err != nil {
		return nil, err
	}
	result := make(map[string]Module, len(paths))
	for _, p := range paths {
		b, err := manifests.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var m Module
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			return nil, err
		}
		result[path.Dir(p)] = m
	}
	return result, nil
}

var built = sync.OnceValue(func() map[string]Module {
	all, err := Catalog()
	if err != nil {
		panic(err) // A corrupt embedded catalog is a build error.
	}
	return all
})

// NeedsMigration is checked by the installed Agent. Only its own manifest
// can tell whether removing a feature would orphan resources on this host.
func NeedsMigration(removed []string) bool {
	for _, name := range removed {
		if built()[name].Persistent {
			return true
		}
	}
	return false
}

var names = sync.OnceValues(func() (string, string) {
	all := built()
	server, agent := []string{"core"}, []string{"core"}
	for name, mod := range all {
		if name == "core" {
			continue
		}
		server = append(server, name)
		if mod.Agent {
			agent = append(agent, name)
		}
	}
	slices.Sort(server[1:])
	slices.Sort(agent[1:])
	return strings.Join(server, ","), strings.Join(agent, ",")
})

func Server() string { server, _ := names(); return server }
func Agent() string  { _, agent := names(); return agent }
