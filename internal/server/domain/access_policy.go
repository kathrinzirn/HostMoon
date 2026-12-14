package domain

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// AccessPolicyPatch 区分未提交、显式关闭和清空网段。旧客户端保存时不能误关新限制。
type AccessPolicyPatch struct {
	AdminMode       *model.AccessMode `json:"admin_mode"`
	TrustedProxies  *[]string         `json:"trusted_proxies"`
	LANAllowCIDRs   *[]string         `json:"lan_allow_cidrs"`
	AdminAllowCIDRs *[]string         `json:"admin_allow_cidrs"`
	// hm:if mcp
	MCPPublicEnabled     *bool                  `json:"mcp_public_enabled"`
	MCPRequirePQ         *bool                  `json:"mcp_require_pq"`
	MCPManagedEgressOnly *bool                  `json:"mcp_managed_egress_only"`
	MCPAllowlistMode     model.MCPAllowlistMode `json:"mcp_allowlist_mode,omitempty"`
	MCPAllowCIDRs        *[]string              `json:"mcp_allow_cidrs"`
	MCPRateLimitPerMin   *int                   `json:"mcp_rate_limit_per_min"`
	// hm:end
	UpdatedAt *time.Time `json:"updated_at"`
}

func (p AccessPolicyPatch) apply(pol *model.AccessPolicy) {
	if p.AdminMode != nil {
		pol.AdminMode = *p.AdminMode
	}
	if p.TrustedProxies != nil {
		pol.TrustedProxies = *p.TrustedProxies
	}
	if p.LANAllowCIDRs != nil {
		pol.LANAllowCIDRs = *p.LANAllowCIDRs
	}
	if p.AdminAllowCIDRs != nil {
		pol.AdminAllowCIDRs = *p.AdminAllowCIDRs
	}
	// hm:if mcp
	if p.MCPPublicEnabled != nil {
		pol.MCPPublicEnabled = *p.MCPPublicEnabled
	}
	if p.MCPRequirePQ != nil {
		pol.MCPRequirePQ = *p.MCPRequirePQ
	}
	if p.MCPManagedEgressOnly != nil {
		pol.MCPManagedEgressOnly = *p.MCPManagedEgressOnly
	}
	if p.MCPAllowlistMode != "" {
		pol.MCPAllowlistMode = p.MCPAllowlistMode
	}
	if p.MCPAllowCIDRs != nil {
		pol.MCPAllowCIDRs = *p.MCPAllowCIDRs
	}
	if p.MCPRateLimitPerMin != nil {
		pol.MCPRateLimitPerMin = *p.MCPRateLimitPerMin
	}
	// hm:end
}

type AccessPolicyView struct {
	Policy          model.AccessPolicy `json:"policy"`
	CurrentClientIP string             `json:"current_client_ip"`
	// hm:if mcp
	CurrentClientIsManagedEgress bool `json:"current_client_is_managed_egress"`
	// hm:end
}

func (s *Service) GetAccessPolicy(caller Caller) (AccessPolicyView, error) {
	var view AccessPolicyView
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return view, err
	}
	if err := s.Meta.GetSetting("access_policy", &view.Policy); err != nil {
		return view, err
	}
	view.CurrentClientIP = caller.SourceIP
	// hm:if mcp
	matched, err := s.isManagedEgress(caller.SourceIP)
	view.CurrentClientIsManagedEgress = matched
	if err != nil {
		return view, err
	}
	// hm:end
	return view, nil
}

func IPInPrefixes(ip string, prefixes []netip.Prefix) bool {
	if len(prefixes) == 0 {
		return false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func AdminIPAllowed(ip string, pol *storage.ImmutableAccessPolicy) bool {
	if pol == nil {
		return false
	}
	switch pol.Policy.AdminMode {
	case model.AccessLANOnly:
		return IPInPrefixes(ip, pol.LANPrefixes)
	case model.AccessAllowlist:
		return IPInPrefixes(ip, pol.LANPrefixes) || IPInPrefixes(ip, pol.AdminAllowPrefixes)
	case model.AccessPublic:
		return true
	default:
		return false
	}
}

// ValidateAccessPolicy 只校验当前构建启用的访问策略，保留其它接入端的既有配置。
func ValidateAccessPolicy(pol model.AccessPolicy) error {
	switch pol.AdminMode {
	case model.AccessLANOnly, model.AccessAllowlist, model.AccessPublic:
	default:
		return fmt.Errorf("invalid admin_mode %q (allowed: lan_only, allowlist, public)", pol.AdminMode)
	}
	lists := [][]string{pol.LANAllowCIDRs, pol.AdminAllowCIDRs, pol.TrustedProxies}
	// hm:if mcp
	if err := validateMCPAllowlist(pol); err != nil {
		return err
	}
	lists = append(lists, pol.MCPAllowCIDRs)
	// hm:end
	for _, list := range lists {
		for _, raw := range list {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			if strings.Contains(raw, "/") {
				if _, _, err := net.ParseCIDR(raw); err != nil {
					return fmt.Errorf("invalid cidr %q: %w", raw, err)
				}
			} else if net.ParseIP(raw) == nil {
				return fmt.Errorf("invalid ip %q in access policy", raw)
			}
		}
	}
	return nil
}

func (s *Service) PatchAccessPolicy(caller Caller, patch AccessPolicyPatch, force bool) (model.AccessPolicy, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return model.AccessPolicy{}, err
	}
	expected := patch.UpdatedAt
	patch.UpdatedAt = nil
	if patch == (AccessPolicyPatch{}) {
		return model.AccessPolicy{}, fmt.Errorf("%w: 请提供要修改的访问策略字段", ErrBadRequest)
	}
	checkAdmin := true
	// hm:if mcp
	if list := patch.MCPAllowCIDRs; list != nil && len(*list) > 0 && !hasIPEntry(*list) {
		return model.AccessPolicy{}, fmt.Errorf("%w: MCP 白名单不能只有空行，请填入 IP 或网段，或用空数组清除名单", ErrBadRequest)
	}
	// 浏览器不是 MCP 客户端，不能以浏览器的来源决定能否在管理端打开或关闭 MCP 限制。
	checkMCP := caller.Via == "mcp" && !force
	matched := false
	if checkMCP {
		var err error
		matched, err = s.isManagedEgress(caller.SourceIP)
		if err != nil {
			return model.AccessPolicy{}, err
		}
	}
	adminChanged := patch.AdminMode != nil || patch.LANAllowCIDRs != nil || patch.AdminAllowCIDRs != nil || patch.TrustedProxies != nil
	checkAdmin = !checkMCP || adminChanged
	// hm:end
	return s.Meta.UpdateAccessPolicy(caller.Actor, caller.SourceIP, func(pol *model.AccessPolicy) error {
		if expected != nil && !expected.Equal(pol.UpdatedAt) {
			return fmt.Errorf("%w: 访问策略已更新，请重新读取后再保存", ErrConflict)
		}
		patch.apply(pol)
		if err := ValidateAccessPolicy(*pol); err != nil {
			return err
		}
		if force {
			return nil
		}
		rules := storage.CompileAccessPolicy(*pol)
		if checkAdmin && !AdminIPAllowed(caller.SourceIP, rules) {
			return fmt.Errorf("保存后当前 IP（%s）将无法访问管理端，请先将它加入允许范围", caller.SourceIP)
		}
		// hm:if mcp
		if checkMCP && (checkMCPNetworks(caller.SourceIP, rules) != nil || pol.MCPManagedEgressOnly && !matched) {
			return fmt.Errorf("保存后当前 IP 将无法调用 MCP，请换用允许的地址或显式传 force=true")
		}
		// hm:end
		return nil
	})
}
