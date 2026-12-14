package main

import (
	// hm:if network
	"context"
	// hm:end
	"flag"
	"strings"

	"hostmoon/internal/server/api"
	"hostmoon/internal/server/domain"
)

func mcpModule() serverModule {
	addr := flag.String("mcp-listen", envOr("HOSTMOON_MCP_LISTEN", "127.0.0.1:18931"), "public MCP gateway listen addr")
	url := flag.String("mcp-url", envOr("HOSTMOON_MCP_URL", ""), "public MCP endpoint URL (default derived from --control-url as <scheme>://<host>/mcp)")
	return serverModule{
		configure: func(cfg *domain.Config) error {
			cfg.MCPPublicURL = strings.TrimSpace(*url)
			if cfg.MCPPublicURL == "" {
				cfg.MCPPublicURL = domain.DeriveMCPPublicURL(cfg.ControlPublicURL)
			}
			return nil
		},
		// hm:if network
		start: func(ctx context.Context, svc *domain.Service) {
			go svc.GW.RunManagedEgress(ctx, svc.Cfg.AgentPublicAddr)
		},
		// hm:end
		listener: func(servers *api.Servers) endpoint { return endpoint{"public-mcp", *addr, servers.MCPHandler()} },
	}
}
