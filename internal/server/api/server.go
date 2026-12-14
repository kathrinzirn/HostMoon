package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/storage"
	"hostmoon/internal/server/webembed"
	"hostmoon/pkg/model"
)

const (
	maxJSONBodyBytes  = 4 << 20 // 4 MiB REST JSON 请求体上限（O-25）
	maxLoginBodyBytes = 4 << 10 // 4 KiB 登录请求体上限（紧要 P1）
	maxBucketEntries  = 4096    // 令牌桶最大键数硬上限，防随机 Key OOM（紧要 P1）
)

// tokenBucket 实现轻量无外部依赖的有界内存令牌桶限流器（P0-11 / 紧要 P1）。
type tokenBucket struct {
	mu      sync.Mutex
	buckets map[string]*bucketState
	lastGC  time.Time
}

type bucketState struct {
	tokens   float64
	lastRef  time.Time
	lastSeen time.Time
}

func newTokenBucket() *tokenBucket {
	return &tokenBucket{
		buckets: make(map[string]*bucketState),
		lastGC:  time.Now(),
	}
}

func (tb *tokenBucket) Allow(key string, perMin int) bool {
	if perMin <= 0 {
		return true
	}
	now := time.Now()
	rate := float64(perMin) / 60.0
	capTokens := float64(perMin)

	tb.mu.Lock()
	defer tb.mu.Unlock()
	if now.Sub(tb.lastGC) > 5*time.Minute {
		for k, st := range tb.buckets {
			if now.Sub(st.lastSeen) > 10*time.Minute {
				delete(tb.buckets, k)
			}
		}
		tb.lastGC = now
	}
	st, ok := tb.buckets[key]
	if !ok {
		if len(tb.buckets) >= maxBucketEntries {
			// 先回收 5 分钟未活跃的条目
			for k, v := range tb.buckets {
				if now.Sub(v.lastSeen) > 5*time.Minute {
					delete(tb.buckets, k)
				}
			}
			// 若仍达上限，淘汰最久未活跃的条目，保证内存严格有界
			if len(tb.buckets) >= maxBucketEntries {
				var oldestKey string
				var oldestAt time.Time
				for k, v := range tb.buckets {
					if oldestKey == "" || v.lastSeen.Before(oldestAt) {
						oldestKey = k
						oldestAt = v.lastSeen
					}
				}
				if oldestKey != "" {
					delete(tb.buckets, oldestKey)
				}
			}
		}
		tb.buckets[key] = &bucketState{tokens: capTokens - 1, lastRef: now, lastSeen: now}
		return true
	}
	elapsed := now.Sub(st.lastRef).Seconds()
	st.tokens += elapsed * rate
	if st.tokens > capTokens {
		st.tokens = capTokens
	}
	st.lastRef = now
	st.lastSeen = now
	if st.tokens < 1.0 {
		return false
	}
	st.tokens -= 1.0
	return true
}

// Servers 分离管理端和游客端的 HTTP 路由、认证与访问控制。
type Servers struct {
	svc *domain.Service
	// hm:if mcp
	mcp *mcpGateway
	// hm:end

	loginIPLimit    *tokenBucket
	loginUserLimit  *tokenBucket
	tgCallbackLimit *tokenBucket
	argonSem        chan struct{} // Argon2 并发信号量容量 2（P0-11）

	passkeyMu       sync.Mutex
	passkeySessions map[string]passkeyChallengeEntry

	reauthMu     sync.Mutex
	reauthProofs map[string]reauthProof

	stepupMu         sync.Mutex
	stepupChallenges map[string]sshStepUpChallenge
	stepupTokens     map[string]sshStepUpToken

	// hm:if network
	traceCacheMu sync.RWMutex
	traceCache   map[string]cachedNetTraces
	// hm:end
}

func NewServers(svc *domain.Service) *Servers {
	return &Servers{
		svc: svc,
		// hm:if mcp
		mcp: newMCPGateway(svc),
		// hm:end
		loginIPLimit:     newTokenBucket(),
		loginUserLimit:   newTokenBucket(),
		tgCallbackLimit:  newTokenBucket(),
		argonSem:         make(chan struct{}, 2),
		passkeySessions:  make(map[string]passkeyChallengeEntry),
		reauthProofs:     make(map[string]reauthProof),
		stepupChallenges: make(map[string]sshStepUpChallenge),
		stepupTokens:     make(map[string]sshStepUpToken),
		// hm:if network
		traceCache: make(map[string]cachedNetTraces),
		// hm:end
	}
}

// --- Admin Console + REST + Bootstrap Handler ---

func (s *Servers) AdminHandler() http.Handler {
	mux := http.NewServeMux()

	// 健康检查、一键安装脚本/二进制分发与 Telegram 签名回调（均独立于管理端 IP 白名单）
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"status": "ok", "time": time.Now().UTC()})
	})
	mux.HandleFunc("/bootstrap/install.sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		_, _ = w.Write([]byte(domain.InstallScriptSH))
	})
	mux.HandleFunc("/bootstrap/bin/", s.handleBootstrapBinary)
	mux.HandleFunc("/api/v1/telegram/callback", s.handleTelegramCallback)

	// 认证接口（密码登录限流 / Passkey WebAuthn / 近期重新认证 / 登出 / 改密与删除密码）
	mux.HandleFunc("/api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("/api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("/api/v1/auth/reauth", s.requireAdminAuth(s.handleReauthPassword))
	mux.HandleFunc("/api/v1/auth/passkey/status", s.handlePasskeyStatus)
	mux.HandleFunc("/api/v1/auth/passkey/login/begin", s.handlePasskeyLoginBegin)
	mux.HandleFunc("/api/v1/auth/passkey/login/finish", s.handlePasskeyLoginFinish)
	mux.HandleFunc("/api/v1/auth/passkey/reauth/begin", s.requireAdminAuth(s.handlePasskeyReauthBegin))
	mux.HandleFunc("/api/v1/auth/passkey/reauth/finish", s.requireAdminAuth(s.handlePasskeyReauthFinish))
	mux.HandleFunc("/api/v1/auth/passkey/stepup/begin", s.requireAdminAuth(s.handlePasskeyStepUpBegin))
	mux.HandleFunc("/api/v1/auth/passkey/stepup/finish", s.requireAdminAuth(s.handlePasskeyStepUpFinish))
	mux.HandleFunc("/api/v1/auth/passkeys", s.requireAdminAuth(s.handleListPasskeys))
	mux.HandleFunc("/api/v1/auth/passkeys/", s.requireAdminAuth(s.handlePasskeySubroutes))
	mux.HandleFunc("/api/v1/auth/me", s.requireAdminAuth(func(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, 200, map[string]any{"actor": caller.Actor, "scope": caller.Scope, "source_ip": caller.SourceIP})
	}))
	mux.HandleFunc("/api/v1/auth/password", s.requireAdminAuth(s.handleChangePassword))

	// 系统元数据
	mux.HandleFunc("/api/v1/system/info", s.requireAdminAuth(func(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, 200, s.svc.SystemInfo())
	}))

	// 主机与总览
	mux.HandleFunc("/api/v1/fleet/overview", s.requireAdminAuth(func(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		ov, err := s.svc.GetFleetOverview(caller)
		writeResultWithWeakETag(w, r, ov, err)
	}))
	mux.HandleFunc("/api/v1/geo/catalog", s.requireAdminAuth(func(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		catalog, err := s.svc.GetGeoCatalog(caller)
		appendVaryHeader(w.Header(), "Authorization")
		appendVaryHeader(w.Header(), "Cookie")
		writeResultWithWeakETag(w, r, catalog, err)
	}))
	mux.HandleFunc("/api/v1/folders", s.requireAdminAuth(s.handleFolders))
	mux.HandleFunc("/api/v1/folders/", s.requireAdminAuth(s.handleFolderByID))
	mux.HandleFunc("/api/v1/hosts", s.requireAdminAuth(s.handleHosts))
	mux.HandleFunc("/api/v1/hosts/upgrade-all", s.requireAdminAuth(s.handleUpgradeAllAgents))
	mux.HandleFunc("/api/v1/hosts/ssh/batch-enable", s.requireAdminAuth(s.handleBatchEnableDirectSSH))
	mux.HandleFunc("/api/v1/hosts/", s.requireAdminAuth(s.handleHostSubroutes))
	// 一键直连免密 SSH 会话与 Grant 查询/强踢（严格仅限真实 Web Session）
	mux.HandleFunc("/api/v1/ssh/grants/", s.requireAdminAuth(s.handleDirectSSHGrantByID))
	mux.HandleFunc("/api/v1/ssh/connections", s.requireAdminAuth(s.handleDirectSSHConnections))
	mux.HandleFunc("/api/v1/ssh/connections/", s.requireAdminAuth(s.handleDirectSSHConnectionSubroutes))
	// hm:if webssh
	mux.HandleFunc("/api/v1/ssh/web/sessions", s.requireAdminAuth(s.handleWebSSHSessions))
	mux.HandleFunc("/api/v1/ssh/web/sessions/", s.requireAdminAuth(s.handleWebSSHSessionSubroutes))
	// hm:end

	// 存储治理
	mux.HandleFunc("/api/v1/storage/usage", s.requireAdminAuth(s.handleStorageUsage))
	mux.HandleFunc("/api/v1/storage/retention", s.requireAdminAuth(s.handleStorageRetention))
	mux.HandleFunc("/api/v1/storage/retention/hosts/", s.requireAdminAuth(s.handleHostStorageRetention))
	mux.HandleFunc("/api/v1/storage/retention/enforce", s.requireAdminAuth(s.handleEnforceStorageRetention))

	// hm:if network
	// 全球网络拓扑、四网模板、路由追踪、多线对比与实时诊断
	mux.HandleFunc("/api/v1/network/overview", s.requireAdminAuth(s.handleNetworkOverview))
	mux.HandleFunc("/api/v1/network/backbone", s.requireAdminAuth(s.handleNetworkBackbone))
	mux.HandleFunc("/api/v1/network/targets", s.requireAdminAuth(s.handleNetTargets))
	mux.HandleFunc("/api/v1/network/targets/batch-delete", s.requireAdminAuth(s.handleBatchDeleteNetTargets))
	mux.HandleFunc("/api/v1/network/targets/", s.requireAdminAuth(s.handleNetTargetByID))
	mux.HandleFunc("/api/v1/network/series", s.requireAdminAuth(s.handleNetSeries))
	mux.HandleFunc("/api/v1/network/series/batch", s.requireAdminAuth(s.handleNetSeriesBatch))
	mux.HandleFunc("/api/v1/network/diagnose", s.requireAdminAuth(s.handleNetDiagnose))
	mux.HandleFunc("/api/v1/network/bandwidth/start", s.requireAdminAuth(s.handleBandwidthStart))
	mux.HandleFunc("/api/v1/network/bandwidth/", s.requireAdminAuth(s.handleBandwidthSubroutes))
	mux.HandleFunc("/api/v1/network/relay-routes", s.requireAdminAuth(s.handleRelayRoutes))
	mux.HandleFunc("/api/v1/network/relay-routes/evaluate", s.requireAdminAuth(s.handleEvaluateRelayRoute))
	mux.HandleFunc("/api/v1/network/mesh/sync", s.requireAdminAuth(s.handleSyncMeshTargets))
	mux.HandleFunc("/api/v1/network/tcp-mesh/", s.requireAdminAuth(s.handleEnableHostTCPMesh))
	mux.HandleFunc("/api/v1/network/china-isp/", s.requireAdminAuth(s.handleApplyChinaISP))
	mux.HandleFunc("/api/v1/network/traces", s.requireAdminAuth(s.handleNetTraces))
	mux.HandleFunc("/api/v1/network/traces/global", s.requireAdminAuth(s.handleGlobalTraces))
	mux.HandleFunc("/api/v1/network/traces/history", s.requireAdminAuth(s.handleNetTraceHistory))
	mux.HandleFunc("/api/v1/network/traces/run", s.requireAdminAuth(s.handleNetTraceRun))
	mux.HandleFunc("/api/v1/network/traces/nodes-status", s.requireAdminAuth(s.handleNetTraceNodesStatus))
	mux.HandleFunc("/api/v1/network/geo-overrides", s.requireAdminAuth(s.handleIPGeoOverrides))
	// hm:end

	// 即时命令与文件传输共用执行记录。
	mux.HandleFunc("/api/v1/runs", s.requireAdminAuth(s.handleRuns))
	mux.HandleFunc("/api/v1/runs/", s.requireAdminAuth(s.handleRunSubroutes))

	// 告警与实时 SSE 事件流
	mux.HandleFunc("/api/v1/alerts/rules", s.requireAdminAuth(s.handleAlertRules))
	mux.HandleFunc("/api/v1/alerts/rules/preview", s.requireAdminAuth(s.handleAlertRulePreview))
	mux.HandleFunc("/api/v1/alerts/rules/", s.requireAdminAuth(s.handleAlertRuleByID))
	mux.HandleFunc("/api/v1/alerts/incidents", s.requireAdminAuth(s.handleAlertIncidents))
	mux.HandleFunc("/api/v1/alerts/incidents/", s.requireAdminAuth(s.handleAlertIncidentSub))
	mux.HandleFunc("/api/v1/alerts/channels", s.requireAdminAuth(s.handleAlertChannels))
	mux.HandleFunc("/api/v1/alerts/channels/", s.requireAdminAuth(s.handleAlertChannelSub))
	mux.HandleFunc("/api/v1/events/stream", s.requireAdminAuth(s.handleEventStream))

	// 访问策略、游客面板自定义、Token、审计与在线一致性备份
	mux.HandleFunc("/api/v1/settings/access", s.requireAdminAuth(s.handleAccessPolicy))
	mux.HandleFunc("/api/v1/settings/public-portal", s.requireAdminAuth(s.handlePublicPortalSetting))
	// hm:if network
	mux.HandleFunc("/api/v1/settings/global-trace", s.requireAdminAuth(s.handleGlobalTraceSettings))
	mux.HandleFunc("/api/v1/settings/net-trace", s.requireAdminAuth(s.handleNetTraceSetting))
	mux.HandleFunc("/api/v1/settings/net-trace/test-v4", s.requireAdminAuth(s.handleNetTraceTestV4))
	mux.HandleFunc("/api/v1/settings/network-probe", s.requireAdminAuth(s.handleNetworkProbeSetting))
	// hm:end
	mux.HandleFunc("/api/v1/settings/direct-ssh", s.requireAdminAuth(s.handleDirectSSHSettings))
	mux.HandleFunc("/api/v1/tokens", s.requireAdminAuth(s.handleTokens))
	mux.HandleFunc("/api/v1/tokens/", s.requireAdminAuth(s.handleTokenByID))
	mux.HandleFunc("/api/v1/audit", s.requireAdminAuth(func(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
			writeResult(w, nil, err)
			return
		}
		list, err := s.svc.Meta.ListAudits(100)
		writeResult(w, list, err)
	}))
	mux.HandleFunc("/api/v1/backup/meta", s.requireAdminAuth(s.handleMetaBackup))

	// 同端口支持预览游客脱敏投影与挂载管理端前端 SPA
	s.registerPublicRoutes(mux)
	mux.Handle("/", s.spaHandler("admin"))

	// 应用管理端三档源 IP 访问控制守卫（策略读取失败或未知模式一律 fail-closed），外层挂载透明 HTTP Gzip 压缩
	return gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" ||
			strings.HasPrefix(r.URL.Path, "/bootstrap/") ||
			strings.HasPrefix(r.URL.Path, "/api/public/") ||
			r.URL.Path == "/api/v1/telegram/callback" {
			mux.ServeHTTP(w, r)
			return
		}
		immPol, err := s.svc.Meta.GetAccessPolicyImmutable()
		if err != nil {
			http.Error(w, "access policy unavailable", http.StatusServiceUnavailable)
			return
		}
		clientIP := resolveClientIPWithPrefixes(r, immPol.TrustedProxyPrefixes)
		if !domain.AdminIPAllowed(clientIP, immPol) {
			http.Error(w, fmt.Sprintf("HostMoon 管理端访问受限 (mode=%s, client_ip=%s)", immPol.Policy.AdminMode, clientIP), http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, withResolvedClientIP(r, clientIP))
	}))
}

// hm:if mcp
// --- 独立公网 MCP 网关 Handler（与管理端策略彻底解耦） ---

func (s *Servers) MCPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"status": "ok", "service": "hostmoon-mcp"})
	})
	mux.HandleFunc("/mcp", s.requireMCPAuth(func(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
		s.mcp.server.ServeHTTPWithCaller(w, r, caller)
	}))
	mux.HandleFunc("/events/stream", s.requireMCPAuth(s.handleEventStream))
	return gzipMiddleware(mux)
}

// hm:end
// --- 独立游客纯只读展示面板 Handler（物理零写路由，仅读脱敏投影与预压缩快照） ---

func (s *Servers) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"status": "ok", "service": "hostmoon-public"})
	})
	s.registerPublicRoutes(mux)
	mux.Handle("/", s.spaHandler("public"))
	return gzipMiddleware(mux)
}

// 管理端预览和独立游客端共享相同的只读投影。
func (s *Servers) registerPublicRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/public/overview", s.handlePublicOverview)
	mux.HandleFunc("/api/public/summary", s.handlePublicSummary)
	// hm:if network
	mux.HandleFunc("/api/public/network", s.handlePublicNetworkView)
	mux.HandleFunc("/api/public/network/traces", s.handlePublicNetworkTraces)
	mux.HandleFunc("/api/public/network/series", s.handlePublicNetworkSeries)
	mux.HandleFunc("/api/public/network/series/batch", s.handlePublicNetworkSeriesBatch)
	// hm:end
}

// negotiateEncoding 严格按 RFC 9110 §5.2 / §12.5.3 合并全部同名 Accept-Encoding 请求头并解析权重，决定 gzip、identity 允许性与 406。
// 当 allowGzip=false（如 HEAD 或 Range 请求）时仅协商 identity；若客户端显式拒绝全部可用表示则返回 notAcceptable=true。
func negotiateEncoding(r *http.Request, allowGzip bool) (useGzip bool, allowIdentity bool, notAcceptable bool) {
	vals := r.Header.Values("Accept-Encoding")
	if len(vals) == 0 {
		return false, true, false
	}
	if len(vals) == 1 {
		switch vals[0] {
		case "":
			return false, true, false
		case "gzip", "gzip, deflate", "gzip, deflate, br", "gzip, deflate, br, zstd", "br, gzip", "zstd, br, gzip":
			return allowGzip, true, false
		case "identity":
			return false, true, false
		}
	}
	hdr := strings.TrimSpace(strings.Join(vals, ","))
	if hdr == "" {
		return false, true, false
	}
	var (
		gzipSet, idSet, starSet bool
		gzipQ, idQ, starQ       float64 = -1, -1, -1
	)
	for _, part := range strings.Split(hdr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segs := strings.Split(part, ";")
		coding := strings.ToLower(strings.TrimSpace(segs[0]))
		if coding != "gzip" && coding != "x-gzip" && coding != "identity" && coding != "*" {
			continue
		}
		q := 1.0
		validQ := true
		for _, param := range segs[1:] {
			param = strings.TrimSpace(param)
			if strings.HasPrefix(strings.ToLower(param), "q=") {
				v, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64)
				if err != nil || v < 0 || v > 1 {
					validQ = false
					break
				}
				q = v
			}
		}
		if !validQ {
			continue
		}
		switch coding {
		case "gzip", "x-gzip":
			gzipSet = true
			if q > gzipQ {
				gzipQ = q
			}
		case "identity":
			idSet = true
			if q > idQ {
				idQ = q
			}
		case "*":
			starSet = true
			if q > starQ {
				starQ = q
			}
		}
	}

	effGzip := 0.0
	if allowGzip {
		if gzipSet {
			effGzip = gzipQ
		} else if starSet {
			effGzip = starQ
		}
	}
	effID := 1.0
	if idSet {
		effID = idQ
	} else if starSet {
		effID = starQ
	}
	allowIdentity = effID > 0
	if effGzip <= 0 && !allowIdentity {
		return false, false, true
	}
	// 当客户端显式声明了更高的 identity 权重（如 identity;q=1, gzip;q=0.5）时尊重其偏好返回 identity；
	// 当未显式声明 identity 且 gzip 合法可接受（如 br, gzip;q=0.8）时，优先返回 gzip 节省传输带宽（RFC 9110 §12.5.3）。
	if effGzip > 0 && (!idSet || effGzip >= effID) {
		return true, allowIdentity, false
	}
	return false, allowIdentity, false
}

// etagMatches 按 RFC 9110 §13.1.2 支持 If-None-Match 逗号分隔列表、通配符 * 与弱比对。
func etagMatches(inmHeader, currentETag string) bool {
	if currentETag == "" {
		return false
	}
	inmHeader = strings.TrimSpace(inmHeader)
	if inmHeader == "" {
		return false
	}
	if inmHeader == "*" {
		return true
	}
	stripWeak := func(tag string) string {
		tag = strings.TrimSpace(tag)
		if strings.HasPrefix(tag, "W/") {
			return strings.TrimSpace(tag[2:])
		}
		return tag
	}
	cur := stripWeak(currentETag)
	for _, part := range strings.Split(inmHeader, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" || (cand != "" && stripWeak(cand) == cur) {
			return true
		}
	}
	return false
}

func appendVaryHeader(h http.Header, token string) {
	for _, existing := range h.Values("Vary") {
		for _, item := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(item), token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}

func writePublicEncodedPayload(w http.ResponseWriter, r *http.Request, p domain.PublicEncodedPayload) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	appendVaryHeader(w.Header(), "Accept-Encoding")

	allowGzip := len(p.Gzip) > 0 && r.Method != http.MethodHead && r.Header.Get("Range") == ""
	useGzip, _, notAcc := negotiateEncoding(r, allowGzip)
	if notAcc {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{"error": "no acceptable content-encoding"})
		return
	}
	etag := p.ETagIdentity
	if etag == "" {
		etag = p.ETag
	}
	if useGzip {
		if p.ETagGzip != "" {
			etag = p.ETagGzip
		} else if strings.HasSuffix(etag, `"`) {
			etag = strings.TrimSuffix(etag, `"`) + `-gz"`
		}
	}
	if etag != "" {
		w.Header().Set("ETag", etag)
		if etagMatches(strings.Join(r.Header.Values("If-None-Match"), ","), etag) {
			if useGzip {
				w.Header().Set("Content-Encoding", "gzip")
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if useGzip {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(p.Gzip)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(p.Gzip)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(p.Raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(p.Raw)
}

func (s *Servers) handlePublicOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	snap, err := s.svc.GetPublicSnapshot()
	if err != nil {
		if errors.Is(err, domain.ErrPublicSnapshotNotReady) {
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "public overview initializing"})
			return
		}
		writeResult(w, nil, err)
		return
	}
	if snap != nil {
		full := false
		// hm:if network
		full = isTruthyQueryParam(r.URL.Query().Get("full"))
		// hm:end
		payload := snap.OverviewPayload(full)
		if len(payload.Raw) > 0 {
			writePublicEncodedPayload(w, r, payload)
			return
		}
	}
	w.Header().Set("Retry-After", "1")
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "public overview initializing"})
}

func (s *Servers) handlePublicSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	snap, err := s.svc.GetPublicSnapshot()
	if err != nil {
		if errors.Is(err, domain.ErrPublicSnapshotNotReady) {
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "public summary initializing"})
			return
		}
		writeResult(w, nil, err)
		return
	}
	if snap != nil && len(snap.SummaryPayload.Raw) > 0 {
		writePublicEncodedPayload(w, r, snap.SummaryPayload)
		return
	}
	w.Header().Set("Retry-After", "1")
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "public summary initializing"})
}

func isTruthyQueryParam(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// --- 认证、O-01 CSRF 守卫与源 IP / 令牌桶限流 ---

func isSafeHTTPMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
		first := strings.TrimSpace(strings.Split(xfp, ",")[0])
		if strings.EqualFold(first, "https") {
			return "https"
		}
		if strings.EqualFold(first, "http") {
			return "http"
		}
	}
	return "http"
}

// verifyAdminCSRF 对携带 Cookie 会话的非安全写请求执行严格同源（含 Scheme+Host）与 JSON Content-Type 校验（O-01 / 紧要 P1）。
func verifyAdminCSRF(r *http.Request) error {
	if isSafeHTTPMethod(r.Method) {
		return nil
	}
	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	reqScheme := requestScheme(r)

	// 1. 校验 Content-Type：若有请求体（含 chunked -1）或声明了 Content-Type，必须精确解析为 application/json
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct != "" || r.ContentLength != 0 {
		mediaType, _, err := mime.ParseMediaType(ct)
		allowed := err == nil && strings.EqualFold(mediaType, "application/json")
		// hm:if webssh
		allowed = allowed || (err == nil && isWebSSHUpload(r, mediaType))
		// hm:end
		if !allowed {
			return fmt.Errorf("csrf blocked: content-type must be application/json (got %q)", ct)
		}
	}

	// 2. 校验 Sec-Fetch-Site（写请求仅接受 same-origin，不再放行 none）
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" {
		return fmt.Errorf("csrf blocked: sec-fetch-site=%q", sfs)
	}

	// 3. 校验 Origin 同源（同时比对 Scheme 与 Host，防止 http->https 跨协议伪造）
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, reqHost) || !strings.EqualFold(u.Scheme, reqScheme) {
			return fmt.Errorf("csrf blocked: cross-origin %q != %s://%s", origin, reqScheme, reqHost)
		}
		return nil
	}

	// 4. 若无 Origin 但有 Referer，核验 Referer 同源（Scheme + Host）
	ref := strings.TrimSpace(r.Header.Get("Referer"))
	if ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, reqHost) || !strings.EqualFold(u.Scheme, reqScheme) {
			return fmt.Errorf("csrf blocked: cross-origin referer")
		}
		return nil
	}

	// 5. 若有 Sec-Fetch-Site: same-origin 则放行（如浏览器无 Origin 的同源 DELETE）
	if sfs == "same-origin" {
		return nil
	}

	// 6. Sec-Fetch-Site / Origin / Referer 三头全缺一律 fail-closed 拒绝
	return errors.New("csrf blocked: missing origin, referer, and sec-fetch-site headers")
}

func (s *Servers) requireAdminAuth(next func(http.ResponseWriter, *http.Request, domain.Caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip, ok := resolvedClientIPFromContext(r.Context())
		if !ok {
			if immPol, err := s.svc.Meta.GetAccessPolicyImmutable(); err == nil {
				ip = resolveClientIPWithPrefixes(r, immPol.TrustedProxyPrefixes)
			} else {
				ip = resolveClientIPWithPrefixes(r, nil)
			}
		}

		if bearer := extractBearer(r); bearer != "" {
			tok, err := s.svc.Meta.AuthenticateAPIToken(bearer)
			if err != nil {
				writeJSON(w, 401, map[string]any{"error": "invalid token"})
				return
			}
			caller := domain.Caller{
				Actor:        "token:" + tok.Name,
				SourceIP:     ip,
				Scope:        tok.Scope,
				TokenID:      tok.ID,
				Via:          "token",
				AllowedTags:  tok.AllowedTags,
				AllowedHosts: tok.AllowedHosts,
			}
			if !caller.CanRead() {
				writeJSON(w, 403, map[string]any{"error": "invalid token scope"})
				return
			}
			next(w, r, caller)
			return
		}
		if c, err := r.Cookie("hm_session"); err == nil && c.Value != "" {
			if sess, ok := s.svc.Meta.ValidateWebSession(c.Value); ok {
				// O-01：Cookie 认证的写请求必须通过同源与 JSON Content-Type CSRF 守卫
				if err := verifyAdminCSRF(r); err != nil {
					writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
					return
				}
				next(w, r, domain.AdminWebSessionCaller(sess.Username, ip, sess.SessionHash, sess.ExpiresAt))
				return
			}
		}
		writeJSON(w, 401, map[string]any{"error": "authentication required"})
	}
}

type resolvedClientIPCtxKey struct{}

func withResolvedClientIP(r *http.Request, ip string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), resolvedClientIPCtxKey{}, ip))
}

func resolvedClientIPFromContext(ctx context.Context) (string, bool) {
	ip, ok := ctx.Value(resolvedClientIPCtxKey{}).(string)
	return ip, ok
}

func resolveClientIPWithPrefixes(r *http.Request, trustedPrefixes []netip.Prefix) string {
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	if !domain.IPInPrefixes(remoteHost, trustedPrefixes) {
		return remoteHost
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			if cand != "" && !domain.IPInPrefixes(cand, trustedPrefixes) {
				return cand
			}
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	return remoteHost
}

func isIPAllowedForAdmin(ipStr string, pol model.AccessPolicy) bool {
	return domain.AdminIPAllowed(ipStr, storage.CompileAccessPolicy(pol))
}

func resolveClientIP(r *http.Request, trustedProxies []string) string {
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	if !ipInAnyCIDR(remoteHost, trustedProxies) {
		return remoteHost
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			if cand != "" && !ipInAnyCIDR(cand, trustedProxies) {
				return cand
			}
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	return remoteHost
}

func ipInAnyCIDR(ipStr string, entries []string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	for _, raw := range entries {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.Contains(raw, "/") {
			if _, cidr, err := net.ParseCIDR(raw); err == nil && cidr.Contains(ip) {
				return true
			}
		} else if eq := net.ParseIP(raw); eq != nil && eq.Equal(ip) {
			return true
		}
	}
	return false
}

// --- 认证、计划批准、迁移与 Telegram 回调路由 ---

func (s *Servers) handleBootstrapBinary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/bootstrap/bin/")
	isSHA := strings.HasSuffix(name, ".sha256")
	baseName := strings.TrimSuffix(name, ".sha256")
	parts := strings.Split(baseName, "-")
	if len(parts) != 4 || parts[0] != "hostmoon" || parts[1] != "agent" {
		http.NotFound(w, r)
		return
	}
	filePath, sum, sig, err := s.svc.ResolveAgentBinary(parts[2], parts[3])
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("X-HostMoon-Release-Sig", sig)
	if isSHA {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintf(w, "%s  %s\n", sum, baseName)
		return
	}
	http.ServeFile(w, r, filePath)
}

func (s *Servers) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 紧要 P1：阻断跨站登录 CSRF/锁死，强制 application/json + 拦截跨站 Sec-Fetch-Site/Origin
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "cross-site login request blocked"})
		return
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) || !strings.EqualFold(u.Scheme, requestScheme(r)) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "cross-origin login request blocked"})
			return
		}
	}
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "content-type must be application/json"})
			return
		}
	}

	var pol model.AccessPolicy
	_ = s.svc.Meta.GetSetting("access_policy", &pol)
	ip := resolveClientIP(r, pol.TrustedProxies)

	// 若管理员已删除密码切换为纯 Passkey 登录，则直接拒绝密码登录接口
	if !s.svc.Meta.IsPasswordEnabled() {
		s.svc.Meta.WriteAudit("anonymous", ip, "auth.login", "admin", "password_login_disabled", "denied")
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "密码登录已关闭，请使用 Passkey 登录"})
		return
	}

	// P0-11：按 IP 5次/分限流
	if !s.loginIPLimit.Allow(ip, 5) {
		s.svc.Meta.WriteAudit("anonymous", ip, "auth.login", "admin", "rate_limited_ip", "denied")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many login attempts, try again later"})
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONWithLimit(w, r, maxLoginBodyBytes, &req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "invalid json"})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" {
		req.Username = "admin"
	}
	if len(req.Username) > 64 || len(req.Password) > 256 {
		writeJSON(w, 400, map[string]any{"error": "credentials exceed maximum length"})
		return
	}
	// P0-11：按账号 10次/分限流
	if !s.loginUserLimit.Allow(req.Username, 10) {
		s.svc.Meta.WriteAudit(req.Username, ip, "auth.login", req.Username, "rate_limited_user", "denied")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many login attempts for account"})
		return
	}

	// P0-11：Argon2 并发信号量容量 2 防 CPU/内存 DoS
	select {
	case s.argonSem <- struct{}{}:
		defer func() { <-s.argonSem }()
	case <-time.After(3 * time.Second):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "authentication service busy"})
		return
	case <-r.Context().Done():
		return
	}

	if !s.svc.Meta.VerifyAdminPassword(req.Username, req.Password) {
		s.svc.Meta.WriteAudit(req.Username, ip, "auth.login", req.Username, "invalid credentials", "denied")
		writeJSON(w, 401, map[string]any{"error": "invalid username or password"})
		return
	}
	sessTok, exp, err := s.svc.Meta.CreateWebSession(req.Username, 24*time.Hour)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: "hm_session", Value: sessTok, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure:  requestScheme(r) == "https",
		Expires: exp,
	})
	s.svc.Meta.WriteAudit("admin:"+req.Username, ip, "auth.login", req.Username, "", "ok")
	writeJSON(w, 200, map[string]any{"ok": true, "username": req.Username, "expires_at": exp})
}

func (s *Servers) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c, err := r.Cookie("hm_session"); err == nil && c.Value != "" {
		if err := verifyAdminCSRF(r); err != nil {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
			return
		}
		if err := s.svc.Meta.DeleteWebSession(c.Value); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "logout failed: " + err.Error()})
			return
		}
		// hm:if webssh
		s.svc.CloseWebSSHSessionsBySessionHash(storage.SHA256Hex(c.Value), "web_session_logout")
		// hm:end
	}
	http.SetCookie(w, &http.Cookie{
		Name: "hm_session", Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: requestScheme(r) == "https",
	})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Servers) handleChangePassword(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	// DELETE /api/v1/auth/password：已绑定至少一个 Passkey 且原子领取近期重新认证证明后，允许删除密码切换纯 Passkey 无密码登录（P1-05 / G8）
	if r.Method == http.MethodDelete {
		if _, ok := s.claimRecentAuth(w, r, "disable_password", true); !ok {
			return
		}
		if err := s.svc.Meta.DisableAdminPassword(s.svc.Cfg.DataDir); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.disable_password", "admin", "switched to passkey-only login", "ok")
		writeJSON(w, 200, map[string]any{"ok": true, "password_enabled": false})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(w, r, &req); err != nil || len(req.NewPassword) < 10 {
		writeJSON(w, 400, map[string]any{"error": "new password must be at least 10 chars"})
		return
	}
	select {
	case s.argonSem <- struct{}{}:
		defer func() { <-s.argonSem }()
	case <-time.After(3 * time.Second):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "authentication service busy"})
		return
	}
	// 当密码当前处于启用状态时必须验证旧密码；若先前已删除密码，重新启用密码登录同样属于高危凭据变更，
	// 必须满足 Passkey 近期重新认证（enable_password，G8），禁止超过 5 分钟的老会话静默新增密码入口！
	if s.svc.Meta.IsPasswordEnabled() {
		if !s.svc.Meta.VerifyAdminPassword("admin", req.CurrentPassword) {
			s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.change_password", "admin", "wrong current password", "denied")
			writeJSON(w, 401, map[string]any{"error": "current password incorrect"})
			return
		}
	} else {
		if _, ok := s.claimRecentAuth(w, r, "enable_password", true); !ok {
			return
		}
	}
	if err := s.svc.Meta.SetAdminPassword("admin", req.NewPassword); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	_ = os.Remove(filepath.Join(s.svc.Cfg.DataDir, "bootstrap-admin.txt"))
	if err := s.svc.Meta.DeleteAllWebSessions(); err != nil {
		writeJSON(w, 500, map[string]any{"error": "revoke web sessions failed: " + err.Error()})
		return
	}
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.change_password", "admin", "all web sessions revoked", "ok")
	writeJSON(w, 200, map[string]any{"ok": true, "password_enabled": true})
}

// handleTelegramCallback 接收 Telegram Webhook Update 或直传 JSON，执行按 IP 限流并严验 secret token、chat_id、admin_user_ids 与绑定 chat_id 的 HMAC 签名（边界 3 / 紧要 P1）。
func (s *Servers) handleTelegramCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var pol model.AccessPolicy
	_ = s.svc.Meta.GetSetting("access_policy", &pol)
	ip := resolveClientIP(r, pol.TrustedProxies)
	if !s.tgCallbackLimit.Allow(ip, 60) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "telegram callback rate limit exceeded"})
		return
	}
	var raw map[string]any
	if err := decodeJSON(w, r, &raw); err != nil {
		writeJSON(w, 400, map[string]any{"error": "invalid json"})
		return
	}
	var chatID, fromUserID, fromUser, cbData string
	// 兼容 Telegram Bot API 原生 Update.callback_query 格式
	if cq, ok := raw["callback_query"].(map[string]any); ok {
		cbData, _ = cq["data"].(string)
		if from, ok := cq["from"].(map[string]any); ok {
			fromUser, _ = from["username"].(string)
			switch v := from["id"].(type) {
			case float64:
				fromUserID = strconv.FormatInt(int64(v), 10)
			case string:
				fromUserID = v
			}
		}
		if msg, ok := cq["message"].(map[string]any); ok {
			if chat, ok := msg["chat"].(map[string]any); ok {
				switch v := chat["id"].(type) {
				case float64:
					chatID = strconv.FormatInt(int64(v), 10)
				case string:
					chatID = v
				}
			}
		}
	} else {
		switch v := raw["chat_id"].(type) {
		case float64:
			chatID = strconv.FormatInt(int64(v), 10)
		case string:
			chatID = v
		}
		switch v := raw["from_user_id"].(type) {
		case float64:
			fromUserID = strconv.FormatInt(int64(v), 10)
		case string:
			fromUserID = v
		}
		cbData, _ = raw["callback_data"].(string)
		fromUser, _ = raw["from_user"].(string)
	}

	secretHeader := strings.TrimSpace(r.Header.Get("X-Telegram-Bot-Api-Secret-Token"))
	res, err := s.svc.HandleTelegramCallback(r.Context(), chatID, fromUserID, fromUser, cbData, secretHeader, ip)
	writeResult(w, res, err)
}

// --- 资产、执行历史与告警路由 ---

func (s *Servers) handleFolders(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		res, err := s.svc.Meta.ListFolders(r.URL.Query().Get("kind"))
		writeResult(w, res, err)
	case http.MethodPost:
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			writeResult(w, nil, err)
			return
		}
		var f model.Folder
		if err := decodeJSON(w, r, &f); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		err := s.svc.Meta.SaveFolder(&f)
		if err == nil {
			s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "folder.save", f.ID, "name="+f.Name, "ok")
		}
		writeResult(w, f, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleFolderByID(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/folders/")
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
		writeResult(w, nil, err)
		return
	}
	err := s.svc.Meta.DeleteFolder(id)
	if err == nil {
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "folder.delete", id, "", "ok")
	}
	writeResult(w, map[string]any{"deleted": true}, err)
}

func (s *Servers) handleStorageUsage(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	refresh := r.URL.Query().Get("refresh")
	usage, err := s.svc.StorageUsageOverview(r.Context(), caller, refresh == "true" || refresh == "1")
	writeResult(w, usage, err)
}

func (s *Servers) handleStorageRetention(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeReadOnly); err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, 200, s.svc.GetStorageRetention())
	case http.MethodPut:
		var req model.StorageRetentionConfig
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		updated, err := s.svc.UpdateStorageRetention(caller, req)
		writeResult(w, updated, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleHostStorageRetention(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	hostID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/storage/retention/hosts/"), "/")
	if !model.ValidID(hostID) {
		writeJSON(w, 400, map[string]string{"error": "invalid host id"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, hostID); err != nil {
			writeResult(w, nil, err)
			return
		}
		cfg := s.svc.GetStorageRetention()
		effM, effN, customM, customN := cfg.EffectiveForHost(hostID)
		ov := cfg.HostOverrides[hostID]
		writeJSON(w, 200, map[string]any{
			"host_id":                   hostID,
			"default_metrics_keep_days": cfg.DefaultMetricsKeepDays,
			"default_network_keep_days": cfg.DefaultNetworkKeepDays,
			"metrics_keep_days":         ov.MetricsKeepDays,
			"network_keep_days":         ov.NetworkKeepDays,
			"effective_metrics_days":    effM,
			"effective_network_days":    effN,
			"custom_metrics":            customM,
			"custom_network":            customN,
		})
	case http.MethodPut:
		var req model.HostRetentionPolicy
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		updated, err := s.svc.UpdateHostStorageRetention(caller, hostID, req)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		// 对受限 Token 只回显当前目标主机的覆写，绝不泄漏其他主机覆写表（P1-10）
		if caller.IsHostScoped() {
			scoped := updated
			scoped.HostOverrides = map[string]model.HostRetentionPolicy{}
			if ov, ok := updated.HostOverrides[hostID]; ok {
				scoped.HostOverrides[hostID] = ov
			}
			writeJSON(w, 200, scoped)
			return
		}
		writeJSON(w, 200, updated)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleEnforceStorageRetention(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	reclaimed, removed, err := s.svc.EnforceStorageRetention(caller)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"reclaimed_bytes": reclaimed,
		"removed_files":   removed,
	})
}

func (s *Servers) handleUpgradeAllAgents(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	if !force && r.Body != nil {
		var body struct {
			Force bool `json:"force"`
		}
		if err := decodeJSONWithLimit(w, r, 4<<10, &body); err == nil && body.Force {
			force = true
		}
	}
	rep, err := s.svc.UpgradeAllOnlineAgents(r.Context(), caller, force)
	writeResult(w, rep, err)
}

func (s *Servers) handleHosts(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		hosts, err := s.svc.Meta.ListHosts()
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		out := make([]model.Host, 0, len(hosts))
		for _, h := range hosts {
			if caller.CanAccessHost(h) {
				h.Modules = h.Modules.ForBuild()
				out = append(out, h)
			}
		}
		writeJSONWithWeakETag(w, r, out)
	case http.MethodPost:
		var req domain.CreateHostRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		h, cmds, err := s.svc.CreateHost(caller, req)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, 201, map[string]any{"host": h, "install": cmds})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleHostSubroutes(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/hosts/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	hostID := parts[0]
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			item, err := s.svc.GetHostDetail(caller, hostID)
			writeResult(w, item, err)
		case http.MethodPut:
			var req struct {
				domain.UpdateHostPatch
				StepUpToken string `json:"stepup_token,omitempty"`
			}
			if err := decodeJSON(w, r, &req); err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
			// P1-1：若将已启用的 SSHRequirePasskey 关闭（true -> false），必须通过真实 Web Session + 独立 Passkey UV Step-Up
			if req.Inbound != nil && !req.Inbound.SSHRequirePasskey {
				if cur, gerr := s.svc.Meta.GetHost(hostID); gerr == nil && cur.Inbound.SSHRequirePasskey {
					if !s.requireDirectSSHWebRequest(w, r, caller) {
						return
					}
					if !s.consumeSSHStepUpToken(caller.SessionHash, "ssh_disable_passkey", hostID, "", req.StepUpToken) {
						writeJSON(w, http.StatusForbidden, map[string]any{
							"error":   "关闭高敏主机的 Passkey 强验证前必须先完成一次 Passkey Step-Up",
							"code":    "ssh_passkey_stepup_required",
							"action":  "ssh_disable_passkey",
							"host_id": hostID,
						})
						return
					}
				}
			}
			h, err := s.svc.UpdateHost(caller, hostID, req.UpdateHostPatch)
			writeResult(w, h, err)
		case http.MethodDelete:
			purge := r.URL.Query().Get("purge_metrics") != "false"
			reclaimed, err := s.svc.DeleteHost(caller, hostID, purge)
			writeResult(w, map[string]any{"deleted": true, "reclaimed_bytes": reclaimed}, err)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	sub := parts[1]
	switch sub {
	case "files":
		s.handleHostFilesSubroute(w, r, caller, hostID, parts[2:])

	case "install":
		// O-01：固定 POST，GET 返回 405
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		cmds, err := s.svc.IssueInstallCommands(caller, hostID)
		writeResult(w, cmds, err)

	case "uninstall":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		res, err := s.svc.SelfUninstallHostReport(r.Context(), caller, hostID, true)
		writeResult(w, res, err)

	case "upgrade":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
		if !force && r.Body != nil {
			var body struct {
				Force bool `json:"force"`
			}
			if err := decodeJSONWithLimit(w, r, 4<<10, &body); err == nil && body.Force {
				force = true
			}
		}
		res, err := s.svc.UpgradeHostAgent(r.Context(), caller, hostID, force)
		writeResult(w, res, err)

	case "ssh":
		if len(parts) < 3 {
			http.NotFound(w, r)
			return
		}
		switch parts[2] {
		case "grant":
			s.handleIssueDirectSSHGrant(w, r, caller, hostID)
		case "migrate-policy":
			s.handleMigrateHostSSHPolicy(w, r, caller, hostID)
		default:
			http.NotFound(w, r)
		}

	case "nics":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		refresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
		nics, primary, err := s.svc.DiscoverHostNICs(r.Context(), caller, hostID, refresh)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":         nics,
			"primary_iface": primary,
		})

	case "metrics":
		switch r.Method {
		case http.MethodDelete:
			if err := model.SafeHostID(hostID); err != nil {
				writeResult(w, nil, err)
				return
			}
			if err := s.svc.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
				writeResult(w, nil, err)
				return
			}
			// G3：拒绝显式空值、非法字符、负数及未显式声明 purge_all=true 的全清请求
			q := r.URL.Query()
			purgeAllStr := strings.ToLower(strings.TrimSpace(q.Get("purge_all")))
			purgeAll := purgeAllStr == "true" || purgeAllStr == "1"
			if purgeAllStr != "" && purgeAllStr != "true" && purgeAllStr != "1" && purgeAllStr != "false" && purgeAllStr != "0" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "purge_all 必须为 true 或 false"})
				return
			}
			days := 0
			if q.Has("older_than_days") {
				rawDays := strings.TrimSpace(q.Get("older_than_days"))
				if rawDays == "" {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": "older_than_days 不能为空，请指定 1 至 3650 的整数或显式传入 purge_all=true"})
					return
				}
				parsed, perr := strconv.Atoi(rawDays)
				if perr != nil || parsed < 0 || parsed > model.MaxRetentionKeepDays {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": "older_than_days 必须为 1 至 3650 的整数，全清请显式传入 purge_all=true"})
					return
				}
				days = parsed
			}
			b, c, err := s.svc.PurgeHostMetrics(caller, hostID, days, purgeAll)
			writeResult(w, map[string]any{"reclaimed_bytes": b, "removed_files": c}, err)
		case http.MethodGet:
			fromMs, toMs, err := parseTimeWindow(r, 6)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			q := r.URL.Query()
			maxPts, _ := strconv.Atoi(q.Get("max_points"))
			opt := domain.HostMetricsOptions{
				IncludeSummary:  isTruthyQueryParam(q.Get("include_summary")),
				IncludeTimeline: isTruthyQueryParam(q.Get("include_timeline")),
				TimelineCursor:  q.Get("timeline_cursor"),
			}
			if q.Has("timeline_limit") {
				limit, err := strconv.Atoi(q.Get("timeline_limit"))
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "timeline_limit 必须为 1 到 200"})
					return
				}
				opt.TimelineLimit = &limit
			}
			res, err := s.svc.HostMetrics(r.Context(), caller, hostID, fromMs, toMs, maxPts, opt)
			writeResult(w, res, err)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}

	case "exec":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Kind       model.StepKind `json:"kind"`
			Script     string         `json:"script"`
			RunAsUser  string         `json:"run_as_user"`
			TimeoutSec int            `json:"timeout_sec"`
		}
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		run, err := s.svc.ExecAdhoc(r.Context(), caller, hostID, req.Kind, req.Script, req.RunAsUser, req.TimeoutSec, r.Header.Get("Idempotency-Key"))
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, 202, run)

	default:
		http.NotFound(w, r)
	}
}

// parseTimeWindow 解析 Grafana 级自定义时间范围（优先 from_ms / to_ms，兼容 hours 相对小时数）。
func parseTimeWindow(r *http.Request, defaultHours float64) (int64, int64, error) {
	q := r.URL.Query()
	nowMs := time.Now().UTC().UnixMilli()
	fromStr := strings.TrimSpace(q.Get("from_ms"))
	toStr := strings.TrimSpace(q.Get("to_ms"))
	if fromStr != "" || toStr != "" {
		var fromMs, toMs int64
		var err error
		if toStr != "" {
			toMs, err = strconv.ParseInt(toStr, 10, 64)
			if err != nil || toMs <= 0 {
				return 0, 0, errors.New("invalid to_ms parameter")
			}
		} else {
			toMs = nowMs
		}
		if fromStr != "" {
			fromMs, err = strconv.ParseInt(fromStr, 10, 64)
			if err != nil || fromMs <= 0 {
				return 0, 0, errors.New("invalid from_ms parameter")
			}
		} else {
			fromMs = toMs - int64(defaultHours*float64(time.Hour/time.Millisecond))
		}
		if fromMs >= toMs {
			return 0, 0, errors.New("from_ms must be less than to_ms")
		}
		const maxSpanMs = int64(366) * 24 * 3600 * 1000
		if toMs-fromMs > maxSpanMs {
			return 0, 0, errors.New("time window exceeds 366 days limit")
		}
		return fromMs, toMs, nil
	}
	hours, _ := strconv.ParseFloat(q.Get("hours"), 64)
	if hours <= 0 {
		hours = defaultHours
	}
	if hours > 366*24 {
		hours = 366 * 24
	}
	fromMs := nowMs - int64(hours*float64(time.Hour/time.Millisecond))
	return fromMs, nowMs, nil
}

func (s *Servers) handleRuns(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	hostID := r.URL.Query().Get("host_id")
	if hostID != "" {
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, hostID); err != nil {
			writeResult(w, nil, err)
			return
		}
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	var taskID string
	runs, err := s.svc.Meta.ListTaskRuns(taskID, hostID, r.URL.Query().Get("status"), limit)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	writeJSONWithWeakETag(w, r, s.svc.FilterTaskRunsForCaller(caller, runs))
}

func (s *Servers) handleRunSubroutes(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/runs/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	if len(parts) == 2 {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch parts[1] {
		case "cancel":
			writeResult(w, map[string]any{"cancel_requested": true}, s.svc.CancelRun(caller, id))
			return
		case "redispatch":
			run, err := s.svc.RedispatchFromRun(r.Context(), caller, id, r.Header.Get("Idempotency-Key"))
			if err != nil {
				writeResult(w, nil, err)
				return
			}
			writeJSON(w, 202, run)
			return
		case "reconcile":
			var req struct {
				Resolution string `json:"resolution"`
			}
			if err := decodeJSON(w, r, &req); err != nil {
				writeResult(w, nil, err)
				return
			}
			run, err := s.svc.ReconcileRun(r.Context(), caller, id, req.Resolution)
			writeResult(w, run, err)
			return
		default:
			http.NotFound(w, r)
			return
		}
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	run, err := s.svc.Meta.GetTaskRun(id)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	if caller.IsHostScoped() && len(s.svc.FilterTaskRunsForCaller(caller, []model.TaskRun{*run})) == 0 {
		writeResult(w, nil, domain.ErrForbidden)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Servers) handleAlertRules(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		res, err := s.svc.ListAlertRulesForCaller(caller)
		writeResultWithWeakETag(w, r, res, err)
	case http.MethodPost:
		var rule model.AlertRule
		if err := decodeJSON(w, r, &rule); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		writeResult(w, rule, s.svc.SaveAlertRule(caller, &rule))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleAlertRulePreview(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var rule model.AlertRule
	if err := decodeJSON(w, r, &rule); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	res, err := s.svc.PreviewAlertRule(r.Context(), caller, rule)
	writeResult(w, res, err)
}

func (s *Servers) handleAlertRuleByID(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/alerts/rules/")
	switch r.Method {
	case http.MethodDelete:
		writeResult(w, map[string]any{"deleted": true}, s.svc.DeleteAlertRule(caller, id))
	case http.MethodPut:
		var rule model.AlertRule
		if err := decodeJSON(w, r, &rule); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		rule.ID = id
		writeResult(w, rule, s.svc.SaveAlertRule(caller, &rule))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleAlertIncidents(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	params := r.URL.Query()
	limit, err := strconv.Atoi(params.Get("limit"))
	if params.Has("limit") && (err != nil || limit < 1 || limit > 200) {
		writeResult(w, nil, errors.New("limit 必须为 1 到 200"))
		return
	}
	q := storage.IncidentQuery{State: params.Get("state"), HostID: params.Get("host_id"), Limit: limit, Cursor: params.Get("cursor"), Paged: params.Get("paged") == "true"}
	res, err := s.svc.ListIncidents(caller, q)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	writeJSONWithWeakETag(w, r, res)
}

func (s *Servers) handleAlertIncidentSub(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/alerts/incidents/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 2 && parts[1] == "ack" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		err := s.svc.AckIncident(caller, parts[0])
		writeResult(w, map[string]any{"acknowledged": true, "id": parts[0]}, err)
		return
	}
	http.NotFound(w, r)
}

func (s *Servers) handleAlertChannels(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	// O-07 / P0-F：告警渠道全部要求未受限 admin_full 权限
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		writeResult(w, nil, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		chs, err := s.svc.Meta.ListChannelStatus()
		if err == nil {
			for i := range chs {
				chs[i] = storage.MaskedAlertChannel(chs[i])
			}
		}
		writeResultWithWeakETag(w, r, chs, err)
	case http.MethodPost:
		var ch model.AlertChannel
		if err := decodeJSON(w, r, &ch); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		err := s.svc.SaveAlertChannel(caller, &ch)
		writeResult(w, ch, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleAlertChannelSub(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		writeResult(w, nil, err)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/alerts/channels/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	if len(parts) == 2 && parts[1] == "test" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeResult(w, map[string]any{"sent": true}, s.svc.TestAlertChannel(caller, id))
		return
	}
	if len(parts) != 1 {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var ch model.AlertChannel
		if err := decodeJSON(w, r, &ch); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		ch.ID = id
		err := s.svc.SaveAlertChannel(caller, &ch)
		writeResult(w, ch, err)
	case http.MethodDelete:
		writeResult(w, map[string]any{"deleted": true}, s.svc.DeleteAlertChannel(caller, id))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleEventStream 按 caller 授权主机范围过滤 SSE 事件，并从 MetaStore 持久化 Outbox 无损回放（P0-1 / P0-9）。
func (s *Servers) handleEventStream(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	afterID := r.Header.Get("Last-Event-ID")
	if afterID == "" {
		afterID = r.URL.Query().Get("after")
	}
	feed, err := s.svc.OpenEventFeed(r.Context(), caller, afterID)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	defer feed.Close()
	flusher.Flush()
	for {
		page, err := feed.Next(r.Context(), 200, 25*time.Second)
		if err != nil {
			return
		}
		if page.Gap {
			if _, err := fmt.Fprint(w, "event: cursor_expired\ndata: {}\n\n"); err != nil {
				return
			}
		}
		if page.Count == 0 {
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
		}
		for _, ev := range page.Events {
			data, err := json.Marshal(ev)
			if err != nil {
				return
			}
			if ev.Transfer == nil {
				if _, err = fmt.Fprintf(w, "id: %s\n", ev.EventID); err != nil {
					return
				}
			}
			if _, err = fmt.Fprintf(w, "event: hostmoon\ndata: %s\n\n", data); err != nil {
				return
			}
		}
		flusher.Flush()
	}
}

func (s *Servers) handleAccessPolicy(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		writeResult(w, nil, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		view, err := s.svc.GetAccessPolicy(caller)
		writeResult(w, view, err)
	case http.MethodPut:
		var patch domain.AccessPolicyPatch
		if err := decodeJSON(w, r, &patch); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		pol, err := s.svc.PatchAccessPolicy(caller, patch, r.URL.Query().Get("force") == "true")
		writeResult(w, pol, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handlePublicPortalSetting(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		writeResult(w, nil, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		pub, err := s.svc.GetPublicPortal(caller)
		writeResult(w, pub, err)
	case http.MethodPut:
		var patch domain.PublicPortalPatch
		if err := decodeJSON(w, r, &patch); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "游客面板配置格式无效"})
			return
		}
		pub, err := s.svc.PatchPublicPortal(caller, patch)
		if errors.Is(err, storage.ErrPublicPortalConflict) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "public_portal_conflict"})
			return
		}
		writeResult(w, pub, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleTokens(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
			writeResult(w, nil, err)
			return
		}
		res, err := s.svc.Meta.ListAPITokens()
		writeResult(w, res, err)
	case http.MethodPost:
		if err := s.svc.Authorize(caller, model.ScopeAdminFull); err != nil {
			writeResult(w, nil, err)
			return
		}
		var req struct {
			Name         string           `json:"name"`
			Scope        model.TokenScope `json:"scope"`
			AllowedTags  []string         `json:"allowed_tags"`
			AllowedHosts []string         `json:"allowed_hosts"`
			Days         int              `json:"days"`
		}
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		// O-02：统一走 domain.Service.CreateAPIToken 严控权限子集与默认 90 天过期
		plain, tok, err := s.svc.CreateAPIToken(caller, req.Name, req.Scope, req.AllowedTags, req.AllowedHosts, req.Days)
		writeResult(w, map[string]any{"token": plain, "record": tok}, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleTokenByID(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/tokens/")
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		writeResult(w, nil, err)
		return
	}
	err := s.svc.Meta.RevokeAPIToken(id)
	if err == nil {
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "token.revoke", id, "", "ok")
	}
	writeResult(w, map[string]any{"revoked": true}, err)
}

func (s *Servers) handleMetaBackup(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// P0-E：全量元数据导出（含告警渠道密钥与全部会话哈希）仅限管理端 Web 会话，严禁 Bearer Token 下载
	if caller.TokenID != "" || s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull) != nil {
		writeResult(w, nil, domain.ErrForbidden)
		return
	}
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("hostmoon-meta-backup-%d.db", time.Now().UnixNano()))
	defer os.Remove(tmp)
	if err := s.svc.Meta.BackupTo(r.Context(), tmp); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "backup.meta", "hostmoon.db", "", "ok")
	w.Header().Set("Content-Disposition", `attachment; filename="hostmoon-meta.db"`)
	http.ServeFile(w, r, tmp)
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

var gzipResponseWriterPool = sync.Pool{
	New: func() any {
		return &gzipResponseWriter{buf: make([]byte, 0, minGzipBytes)}
	},
}

const minGzipBytes = 512

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	forceGzip   bool // 当客户端显式排除 identity（如 gzip, identity;q=0）时，小响应也必须按 gzip 输出（RFC 9110 §12.5.3）
	status      int
	wroteHeader bool
	decided     bool
	bypass      bool
	buf         []byte
}

func (g *gzipResponseWriter) shouldBypass(status int) bool {
	h := g.Header()
	ct := strings.ToLower(h.Get("Content-Type"))
	if status == http.StatusNoContent ||
		status == http.StatusNotModified ||
		(status >= 100 && status < 200) ||
		h.Get("Content-Encoding") != "" ||
		strings.Contains(ct, "text/event-stream") ||
		strings.Contains(ct, "application/octet-stream") {
		return true
	}
	if !g.forceGzip {
		if strings.HasPrefix(ct, "image/png") ||
			strings.HasPrefix(ct, "image/jpeg") ||
			strings.HasPrefix(ct, "image/webp") ||
			strings.HasPrefix(ct, "image/x-icon") ||
			strings.HasPrefix(ct, "font/woff2") ||
			strings.HasPrefix(ct, "application/gzip") {
			return true
		}
	}
	return false
}

func (g *gzipResponseWriter) commitBypass() {
	if g.decided {
		return
	}
	g.decided = true
	g.bypass = true
	if g.status == 0 {
		g.status = http.StatusOK
	}
	g.ResponseWriter.WriteHeader(g.status)
	if len(g.buf) > 0 {
		_, _ = g.ResponseWriter.Write(g.buf)
		g.buf = g.buf[:0]
	}
}

func (g *gzipResponseWriter) commitGzip() {
	if g.decided {
		return
	}
	g.decided = true
	g.bypass = false
	if g.status == 0 {
		g.status = http.StatusOK
	}
	h := g.Header()
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	if !hasVaryAcceptEncoding(h) {
		appendVaryHeader(h, "Accept-Encoding")
	}
	// RFC 9110 §8.8.3.3：gzip 压缩表示必须与 identity 拥有不同的强 ETag
	if et := strings.TrimSpace(h.Get("ETag")); strings.HasPrefix(et, `"`) && strings.HasSuffix(et, `"`) && !strings.HasSuffix(et, `-gz"`) {
		h.Set("ETag", strings.TrimSuffix(et, `"`)+`-gz"`)
	}
	g.ResponseWriter.WriteHeader(g.status)
	gw := gzipWriterPool.Get().(*gzip.Writer)
	gw.Reset(g.ResponseWriter)
	g.gz = gw
	if len(g.buf) > 0 {
		_, _ = g.gz.Write(g.buf)
		g.buf = g.buf[:0]
	}
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.status = status
	if g.shouldBypass(status) {
		g.commitBypass()
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(p))
		}
		g.WriteHeader(http.StatusOK)
	}
	if !g.decided {
		if g.shouldBypass(g.status) {
			g.commitBypass()
			return g.ResponseWriter.Write(p)
		}
		if len(g.buf) == 0 && len(p) >= minGzipBytes {
			g.commitGzip()
			return g.gz.Write(p)
		}
		g.buf = append(g.buf, p...)
		if len(g.buf) >= minGzipBytes {
			g.commitGzip()
		}
		return len(p), nil
	}
	if g.bypass || g.gz == nil {
		return g.ResponseWriter.Write(p)
	}
	return g.gz.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if !g.decided {
		if g.forceGzip && !g.shouldBypass(g.status) {
			g.commitGzip()
		} else {
			g.commitBypass()
		}
	}
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if fl, ok := g.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (g *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := g.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("hijacker not supported")
}

func (g *gzipResponseWriter) Close() {
	if !g.decided && (g.wroteHeader || len(g.buf) > 0) {
		if g.forceGzip && len(g.buf) > 0 && !g.shouldBypass(g.status) {
			g.commitGzip()
		} else {
			g.commitBypass()
		}
	}
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}

func (g *gzipResponseWriter) release() {
	g.Close()
	g.ResponseWriter = nil
	g.forceGzip = false
	g.status = 0
	g.wroteHeader = false
	g.decided = false
	g.bypass = false
	if cap(g.buf) <= 4096 {
		g.buf = g.buf[:0]
	} else {
		g.buf = make([]byte, 0, minGzipBytes)
	}
	gzipResponseWriterPool.Put(g)
}

func hasVaryAcceptEncoding(h http.Header) bool {
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Accept-Encoding") {
				return true
			}
		}
	}
	return false
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/bootstrap/bin/") ||
			r.URL.Path == "/api/v1/events/stream" ||
			// hm:if mcp
			r.URL.Path == "/events/stream" ||
			// hm:end
			r.URL.Path == "/api/v1/backup/meta" ||
			// hm:if webssh
			strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
			(strings.HasPrefix(r.URL.Path, "/api/v1/ssh/web/sessions/") && (strings.HasSuffix(r.URL.Path, "/ws") || strings.HasSuffix(r.URL.Path, "/sftp/download") || strings.HasSuffix(r.URL.Path, "/sftp/upload"))) ||
			// hm:end
			(strings.HasPrefix(r.URL.Path, "/api/v1/hosts/") && strings.HasSuffix(r.URL.Path, "/files/download")) {
			next.ServeHTTP(w, r)
			return
		}
		// RFC 9110 §12.5.3 / §12.5.5：所有可协商响应（包含 HEAD/Range 与 identity 分支）统一设置 Vary: Accept-Encoding，
		// 并严格按共同规则协商 gzip/identity/406
		appendVaryHeader(w.Header(), "Accept-Encoding")
		allowGzip := r.Method != http.MethodHead && r.Header.Get("Range") == ""
		useGzip, allowIdentity, notAcc := negotiateEncoding(r, allowGzip)
		if notAcc {
			writeJSON(w, http.StatusNotAcceptable, map[string]any{"error": "no acceptable content-encoding"})
			return
		}
		if !useGzip {
			next.ServeHTTP(w, r)
			return
		}
		grw := gzipResponseWriterPool.Get().(*gzipResponseWriter)
		grw.ResponseWriter = w
		grw.forceGzip = !allowIdentity
		grw.buf = grw.buf[:0]
		defer grw.release()
		next.ServeHTTP(grw, r)
	})
}

func resolveSafePublicOrigin(r *http.Request) string {
	host := strings.TrimSpace(r.Host)
	if host == "" || len(host) > 253 {
		return ""
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == ':' || c == '[' || c == ']'
		if !ok {
			return ""
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if xfProto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); xfProto == "https" || xfProto == "http" {
		scheme = xfProto
	}
	return scheme + "://" + host
}

type precompressedAsset struct {
	raw          []byte
	gz           []byte
	contentType  string
	etagIdentity string
	etagGzip     string
	immutable    bool
}

type precompressedDistBundle struct {
	distFS    fs.FS
	assets    map[string]*precompressedAsset
	indexHTML string
	err       error
}

var (
	distBundleOnce sync.Once
	distBundleVal  precompressedDistBundle
)

func isCompressibleStaticExt(ext string) bool {
	switch ext {
	case ".js", ".mjs", ".css", ".svg", ".json", ".webmanifest", ".wasm", ".txt", ".xml", ".map":
		return true
	default:
		return false
	}
}

func staticAssetContentType(p string, raw []byte) string {
	ext := strings.ToLower(path.Ext(p))
	switch ext {
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	case ".ico":
		return "image/x-icon"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".html":
		return "text/html; charset=utf-8"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	if len(raw) > 0 {
		return http.DetectContentType(raw)
	}
	return "application/octet-stream"
}

func buildPrecompressedAssets(distFS fs.FS) (map[string]*precompressedAsset, string) {
	assets := make(map[string]*precompressedAsset)
	var indexHTML string
	_ = fs.WalkDir(distFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		clean := strings.TrimPrefix(path.Clean(p), "/")
		raw, rerr := fs.ReadFile(distFS, clean)
		if rerr != nil {
			return nil
		}
		if clean == "index.html" {
			indexHTML = strings.Replace(string(raw), "</head>", `<script src="/__hostmoon/boot.js"></script></head>`, 1)
			return nil
		}
		sum := sha256.Sum256(raw)
		baseHash := hex.EncodeToString(sum[:10])
		entry := &precompressedAsset{
			raw:          raw,
			contentType:  staticAssetContentType(clean, raw),
			etagIdentity: `"` + baseHash + `-id"`,
			etagGzip:     `"` + baseHash + `-gz"`,
			immutable:    strings.HasPrefix(clean, "assets/"),
		}
		ext := strings.ToLower(path.Ext(clean))
		if isCompressibleStaticExt(ext) && len(raw) >= minGzipBytes {
			var gzBuf bytes.Buffer
			if gw, gerr := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression); gerr == nil {
				_, _ = gw.Write(raw)
				if cerr := gw.Close(); cerr == nil && gzBuf.Len() < len(raw) {
					entry.gz = gzBuf.Bytes()
				}
			}
		}
		assets[clean] = entry
		return nil
	})
	return assets, indexHTML
}

func getPrecompressedDistBundle() precompressedDistBundle {
	distBundleOnce.Do(func() {
		distFS, err := webembed.DistFS()
		if err != nil {
			distBundleVal = precompressedDistBundle{err: err}
			return
		}
		assets, indexHTML := buildPrecompressedAssets(distFS)
		distBundleVal = precompressedDistBundle{
			distFS:    distFS,
			assets:    assets,
			indexHTML: indexHTML,
		}
	})
	return distBundleVal
}

func servePrecompressedAsset(w http.ResponseWriter, r *http.Request, a *precompressedAsset, fileSrv http.Handler) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	if a.immutable {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "public, max-age=3600")
	}
	if r.Header.Get("Range") != "" && fileSrv != nil {
		h.Set("ETag", a.etagIdentity)
		fileSrv.ServeHTTP(w, r)
		return
	}
	if !hasVaryAcceptEncoding(h) {
		appendVaryHeader(h, "Accept-Encoding")
	}
	allowGzip := r.Method != http.MethodHead
	useGzip, _, notAcc := negotiateEncoding(r, allowGzip)
	if notAcc {
		http.Error(w, "Not Acceptable", http.StatusNotAcceptable)
		return
	}
	inm := strings.Join(r.Header.Values("If-None-Match"), ",")
	if useGzip && len(a.gz) > 0 {
		h.Set("ETag", a.etagGzip)
		h.Set("Content-Encoding", "gzip")
		if etagMatches(inm, a.etagGzip) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h.Set("Content-Length", strconv.Itoa(len(a.gz)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(a.gz)
		return
	}
	h.Set("ETag", a.etagIdentity)
	if etagMatches(inm, a.etagIdentity) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if _, underGzip := w.(*gzipResponseWriter); !underGzip || r.Method == http.MethodHead {
		h.Set("Content-Length", strconv.Itoa(len(a.raw)))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(a.raw)
	}
}

func (s *Servers) spaHandler(portal string) http.Handler {
	bundle := getPrecompressedDistBundle()
	if bundle.err != nil {
		return http.NotFoundHandler()
	}
	return newSPAHandlerFromAssets(portal, bundle.distFS, bundle.assets, bundle.indexHTML)
}

const spaOGImagePrefix = `property="og:image" content="`
const spaOGImagePath = "/icon-512.png"
const spaOGImageAttr = spaOGImagePrefix + spaOGImagePath

type spaTemplatePart struct {
	text string
	kind uint8 // 0=literal, 1=nonce, 2=origin
}

type compiledSPATemplate struct {
	parts      []spaTemplatePart
	baseLen    int
	nonceCount int
	hasOrigin  bool
}

func compileSPATemplate(html string) compiledSPATemplate {
	if html == "" {
		return compiledSPATemplate{}
	}
	var tpl compiledSPATemplate
	appendWithOrigin := func(seg string) {
		if !tpl.hasOrigin {
			if idx := strings.Index(seg, spaOGImageAttr); idx >= 0 {
				tpl.hasOrigin = true
				before := seg[:idx] + spaOGImagePrefix
				after := spaOGImagePath + seg[idx+len(spaOGImageAttr):]
				if before != "" {
					tpl.parts = append(tpl.parts, spaTemplatePart{text: before})
					tpl.baseLen += len(before)
				}
				tpl.parts = append(tpl.parts, spaTemplatePart{kind: 2})
				if after != "" {
					tpl.parts = append(tpl.parts, spaTemplatePart{text: after})
					tpl.baseLen += len(after)
				}
				return
			}
		}
		if seg != "" {
			tpl.parts = append(tpl.parts, spaTemplatePart{text: seg})
			tpl.baseLen += len(seg)
		}
	}
	matches := scriptTagRe.FindAllStringIndex(html, -1)
	cursor := 0
	for _, m := range matches {
		appendWithOrigin(html[cursor:m[0]])
		openTag := `<script nonce="`
		tpl.parts = append(tpl.parts, spaTemplatePart{text: openTag})
		tpl.baseLen += len(openTag)
		tpl.parts = append(tpl.parts, spaTemplatePart{kind: 1})
		tpl.nonceCount++
		closeTag := `" `
		if html[m[1]-1] == '>' {
			closeTag = `">`
		}
		tpl.parts = append(tpl.parts, spaTemplatePart{text: closeTag})
		tpl.baseLen += len(closeTag)
		cursor = m[1]
	}
	appendWithOrigin(html[cursor:])
	return tpl
}

func (t *compiledSPATemplate) render(nonce, origin string) []byte {
	extra := t.nonceCount * len(nonce)
	if t.hasOrigin {
		extra += len(origin)
	}
	out := make([]byte, 0, t.baseLen+extra)
	for _, p := range t.parts {
		switch p.kind {
		case 0:
			out = append(out, p.text...)
		case 1:
			out = append(out, nonce...)
		case 2:
			if origin != "" {
				out = append(out, origin...)
			}
		}
	}
	return out
}

func buildStrictCSPForRequest(r *http.Request, nonce string) string {
	connectSrc := "'self'"
	// hm:if webssh
	if r != nil {
		host := strings.TrimSpace(r.Host)
		if host != "" && !strings.ContainsAny(host, " \t\r\n;'\"<>") {
			wsScheme := "ws"
			if requestScheme(r) == "https" {
				wsScheme = "wss"
			}
			connectSrc += " " + wsScheme + "://" + host
		}
	}
	// hm:end
	return "default-src 'self'; script-src 'self' 'nonce-" + nonce + "'; worker-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src " + connectSrc + "; font-src 'self' data:; frame-ancestors 'none'; base-uri 'self'; object-src 'none'"
}

func newSPAHandlerFromAssets(portal string, distFS fs.FS, assets map[string]*precompressedAsset, htmlTemplate string) http.Handler {
	var fileSrv http.Handler
	if distFS != nil {
		fileSrv = http.FileServer(http.FS(distFS))
	}
	compiledHTML := compileSPATemplate(htmlTemplate)

	// 同源外部引导脚本（彻底取代原动态内联 <script>，兼容严格无 unsafe-inline CSP）
	bootJS := fmt.Sprintf("window.__HOSTMOON_PORTAL__=%q;\n", portal)
	if portal == "public" {
		bootJS += "try{window.__HOSTMOON_SUMMARY_PROMISE__=fetch('/api/public/summary',{credentials:'same-origin'}).then(function(r){return r.ok?r.json():null;}).catch(function(){return null;});}catch(e){}\n"
	} else if portal == "admin" {
		bootJS += "try{window.__HM_ADMIN_BOOT__={me:fetch('/api/v1/auth/me',{credentials:'include'}).then(function(r){return r.ok?r.json():null;}).catch(function(){return null;}),fleet:fetch('/api/v1/fleet/overview',{credentials:'include'}).then(function(r){return r.ok?r.json():null;}).catch(function(){return null;})};}catch(e){}\n"
	}
	bootJSBytes := []byte(bootJS)
	bootSum := sha256.Sum256(bootJSBytes)
	bootETag := `W/"` + hex.EncodeToString(bootSum[:10]) + `"`

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if strings.HasPrefix(p, "api/") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if p == "__hostmoon/boot.js" {
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("ETag", bootETag)
			if etagMatches(strings.Join(r.Header.Values("If-None-Match"), ","), bootETag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", strconv.Itoa(len(bootJSBytes)))
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(bootJSBytes)
			return
		}
		if strings.HasPrefix(p, "assets/") {
			if a, ok := assets[p]; ok {
				servePrecompressedAsset(w, r, a, fileSrv)
				return
			}
			// 缺失的哈希 chunk 必须返回 404 且禁止负缓存，绝不回落 HTML 触发脚本解析异常
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		if p != "" && p != "index.html" {
			if a, ok := assets[p]; ok {
				servePrecompressedAsset(w, r, a, fileSrv)
				return
			}
		}
		if htmlTemplate == "" {
			http.NotFound(w, r)
			return
		}
		// 严格每请求随机 nonce CSP（彻底移除 script-src 'unsafe-inline'），使用启动期预切片模板零正则拼接
		nonce := generateCSPNonce()
		rendered := compiledHTML.render(nonce, resolveSafePublicOrigin(r))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", buildStrictCSPForRequest(r, nonce))
		// 若外层 gzipMiddleware 已完成 Accept-Encoding 协商并设置 Vary，则避免重复解析
		if !hasVaryAcceptEncoding(w.Header()) {
			appendVaryHeader(w.Header(), "Accept-Encoding")
			allowGzip := r.Method != http.MethodHead && r.Header.Get("Range") == ""
			if _, _, notAcc := negotiateEncoding(r, allowGzip); notAcc {
				http.Error(w, "Not Acceptable", http.StatusNotAcceptable)
				return
			}
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(rendered)))
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(rendered)
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return decodeJSONWithLimit(w, r, maxJSONBodyBytes, dst)
}

func decodeJSONWithLimit(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	limited := http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(limited)
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func extractBearer(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeResult(w http.ResponseWriter, v any, err error) {
	if err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, domain.ErrForbidden):
			code = http.StatusForbidden
		case errors.Is(err, storage.ErrNotFound), errors.Is(err, domain.ErrNotFound):
			code = http.StatusNotFound
		case errors.Is(err, storage.ErrDuplicateRun),
			errors.Is(err, storage.ErrSSHHostKeyChanged), errors.Is(err, domain.ErrConflict):
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, v)
}
