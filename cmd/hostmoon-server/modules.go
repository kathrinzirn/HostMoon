package main

import (
	"context"
	"fmt"
	"log"
	"net/http"

	"hostmoon/internal/server/agentgw"
	"hostmoon/internal/server/api"
	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/storage"
)

// Server modules bind flags before Parse. Lifecycle callbacks run in the same
// order as the declarations below, without package init side effects.
type serverModule struct {
	configure   func(*domain.Config) error
	gateway     func(*domain.Service, *agentgw.EventCallbacks)
	online      func(*domain.Service, string)
	recover     func(*storage.MetaStore)
	start       func(context.Context, *domain.Service)
	beforePurge func(*storage.MetaStore) error
	afterPurge  func(*storage.MetaStore) error
	listener    func(*api.Servers) endpoint
}

type endpoint struct {
	name, addr string
	handler    http.Handler
}

func serverModules() []serverModule {
	return []serverModule{
		// hm:if network
		networkModule(),
		// hm:end
		// hm:if mcp
		mcpModule(),
		// hm:end
	}
}

// Don't delete the source history when a prerequisite archive failed.
func maintainHistory(mods []serverModule, meta *storage.MetaStore, keepDays int) error {
	for _, mod := range mods {
		if mod.beforePurge != nil {
			if err := mod.beforePurge(meta); err != nil {
				return fmt.Errorf("archive: %w", err)
			}
		}
	}
	if n, err := meta.PurgeOldHistory(keepDays); err != nil {
		log.Printf("[storage] meta history purge error: %v", err)
	} else if n > 0 {
		log.Printf("[storage] meta history purged %d expired records (keep=%dd)", n, keepDays)
	}
	for _, mod := range mods {
		if mod.afterPurge != nil {
			if err := mod.afterPurge(meta); err != nil {
				return fmt.Errorf("prune: %w", err)
			}
		}
	}
	return nil
}
