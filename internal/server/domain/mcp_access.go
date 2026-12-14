package domain

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// DeriveMCPPublicURL 从 control-url 推导出公网 MCP 端点地址（默认 https://<host>/mcp）。
func DeriveMCPPublicURL(controlURL string) string {
	raw := strings.TrimSpace(controlURL)
	if raw == "" {
		return "https://localhost/mcp"
	}
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		scheme := u.Scheme
		if scheme == "" {
			scheme = "https"
		}
		return fmt.Sprintf("%s://%s/mcp", scheme, u.Host)
	}
	return strings.TrimRight(raw, "/") + "/mcp"
}

func (s *Service) publicMCPURL() string {
	if raw := strings.TrimSpace(s.Cfg.MCPPublicURL); raw != "" {
		return raw
	}
	return DeriveMCPPublicURL(s.Cfg.ControlPublicURL)
}

func (s *Service) isManagedEgress(ip string) (bool, error) {
	if s.GW == nil {
		return false, nil
	}
	return s.GW.HasManagedEgressIP(ip)
}

func checkMCPNetworks(ip string, pol *storage.ImmutableAccessPolicy) error {
	if !pol.Policy.MCPPublicEnabled && !IPInPrefixes(ip, pol.LANPrefixes) {
		return fmt.Errorf("%w: mcp public access disabled", ErrForbidden)
	}
	// 共用的是管理端明确填写的地址，不继承管理端的公网或内网放行规则。
	// 只有独立模式允许留空；未知模式和意外变空的共享名单都拒绝访问。
	allowed := false
	switch pol.Policy.MCPAllowlistMode {
	case model.MCPAllowlistIndependent:
		allowed = len(pol.Policy.MCPAllowCIDRs) == 0 || IPInPrefixes(ip, pol.MCPAllowPrefixes)
	case model.MCPAllowlistAdmin:
		allowed = IPInPrefixes(ip, pol.AdminAllowPrefixes)
	case model.MCPAllowlistCombined:
		allowed = IPInPrefixes(ip, pol.AdminAllowPrefixes) || IPInPrefixes(ip, pol.MCPAllowPrefixes)
	}
	if !allowed {
		return fmt.Errorf("%w: client ip not in mcp allowlist", ErrForbidden)
	}
	return nil
}

// CheckMCPSource 对已解析的真实来源同时应用固定网段和动态出口规则。空集合拒绝全部。
func (s *Service) CheckMCPSource(ip string, pol *storage.ImmutableAccessPolicy) error {
	if err := checkMCPNetworks(ip, pol); err != nil {
		return err
	}
	if pol.Policy.MCPManagedEgressOnly {
		matched, err := s.isManagedEgress(ip)
		if err != nil {
			return fmt.Errorf("mcp egress check unavailable")
		}
		if !matched {
			return fmt.Errorf("%w: client ip is not a managed node egress", ErrForbidden)
		}
	}
	return nil
}

// RecheckMCPSource 在等待数据后、交付前调用。代理信任边界改变时旧地址不再可靠，需重新连接。
func (s *Service) RecheckMCPSource(caller Caller) error {
	if caller.Via != "mcp" {
		return nil
	}
	now, err := s.Meta.GetAccessPolicyImmutable()
	if err != nil {
		return err
	}
	if first := caller.MCPAccessAtAuth; first != nil && first != now {
		if !slices.Equal(first.TrustedProxyPrefixes, now.TrustedProxyPrefixes) ||
			(!first.Policy.MCPRequirePQ && now.Policy.MCPRequirePQ) {
			return fmt.Errorf("%w: MCP access policy changed, reconnect required", ErrForbidden)
		}
	}
	return s.CheckMCPSource(caller.SourceIP, now)
}

func hasIPEntry(entries []string) bool {
	return slices.ContainsFunc(entries, func(value string) bool { return strings.TrimSpace(value) != "" })
}

func validateMCPAllowlist(pol model.AccessPolicy) error {
	switch pol.MCPAllowlistMode {
	case model.MCPAllowlistIndependent:
	case model.MCPAllowlistAdmin:
		if !hasIPEntry(pol.AdminAllowCIDRs) {
			return fmt.Errorf("共用管理端白名单时，请先填写管理端允许的 IP 或网段")
		}
	case model.MCPAllowlistCombined:
		if !hasIPEntry(pol.AdminAllowCIDRs) && !hasIPEntry(pol.MCPAllowCIDRs) {
			return fmt.Errorf("合并两份名单时，请至少填写一个允许的 IP 或网段")
		}
	default:
		return fmt.Errorf("invalid mcp_allowlist_mode %q (allowed: independent, admin, combined)", pol.MCPAllowlistMode)
	}
	return nil
}

// mcpGrantSession 将直连凭证绑定到签发它的全局管理员 Token。
func (s *Service) mcpGrantSession(caller Caller) (string, time.Time, error) {
	expiry := caller.SessionExpiresAt
	if strings.TrimSpace(caller.TokenID) == "" {
		return "", time.Time{}, fmt.Errorf("%w: direct ssh grant via MCP requires an authenticated admin_full token id", ErrForbidden)
	}
	toks, terr := s.Meta.ListAPITokens()
	if terr != nil {
		return "", time.Time{}, terr
	}
	var matched *model.APIToken
	for i := range toks {
		if toks[i].ID == caller.TokenID {
			matched = &toks[i]
			break
		}
	}
	if matched == nil || matched.Revoked || matched.Scope != model.ScopeAdminFull || len(matched.AllowedHosts) > 0 || len(matched.AllowedTags) > 0 {
		return "", time.Time{}, fmt.Errorf("%w: mcp token is revoked, scoped, or not admin_full", ErrForbidden)
	}
	if matched.ExpiresAt != nil {
		expiry = *matched.ExpiresAt
	}
	return storage.MCPSSHSessionPrefix + caller.TokenID, expiry, nil
}
