package api

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/mcp"
	"hostmoon/pkg/model"
)

type mcpGateway struct {
	server     *mcp.Server
	tokenLimit *tokenBucket
}

func newMCPGateway(svc *domain.Service) *mcpGateway {
	return &mcpGateway{server: mcp.NewServer(svc), tokenLimit: newTokenBucket()}
}

func (s *Servers) requireMCPAuth(next func(http.ResponseWriter, *http.Request, domain.Caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		immPol, err := s.svc.Meta.GetAccessPolicyImmutable()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "access policy unavailable"})
			return
		}
		pol := immPol.Policy
		ip := resolveClientIPWithPrefixes(r, immPol.TrustedProxyPrefixes)

		if err := s.svc.CheckMCPSource(ip, immPol); err != nil {
			code := http.StatusForbidden
			if !errors.Is(err, domain.ErrForbidden) {
				code = http.StatusServiceUnavailable
			}
			writeJSON(w, code, map[string]any{"error": err.Error()})
			return
		}
		if pol.MCPRequirePQ {
			if info, err := verifyMCPPostQuantumTLS(r, pol); err != nil {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"error":        err.Error(),
					"tls_protocol": info.Protocol,
					"tls_curve":    info.Curve,
					"tls_cipher":   info.Cipher,
				})
				return
			}
		}
		bearer := extractBearer(r)
		if bearer == "" {
			writeJSON(w, 401, map[string]any{"error": "Bearer token required"})
			return
		}
		tok, err := s.svc.Meta.AuthenticateAPIToken(bearer)
		if err != nil {
			writeJSON(w, 401, map[string]any{"error": "invalid or expired token"})
			return
		}
		// P0-11：落实 AccessPolicy.MCPRateLimitPerMin 按 Token 限流
		limitPerMin := pol.MCPRateLimitPerMin
		if limitPerMin <= 0 {
			limitPerMin = 60
		}
		if !s.mcp.tokenLimit.Allow(tok.ID, limitPerMin) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "mcp rate limit exceeded"})
			return
		}
		caller := domain.Caller{
			Actor:           "mcp:" + tok.Name,
			SourceIP:        ip,
			Scope:           tok.Scope,
			TokenID:         tok.ID,
			Via:             "mcp",
			MCPAccessAtAuth: immPol,
			AllowedTags:     tok.AllowedTags,
			AllowedHosts:    tok.AllowedHosts,
		}
		if !caller.CanRead() {
			writeJSON(w, 403, map[string]any{"error": "invalid token scope"})
			return
		}
		next(w, r, caller)
	}
}

type mcpTLSInfo struct {
	Protocol string
	Curve    string
	Cipher   string
}

// verifyMCPPostQuantumTLS 校验公网 MCP 端点是否满足后量子 TLS 1.3（ML-KEM）要求。
// 仅信任直连 TLS 状态或来自 TrustedProxies（如本机 Nginx）覆写的 X-HostMoon-TLS-* 头，防外部伪造。
func verifyMCPPostQuantumTLS(r *http.Request, pol model.AccessPolicy) (mcpTLSInfo, error) {
	if r.TLS != nil {
		info := mcpTLSInfo{
			Protocol: tls.VersionName(r.TLS.Version),
			Curve:    r.TLS.CurveID.String(),
			Cipher:   tls.CipherSuiteName(r.TLS.CipherSuite),
		}
		if r.TLS.Version != tls.VersionTLS13 {
			return info, fmt.Errorf("mcp endpoint requires TLS 1.3 with ML-KEM (got %s)", info.Protocol)
		}
		switch r.TLS.CurveID {
		case tls.SecP384r1MLKEM1024, tls.X25519MLKEM768, tls.SecP256r1MLKEM768:
		default:
			return info, fmt.Errorf("mcp endpoint requires post-quantum ML-KEM key exchange (got %s); disable 'mcp_require_pq' in Access Policy to allow classical TLS 1.3 clients", info.Curve)
		}
		return info, nil
	}

	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	if !ipInAnyCIDR(remoteHost, pol.TrustedProxies) {
		return mcpTLSInfo{}, errors.New("mcp endpoint requires post-quantum ML-KEM TLS (untrusted plaintext source)")
	}
	info := mcpTLSInfo{
		Protocol: strings.TrimSpace(r.Header.Get("X-HostMoon-TLS-Protocol")),
		Curve:    strings.TrimSpace(r.Header.Get("X-HostMoon-TLS-Curve")),
		Cipher:   strings.TrimSpace(r.Header.Get("X-HostMoon-TLS-Cipher")),
	}
	if info.Protocol != "TLSv1.3" {
		return info, fmt.Errorf("mcp endpoint requires TLSv1.3 with ML-KEM (got protocol %q)", info.Protocol)
	}
	switch strings.ToUpper(info.Curve) {
	case "X25519MLKEM768", "SECP256R1MLKEM768", "SECP384R1MLKEM1024", "MLKEM1024", "MLKEM768":
	default:
		return info, fmt.Errorf("mcp endpoint requires post-quantum ML-KEM key exchange (got curve %q); disable 'mcp_require_pq' in Access Policy to allow classical TLS 1.3 clients", info.Curve)
	}
	if info.Cipher != "" && info.Cipher != "TLS_AES_256_GCM_SHA384" {
		return info, fmt.Errorf("mcp endpoint requires TLS_AES_256_GCM_SHA384 (got %q)", info.Cipher)
	}
	return info, nil
}
