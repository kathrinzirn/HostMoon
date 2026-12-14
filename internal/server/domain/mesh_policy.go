package domain

import (
	"fmt"
	"strings"

	"hostmoon/pkg/model"
)

type MeshSyncOptions struct {
	IncludeTCP      bool       `json:"include_tcp"`
	Strategy        string     `json:"strategy"`
	Representatives []string   `json:"representatives"`
	Links           []MeshPair `json:"links"`
	MaxPerSource    int        `json:"max_per_source"`
	Reconcile       bool       `json:"reconcile"`
}
type MeshPair struct {
	A string `json:"a"`
	B string `json:"b"`
}

type meshPolicy struct {
	mode            string
	representatives map[string]bool
	links           map[MeshPair]bool
}

func (o MeshSyncOptions) policy(hosts []model.Host) (meshPolicy, error) {
	p := meshPolicy{o.Strategy, make(map[string]bool), make(map[MeshPair]bool)}
	if p.mode == "" {
		p.mode = "full"
	}
	if (p.mode != "full" && p.mode != "regional" && p.mode != "selected") || o.MaxPerSource < 0 {
		return p, fmt.Errorf("%w: invalid mesh strategy or budget", ErrBadRequest)
	}
	if (p.mode == "selected" && len(o.Links) == 0) || (p.mode != "regional" && len(o.Representatives) > 0) || (p.mode == "full" && len(o.Links) > 0) {
		return p, fmt.Errorf("%w: invalid representatives or links for mesh strategy", ErrBadRequest)
	}
	active := map[string]bool{}
	for _, h := range hosts {
		active[h.ID] = h.Kind == model.HostKindAgent && h.Status != model.HostStatusRetired
	}
	for _, id := range o.Representatives {
		if !active[id] {
			return p, fmt.Errorf("%w: unknown mesh representative %q", ErrBadRequest, id)
		}
		p.representatives[id] = true
	}
	for _, pair := range o.Links {
		if pair.A == pair.B || !active[pair.A] || !active[pair.B] {
			return p, fmt.Errorf("%w: invalid mesh link %q to %q", ErrBadRequest, pair.A, pair.B)
		}
		a, b := model.CanonicalHostPair(pair.A, pair.B)
		p.links[MeshPair{a, b}] = true
	}
	return p, nil
}
func (p meshPolicy) allows(a, b model.Host) bool {
	if p.mode == "full" {
		return true
	}
	first, second := model.CanonicalHostPair(a.ID, b.ID)
	if p.links[MeshPair{first, second}] {
		return true
	}
	return p.mode == "regional" && ((strings.TrimSpace(a.Region) != "" && strings.EqualFold(strings.TrimSpace(a.Region), strings.TrimSpace(b.Region))) || (p.representatives[a.ID] && p.representatives[b.ID]))
}
