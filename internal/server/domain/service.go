package domain

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/internal/server/agentgw"
	"hostmoon/internal/server/alerting"
	"hostmoon/internal/server/scheduler"
	"hostmoon/internal/server/storage"
	"hostmoon/modules"
	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

// ErrForbidden 表示调用方缺少所需 Scope 或目标主机超出授权范围（P0-1）。
var ErrForbidden = errors.New("forbidden")

// ErrConflict 表示资源占用冲突（例如目标节点正在执行带宽测速）。
var ErrConflict = errors.New("conflict")

// ErrNotFound 表示请求的临时任务或资源不存在。
var ErrNotFound = errors.New("not found")

// ErrBadRequest 表示请求参数非法或前置状态不满足（如目标主机离线）。
var ErrBadRequest = errors.New("bad request")

// Caller 描述 API/Web/MCP/Telegram 调用主体与权限范围。
type Caller struct {
	Actor    string
	SourceIP string
	Scope    model.TokenScope
	TokenID  string // 非空表示 API/MCP Token 调用，空串表示 Web 会话或 Telegram 人工通道
	Via      string // web | token | mcp | telegram
	// hm:if mcp
	MCPAccessAtAuth *storage.ImmutableAccessPolicy `json:"-"` // 仅用于等待中的 MCP 请求复核来源
	// hm:end
	AuthViaWebSession bool // 仅由真实 hm_session Cookie 鉴权注入；严禁 Bearer/MCP/Telegram 置位
	SessionHash       string
	SessionExpiresAt  time.Time
	AllowedTags       []string
	AllowedHosts      []string
}

func AdminCaller(user, ip string) Caller {
	return Caller{Actor: "admin:" + user, SourceIP: ip, Scope: model.ScopeAdminFull, Via: "web"}
}

// AdminWebSessionCaller 构造经真实 hm_session Cookie 认证的管理端会话调用主体。
func AdminWebSessionCaller(user, ip, sessionHash string, expiresAt time.Time) Caller {
	return Caller{
		Actor:             "admin:" + user,
		SourceIP:          ip,
		Scope:             model.ScopeAdminFull,
		Via:               "web",
		AuthViaWebSession: true,
		SessionHash:       sessionHash,
		SessionExpiresAt:  expiresAt,
	}
}

// RequireDirectSSHWebSession 强制校验 HTTP REST 调用方必须来自真实未过期的管理员 hm_session Cookie，
// 拒绝普通 REST Bearer Token、Telegram 及主机受限凭证。
func RequireDirectSSHWebSession(caller Caller) error {
	if !caller.AuthViaWebSession || caller.Via != "web" || caller.TokenID != "" ||
		caller.SessionHash == "" || caller.Scope != model.ScopeAdminFull || caller.IsHostScoped() {
		return fmt.Errorf("%w: direct ssh requires authenticated admin web cookie session", ErrForbidden)
	}
	if !caller.SessionExpiresAt.IsZero() && !time.Now().UTC().Before(caller.SessionExpiresAt) {
		return fmt.Errorf("%w: web session expired", ErrForbidden)
	}
	return nil
}

// RequireDirectSSHAuthorized 保证只有未受限的管理员可以签发或管理直连凭证。
func RequireDirectSSHAuthorized(caller Caller) error {
	// hm:if mcp
	if caller.Via == "mcp" && caller.Scope == model.ScopeAdminFull && !caller.IsHostScoped() {
		return nil
	}
	// hm:end
	return RequireDirectSSHWebSession(caller)
}

// ScopeRank 返回权限档位顺序值：read_only(1) < ops_standard(2) < admin_full(3)。
func ScopeRank(sc model.TokenScope) int {
	switch sc {
	case model.ScopeAdminFull:
		return 3
	case model.ScopeOpsStandard:
		return 2
	case model.ScopeReadOnly:
		return 1
	default:
		return 0
	}
}

func (c Caller) CanRead() bool { return ScopeRank(c.Scope) >= 1 }
func (c Caller) CanOps() bool  { return ScopeRank(c.Scope) >= 2 }
func (c Caller) CanAdmin() bool {
	return ScopeRank(c.Scope) >= 3
}

// CanAccessHost 严格仅按不可变 host.ID 匹配 AllowedHosts（绝不按 Name 匹配，防止改名越权，O-09）。
func (c Caller) CanAccessHost(h model.Host) bool {
	if len(c.AllowedHosts) > 0 && !slices.Contains(c.AllowedHosts, h.ID) {
		return false
	}
	if len(c.AllowedTags) > 0 {
		ok := false
		for _, t := range h.Tags {
			if slices.Contains(c.AllowedTags, t) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func (c Caller) IsHostScoped() bool {
	return len(c.AllowedHosts) > 0 || len(c.AllowedTags) > 0
}

// Config 保存控制面公开地址、版本与发布产物目录。
type Config struct {
	DataDir          string
	BinDistDir       string // 存放交叉编译好的 hostmoon-agent-{linux,darwin}-{amd64,arm64}
	ControlPublicURL string // 如 https://ops.example.com
	// hm:if mcp
	MCPPublicURL string // 如 https://ops.example.com/mcp（为空时自动由 ControlPublicURL 推导）
	// hm:end
	AgentPublicAddr string   // 如 agent.example.com:18444
	Version         string   // 编译注入版本号
	GeoIPProviders  []string // 新节点自动定位的服务商，空列表禁用外部查询
}

// SystemInfo 描述当前构建提供的服务及离线 Root CA 状态。
type SystemInfo struct {
	// hm:if mcp
	MCPPublicURL string `json:"mcp_public_url"`
	// hm:end
	RootKeyOnline bool     `json:"root_key_online"`
	Version       string   `json:"version"`
	Modules       []string `json:"modules"`
	AgentModules  []string `json:"agent_modules"`
}

// Service 是 HostMoon 的核心领域服务层（REST API 与 MCP Server 的唯一事实源）。
type Service struct {
	Cfg     Config
	Meta    *storage.MetaStore
	Metrics *storage.MetricsStore
	Auth    *pki.Authority
	GW      *agentgw.Gateway
	Sched   *scheduler.Scheduler
	Alerts  *alerting.Engine

	projMu               sync.RWMutex
	projSnap             *PublicSnapshot
	projGen              atomic.Uint64
	projRefreshRunning   atomic.Bool
	lastPublicAccessUnix atomic.Int64
	publicIPOnce         sync.Once
	publicIPRes          *hostPublicIPResolver
	projFlight           typedSingleflight[*PublicSnapshot]

	retentionMu  sync.Mutex
	relayMu      sync.Mutex
	configSyncWg sync.WaitGroup

	// hm:if network
	networkService
	// hm:end
	// hm:if webssh
	webSSHOnce sync.Once
	webSSHMgr  *WebSSHManager
	// hm:end

	fleetOvMu     sync.RWMutex
	fleetOvCache  *cachedFleetOverview
	fleetOvGen    atomic.Uint64
	fleetOvFlight typedSingleflight[*FleetOverview]
	billingFlight keyedSingleflight[model.BillingSummary]

	agentBinMu     sync.RWMutex
	agentBinCache  map[agentBinCacheKey]agentBinCacheEntry
	agentBinFlight keyedSingleflight[agentBinCacheEntry]

	geoEnrichMu       sync.Mutex
	geoEnrichInFlight map[string]struct{}
	geoEnrichLastFail map[string]time.Time
	geoIPLookupFn     func(ctx context.Context, ip string) (*GeoIPInfo, error)
}

// keyedSingleflight 为零外部依赖的按 key 合并并发计算器，防止网络总览等热路径缓存击穿。
type keyedSingleflight[T any] struct {
	mu    sync.Mutex
	calls map[string]*sfCall[T]
}

func (g *keyedSingleflight[T]) Do(key string, fn func() (T, error)) (T, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*sfCall[T])
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &sfCall[T]{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		if g.calls[key] == c {
			delete(g.calls, key)
		}
		g.mu.Unlock()
		c.wg.Done()
	}()

	c.val, c.err = fn()
	return c.val, c.err
}

func (s *Service) invalidateFleetOverviewCache() {
	if s == nil {
		return
	}
	s.fleetOvGen.Add(1)
	s.fleetOvMu.Lock()
	s.fleetOvCache = nil
	s.fleetOvMu.Unlock()
}

func NewService(cfg Config, meta *storage.MetaStore, metrics *storage.MetricsStore, auth *pki.Authority, gw *agentgw.Gateway, sched *scheduler.Scheduler, alerts *alerting.Engine) *Service {
	if strings.TrimSpace(cfg.Version) == "" {
		cfg.Version = "1.0.0"
	}
	if gw != nil && meta != nil {
		meta.SetOnSSHRevokeQueued(gw.DispatchSSHRevokes)
	}
	svc := &Service{
		Cfg:         cfg,
		Meta:        meta,
		Metrics:     metrics,
		Auth:        auth,
		GW:          gw,
		Sched:       sched,
		Alerts:      alerts,
		publicIPRes: newHostPublicIPResolver(),
	}
	// hm:if network
	svc.initNetwork()
	// hm:end
	return svc
}

// SystemInfo 返回服务端运行期元数据。
func (s *Service) SystemInfo() SystemInfo {
	rootOnline := false
	if s.Auth != nil {
		rootOnline = s.Auth.RootKeyOnline()
	}
	return SystemInfo{
		// hm:if mcp
		MCPPublicURL: s.publicMCPURL(),
		// hm:end
		RootKeyOnline: rootOnline,
		Version:       s.Cfg.Version,
		Modules:       strings.Split(modules.Server(), ","),
		AgentModules:  strings.Split(modules.Agent(), ","),
	}
}

// GetGeoCatalog 只向全局管理员提供四网模板地址。
func (s *Service) GetGeoCatalog(caller Caller) (map[string]any, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	catalog := map[string]any{"locations": geo.Catalog}
	// hm:if network
	catalog["china_probe_cities"] = geo.ChinaProbeCities
	if s.AuthorizeGlobal(caller, model.ScopeAdminFull) == nil {
		targets, err := s.Meta.ChinaISPTargets()
		if err != nil {
			return nil, err
		}
		catalog["china_isp"] = targets
	}
	// hm:end
	return catalog, nil
}

// Authorize 是 REST、MCP 与 SSE 统一收口的领域鉴权函数（P0-1 / O-09 / P0-F）。
func (s *Service) Authorize(caller Caller, minScope model.TokenScope, hostIDs ...string) error {
	if ScopeRank(minScope) == 0 || ScopeRank(caller.Scope) < ScopeRank(minScope) {
		return fmt.Errorf("%w: need scope %s, got %s", ErrForbidden, minScope, caller.Scope)
	}
	if !caller.IsHostScoped() {
		return nil
	}
	for _, hid := range hostIDs {
		hid = strings.TrimSpace(hid)
		if hid == "" {
			continue
		}
		// 快速路径：若仅按 AllowedHosts 限制，先检查 ID 是否在白名单
		if len(caller.AllowedHosts) > 0 && !slices.Contains(caller.AllowedHosts, hid) {
			return fmt.Errorf("%w: host %s out of caller scope", ErrForbidden, hid)
		}
		h, err := s.Meta.GetHost(hid)
		if err != nil {
			return fmt.Errorf("%w: host %s not accessible", ErrForbidden, hid)
		}
		if !caller.CanAccessHost(*h) {
			return fmt.Errorf("%w: host %s out of caller scope", ErrForbidden, hid)
		}
	}
	return nil
}

// AuthorizeGlobal 强制校验全舰队/全局管理权限：要求 Scope >= minScope 且调用方不受主机/标签边界限制（P0-F）。
func (s *Service) AuthorizeGlobal(caller Caller, minScope model.TokenScope) error {
	if ScopeRank(minScope) == 0 || ScopeRank(caller.Scope) < ScopeRank(minScope) {
		return fmt.Errorf("%w: need global scope %s, got %s", ErrForbidden, minScope, caller.Scope)
	}
	if caller.IsHostScoped() {
		return fmt.Errorf("%w: host-scoped token cannot perform fleet-wide operation", ErrForbidden)
	}
	return nil
}

// authorizeTargetHosts 校验任务/运行等绑定到主机集合的操作；若调用方受主机边界限制，目标主机列表绝不可为空（P0-F）。
func (s *Service) authorizeTargetHosts(caller Caller, minScope model.TokenScope, hostIDs []string) error {
	if err := s.Authorize(caller, minScope, hostIDs...); err != nil {
		return err
	}
	if caller.IsHostScoped() {
		nonEmpty := false
		for _, id := range hostIDs {
			if strings.TrimSpace(id) != "" {
				nonEmpty = true
				break
			}
		}
		if !nonEmpty {
			return fmt.Errorf("%w: host-scoped token cannot access unscoped resource", ErrForbidden)
		}
	}
	return nil
}

// CanCallerSeeEvent 校验 SSE 事件对当前 caller 是否可见（P0-1 / P0-E）。
// 无主机归属的全局事件仅允许未受限的 admin_full 查看。
func (s *Service) CanCallerSeeEvent(caller Caller, ev alerting.EventEnvelope) bool {
	if !caller.CanRead() {
		return false
	}
	hid := strings.TrimSpace(ev.HostID)
	if hid == "" && ev.Incident != nil {
		hid = strings.TrimSpace(ev.Incident.HostID)
	}
	if hid == "" {
		// 非主机级全局事件仅允许未受限管理员查看
		return caller.CanAdmin() && !caller.IsHostScoped()
	}
	if !caller.IsHostScoped() {
		return true
	}
	return s.Authorize(caller, model.ScopeReadOnly, hid) == nil
}

// ValidateTokenMint 校验新签发 API Token 的权限上限、范围子集与强制过期策略（O-02 / O-09）。
func (s *Service) ValidateTokenMint(caller Caller, scope model.TokenScope, allowedTags, allowedHosts []string, ttlDays int) (resolvedHosts []string, resolvedDays int, err error) {
	if err := s.Authorize(caller, model.ScopeAdminFull); err != nil {
		return nil, 0, err
	}
	if scope == "" {
		scope = model.ScopeReadOnly
	}
	if ScopeRank(scope) == 0 {
		return nil, 0, fmt.Errorf("invalid token scope: %s", scope)
	}
	if ScopeRank(scope) > ScopeRank(caller.Scope) {
		return nil, 0, fmt.Errorf("%w: cannot mint token with scope %s exceeding caller scope %s", ErrForbidden, scope, caller.Scope)
	}

	// 将 AllowedHosts 全部规范化为不可变 host.ID（若传入主机名则解析为 ID，O-09）
	if len(allowedHosts) > 0 {
		hosts, _ := s.Meta.ListHosts()
		byID := make(map[string]string, len(hosts))
		byName := make(map[string]string, len(hosts))
		for _, h := range hosts {
			if caller.IsHostScoped() && !caller.CanAccessHost(h) {
				continue
			}
			byID[h.ID] = h.ID
			byName[h.Name] = h.ID
		}
		seen := make(map[string]struct{}, len(allowedHosts))
		for _, raw := range allowedHosts {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			id := raw
			if mapped, ok := byID[raw]; ok {
				id = mapped
			} else if mapped, ok := byName[raw]; ok {
				id = mapped
			} else if !model.ValidID(raw) {
				return nil, 0, fmt.Errorf("unknown or invalid host in allowed_hosts: %q", raw)
			}
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				resolvedHosts = append(resolvedHosts, id)
			}
		}
	}

	// O-02：若调用方自身受 AllowedHosts 限制，新 Token 必须是其非空严格子集
	if len(caller.AllowedHosts) > 0 {
		if len(resolvedHosts) == 0 {
			return nil, 0, fmt.Errorf("%w: host-scoped caller must specify allowed_hosts subset", ErrForbidden)
		}
		for _, hid := range resolvedHosts {
			if !slices.Contains(caller.AllowedHosts, hid) {
				return nil, 0, fmt.Errorf("%w: allowed_hosts entry %s exceeds caller scope", ErrForbidden, hid)
			}
		}
	}
	// O-02：若调用方自身受 AllowedTags 限制，新 Token 必须是其非空严格子集
	if len(caller.AllowedTags) > 0 {
		if len(allowedTags) == 0 {
			return nil, 0, fmt.Errorf("%w: tag-scoped caller must specify allowed_tags subset", ErrForbidden)
		}
		for _, tg := range allowedTags {
			if !slices.Contains(caller.AllowedTags, tg) {
				return nil, 0, fmt.Errorf("%w: allowed_tags entry %s exceeds caller scope", ErrForbidden, tg)
			}
		}
	}

	// O-02：不允许签发永不过期的 Token，默认 90 天，上限 365 天
	resolvedDays = ttlDays
	if resolvedDays <= 0 {
		resolvedDays = 90
	}
	if resolvedDays > 365 {
		resolvedDays = 365
	}
	return resolvedHosts, resolvedDays, nil
}

// CreateAPIToken 执行权限上限/子集校验后签发 API/MCP Token 并记录审计（O-02）。
func (s *Service) CreateAPIToken(caller Caller, name string, scope model.TokenScope, allowedTags, allowedHosts []string, ttlDays int) (string, *model.APIToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, errors.New("token name is required")
	}
	if scope == "" {
		scope = model.ScopeReadOnly
	}
	resolvedHosts, resolvedDays, err := s.ValidateTokenMint(caller, scope, allowedTags, allowedHosts, ttlDays)
	if err != nil {
		return "", nil, err
	}
	plain, tok, err := s.Meta.CreateAPIToken(name, scope, allowedTags, resolvedHosts, resolvedDays)
	if err != nil {
		return "", nil, err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "token.create", tok.ID,
		fmt.Sprintf("name=%s scope=%s days=%d hosts=%d tags=%d", tok.Name, tok.Scope, resolvedDays, len(resolvedHosts), len(allowedTags)), "ok")
	return plain, tok, nil
}

// --- 主机全景与生命周期 ---

type HostOverviewItem struct {
	Host       model.Host              `json:"host"`
	Online     bool                    `json:"online"`
	PublicIPv4 string                  `json:"public_ipv4,omitempty"`
	PublicIPv6 string                  `json:"public_ipv6,omitempty"`
	Latest     *model.HostMetricSample `json:"latest,omitempty"`
	Billing    *model.BillingSummary   `json:"billing,omitempty"`
}

type FleetOverview struct {
	TotalHosts         int                `json:"total_hosts"`
	OnlineHosts        int                `json:"online_hosts"`
	MonitoredHosts     int                `json:"monitored_hosts"`
	OpsLiteHosts       int                `json:"ops_lite_hosts"`
	TotalConnections   int64              `json:"total_connections"`
	TotalThroughputBps float64            `json:"total_throughput_bps"`
	Total30dRxBytes    uint64             `json:"total_30d_rx_bytes"`
	Total30dTxBytes    uint64             `json:"total_30d_tx_bytes"`
	FiringAlerts       int                `json:"firing_alerts"`
	Hosts              []HostOverviewItem `json:"hosts"`
}

func (s *Service) GetFleetOverview(caller Caller) (*FleetOverview, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	if !caller.IsHostScoped() {
		curGen := s.fleetOvGen.Load()
		s.fleetOvMu.RLock()
		if ent := s.fleetOvCache; ent != nil && ent.gen == curGen && time.Since(ent.builtAt) < fleetOverviewCacheTTL {
			cp := cloneFleetOverview(ent.data)
			s.fleetOvMu.RUnlock()
			return cp, nil
		}
		s.fleetOvMu.RUnlock()

		res, err := s.fleetOvFlight.Do(func() (*FleetOverview, error) {
			computeGen := s.fleetOvGen.Load()
			s.fleetOvMu.RLock()
			if ent := s.fleetOvCache; ent != nil && ent.gen == computeGen && time.Since(ent.builtAt) < fleetOverviewCacheTTL {
				data := ent.data
				s.fleetOvMu.RUnlock()
				return data, nil
			}
			s.fleetOvMu.RUnlock()

			built, berr := s.buildFleetOverview(caller)
			if berr != nil {
				return nil, berr
			}
			if s.fleetOvGen.Load() == computeGen {
				s.fleetOvMu.Lock()
				if s.fleetOvGen.Load() == computeGen {
					s.fleetOvCache = &cachedFleetOverview{
						data:    built,
						builtAt: time.Now(),
						gen:     computeGen,
					}
				}
				s.fleetOvMu.Unlock()
			}
			return built, nil
		})
		if err != nil {
			return nil, err
		}
		return cloneFleetOverview(res), nil
	}
	return s.buildFleetOverview(caller)
}

func (s *Service) buildFleetOverview(caller Caller) (*FleetOverview, error) {
	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	allowedHosts := make([]model.Host, 0, len(hosts))
	for _, h := range hosts {
		if caller.CanAccessHost(h) {
			h.Modules = h.Modules.ForBuild()
			allowedHosts = append(allowedHosts, h)
		}
	}
	pubIPMap := s.resolveFleetPublicIPs(allowedHosts)

	allowedIDs := make(map[string]struct{}, len(allowedHosts))
	items := make([]HostOverviewItem, len(allowedHosts))
	for i, h := range allowedHosts {
		allowedIDs[h.ID] = struct{}{}
		online := s.GW != nil && s.GW.IsOnline(h.ID)
		ips := pubIPMap[h.ID]
		items[i] = HostOverviewItem{
			Host:       h,
			Online:     online,
			PublicIPv4: ips[0],
			PublicIPv6: ips[1],
		}
	}
	if s.Metrics != nil && len(allowedHosts) > 0 {
		runBounded(len(allowedHosts), 8, func(i int) {
			h := allowedHosts[i]
			if !h.Modules.Metrics {
				return
			}
			if latest, ok := s.Metrics.GetLatestHostMetric(h.ID); ok {
				cp := latest
				items[i].Latest = &cp
			}
			bill := s.computeBillingSummarySingleflight(h, now)
			items[i].Billing = &bill
		})
	}

	out := &FleetOverview{Hosts: items}
	for i := range items {
		it := &items[i]
		out.TotalHosts++
		if it.Online {
			out.OnlineHosts++
		}
		if it.Host.Profile == model.ProfileOpsLite || !it.Host.Modules.Metrics {
			out.OpsLiteHosts++
		} else {
			out.MonitoredHosts++
		}
		if it.Online && it.Latest != nil {
			if it.Latest.TCPEstab > 0 {
				out.TotalConnections += it.Latest.TCPEstab
			}
			out.TotalThroughputBps += it.Latest.NetRxBps + it.Latest.NetTxBps
		}
		if it.Billing != nil {
			out.Total30dRxBytes += it.Billing.RxBytes
			out.Total30dTxBytes += it.Billing.TxBytes
		}
	}
	var scope []string
	if caller.IsHostScoped() {
		scope = make([]string, 0, len(allowedIDs))
		for id := range allowedIDs {
			scope = append(scope, id)
		}
	}
	out.FiringAlerts, err = s.Meta.CountFiringIncidents(scope)
	if err != nil {
		return nil, err
	}
	return out, nil
}

type CreateHostRequest struct {
	Name        string                    `json:"name"`
	Kind        model.HostKind            `json:"kind"`
	Profile     model.AgentProfile        `json:"profile"`
	Modules     *model.ModulesConfig      `json:"modules,omitempty"`
	FolderID    string                    `json:"folder_id,omitempty"`
	Tags        []string                  `json:"tags,omitempty"`
	GroupLabel  string                    `json:"group_label,omitempty"`
	Region      string                    `json:"region,omitempty"`
	CountryCode string                    `json:"country_code,omitempty"`
	IATA        string                    `json:"iata,omitempty"`
	Lat         *float64                  `json:"lat,omitempty"`
	Lon         *float64                  `json:"lon,omitempty"`
	Address     string                    `json:"address,omitempty"`
	Notes       string                    `json:"notes,omitempty"`
	Billing     *model.BillingConfig      `json:"billing,omitempty"`
	Inbound     *model.InboundConfig      `json:"inbound,omitempty"`
	Public      *model.PublicHostSettings `json:"public,omitempty"`
}

// UpdateHostPatch 使用指针补丁语义：仅非 nil 字段覆盖更新，绝不误抹未传入的 FolderID / Notes / Tags（P0-12）。
type UpdateHostPatch struct {
	Name        *string                   `json:"name,omitempty"`
	Profile     *model.AgentProfile       `json:"profile,omitempty"`
	Modules     *model.ModulesConfig      `json:"modules,omitempty"`
	FolderID    *string                   `json:"folder_id,omitempty"`
	Tags        *[]string                 `json:"tags,omitempty"`
	GroupLabel  *string                   `json:"group_label,omitempty"`
	Region      *string                   `json:"region,omitempty"`
	CountryCode *string                   `json:"country_code,omitempty"`
	IATA        *string                   `json:"iata,omitempty"`
	Lat         *float64                  `json:"lat,omitempty"`
	Lon         *float64                  `json:"lon,omitempty"`
	Address     *string                   `json:"address,omitempty"`
	Notes       *string                   `json:"notes,omitempty"`
	Billing     *model.BillingConfig      `json:"billing,omitempty"`
	Inbound     *model.InboundConfig      `json:"inbound,omitempty"`
	Public      *model.PublicHostSettings `json:"public,omitempty"`
}

type InstallCommands struct {
	HostID         string    `json:"host_id"`
	BootstrapToken string    `json:"bootstrap_token"`
	ExpiresAt      time.Time `json:"expires_at"`
	CAPinSHA256    string    `json:"ca_pin_sha256"`
	LinuxCommand   string    `json:"linux_command"`
	MacOSCommand   string    `json:"macos_command"`
	UninstallCmd   string    `json:"uninstall_command"`
}

func (s *Service) CreateHost(caller Caller, req CreateHostRequest) (*model.Host, *InstallCommands, error) {
	if err := s.Authorize(caller, model.ScopeAdminFull); err != nil {
		return nil, nil, err
	}
	if caller.IsHostScoped() {
		return nil, nil, fmt.Errorf("%w: host-scoped token cannot create new hosts", ErrForbidden)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, nil, errors.New("host name is required")
	}
	kind := req.Kind
	if kind == "" {
		kind = model.HostKindAgent
	}
	profile := req.Profile
	if profile == "" {
		if strings.HasPrefix(strings.ToLower(name), "[home]") {
			profile = model.ProfileOpsLite
		} else {
			profile = model.ProfileFull
		}
	}
	mods := model.DefaultModulesForProfile(profile)
	if req.Modules != nil {
		mods = req.Modules.ForBuild()
	}

	h := &model.Host{
		Name:        name,
		Kind:        kind,
		Profile:     profile,
		Modules:     mods,
		FolderID:    req.FolderID,
		Tags:        req.Tags,
		GroupLabel:  req.GroupLabel,
		Region:      req.Region,
		CountryCode: req.CountryCode,
		IATA:        strings.ToUpper(strings.TrimSpace(req.IATA)),
		Address:     strings.TrimSpace(req.Address),
		Notes:       req.Notes,
		Status:      model.HostStatusPending,
		Billing: model.BillingConfig{
			Cycle:       "monthly",
			BillingMode: "total",
			P95Mode:     "max_of_both",
		},
		Inbound: model.InboundConfig{
			Enabled:    false, // 默认零入站端口（NAT/家宽友好）
			ListenPort: 0,
		},
		Public: model.PublicHostSettings{
			Visible:       false, // 游客面板默认白名单关闭
			ShowSystem:    true,
			ShowBandwidth: true,
		},
	}

	if loc, ok := geo.Lookup(h.IATA); ok {
		h.IATA = loc.IATA
		if h.Region == "" {
			h.Region = string(loc.Region)
		}
		if h.CountryCode == "" {
			h.CountryCode = loc.CountryCode
		}
		if h.GroupLabel == "" {
			h.GroupLabel = loc.Flag + " " + loc.CountryCode
		}
		h.Lat, h.Lon = loc.Lat, loc.Lon
	} else if h.IATA == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Name)), "[home]") {
		// 家庭内网节点保留 HOME 归属；公网节点留空 IATA 由 GeoIP 自动检测补全
		if loc, ok := geo.InferFromName(h.Name); ok {
			h.IATA = loc.IATA
			if h.Region == "" {
				h.Region = string(loc.Region)
			}
			if h.CountryCode == "" {
				h.CountryCode = loc.CountryCode
			}
			if h.GroupLabel == "" {
				h.GroupLabel = loc.Flag + " " + loc.CountryCode
			}
			h.Lat, h.Lon = loc.Lat, loc.Lon
		}
	}
	if req.Lat != nil {
		h.Lat = *req.Lat
	}
	if req.Lon != nil {
		h.Lon = *req.Lon
	}
	if req.Billing != nil {
		h.Billing = normalizeBillingConfig(*req.Billing)
	}
	if req.Inbound != nil {
		if hasNonDefaultSSHConfig(*req.Inbound) {
			if err := RequireDirectSSHAuthorized(caller); err != nil {
				return nil, nil, err
			}
		}
		norm, err := normalizeAndValidateInbound(h.Kind, h.Profile, h.Modules, *req.Inbound)
		if err != nil {
			return nil, nil, err
		}
		h.Inbound = norm
	}
	if req.Public != nil {
		h.Public = *req.Public
	}
	if h.Kind == model.HostKindPassive {
		h.Status = model.HostStatusOnline
		h.Modules = model.ModulesConfig{}
	}

	if err := s.Meta.SaveHost(h); err != nil {
		return nil, nil, err
	}
	s.InvalidatePublicCache()
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host.create", h.ID, "name="+h.Name+" profile="+string(h.Profile), "ok")
	if h.Inbound.Enabled && s.GW != nil {
		s.configSyncWg.Go(s.GW.BroadcastConfigRefresh)
	}
	if strings.TrimSpace(h.IATA) == "" && strings.TrimSpace(h.Address) != "" {
		s.TriggerAutoEnrichHostGeoVendor(h.ID, "")
	}

	var cmds *InstallCommands
	if h.Kind == model.HostKindAgent {
		var cmdErr error
		cmds, cmdErr = s.IssueInstallCommands(caller, h.ID)
		if cmdErr != nil {
			return h, nil, cmdErr
		}
	}
	return h, cmds, nil
}

// UpdateHost 按指针补丁更新主机配置，绝不抹除未传入字段，并在入站/中继能力变化时全网广播刷新（P0-12 / O-14）。
func (s *Service) UpdateHost(caller Caller, hostID string, patch UpdateHostPatch) (*model.Host, error) {
	if err := s.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
		return nil, err
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	oldInbound := h.Inbound
	oldAddr := h.Address
	oldModules := h.Modules

	if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
		h.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.Profile != nil && *patch.Profile != "" {
		h.Profile = *patch.Profile
		if patch.Modules == nil {
			h.Modules = model.DefaultModulesForProfile(*patch.Profile)
		}
	}
	if patch.Modules != nil {
		h.Modules = *patch.Modules
	}
	// 关闭观测模块的版本可以修改其他配置，保留原有探测开关供后续恢复。
	keepProbes := patch.Profile == nil || *patch.Profile != model.ProfileOpsLite
	if !model.NetworkEnabled() {
		h.Modules.NetProbe = oldModules.NetProbe && keepProbes
	}
	if !model.ServiceProbeEnabled() {
		h.Modules.SvcProbe = oldModules.SvcProbe && keepProbes
	}
	if patch.FolderID != nil {
		h.FolderID = *patch.FolderID
	}
	if patch.Tags != nil {
		h.Tags = *patch.Tags
	}
	if patch.GroupLabel != nil {
		h.GroupLabel = *patch.GroupLabel
	}
	if patch.Region != nil {
		h.Region = *patch.Region
	}
	if patch.CountryCode != nil {
		h.CountryCode = *patch.CountryCode
	}
	if patch.IATA != nil && strings.TrimSpace(*patch.IATA) != "" {
		h.IATA = strings.ToUpper(strings.TrimSpace(*patch.IATA))
		if loc, ok := geo.Lookup(h.IATA); ok {
			h.Lat, h.Lon = loc.Lat, loc.Lon
			if h.CountryCode == "" {
				h.CountryCode = loc.CountryCode
			}
		}
	}
	if patch.Lat != nil {
		h.Lat = *patch.Lat
	}
	if patch.Lon != nil {
		h.Lon = *patch.Lon
	}
	if patch.Address != nil {
		h.Address = strings.TrimSpace(*patch.Address)
	}
	if patch.Notes != nil {
		h.Notes = *patch.Notes
	}
	if patch.Billing != nil {
		h.Billing = normalizeBillingConfig(*patch.Billing)
	}
	if patch.Inbound != nil {
		if !sshInboundFieldsEqual(oldInbound, *patch.Inbound) {
			if err := RequireDirectSSHAuthorized(caller); err != nil {
				return nil, err
			}
		}
		h.Inbound = *patch.Inbound
	}
	normInbound, err := normalizeAndValidateInbound(h.Kind, h.Profile, h.Modules, h.Inbound)
	if err != nil {
		return nil, err
	}
	h.Inbound = normInbound
	if patch.Public != nil {
		h.Public = *patch.Public
	}

	h.DesiredConfigV++
	if err := s.Meta.SaveHost(h); err != nil {
		return nil, err
	}
	if oldInbound.SSHEnabled && !h.Inbound.SSHEnabled {
		_ = s.Meta.RevokeDirectSSHByHost(h.ID, "ssh_disabled_on_host")
		// hm:if webssh
		s.CloseWebSSHSessionsByHostID(h.ID, "ssh_disabled_on_host")
		// hm:end
	} else if !slices.Equal(oldInbound.SSHAllowedUsers, h.Inbound.SSHAllowedUsers) {
		effAllowed := h.Inbound.SSHAllowedUsers
		if len(effAllowed) == 0 {
			cfg, _ := s.Meta.GetDirectSSHSettings()
			defU := strings.TrimSpace(cfg.DefaultSSHTargetUser)
			if defU == "" {
				defU = model.DefaultSSHTargetUser
			}
			effAllowed = []string{defU}
		}
		_ = s.Meta.RevokeDirectSSHByHostNotInUsers(h.ID, effAllowed, "target_user_no_longer_allowed")
	}
	s.InvalidatePublicCache()
	if s.Alerts != nil && (patch.FolderID != nil || patch.Tags != nil) {
		s.Alerts.ReconcileStaleIncidents()
	}

	if s.GW != nil {
		inboundChanged := !inboundConfigEqual(oldInbound, h.Inbound) || oldAddr != h.Address
		if inboundChanged {
			// O-14：入站端口、宣告地址或中继能力变化，全网刷新 PeerEndpoints
			s.configSyncWg.Go(s.GW.BroadcastConfigRefresh)
		} else {
			s.GW.InvalidateHostDigest(h.ID)
			s.configSyncWg.Go(func() { _ = s.GW.PushDesiredConfig(h.ID) })
		}
		// hm:if network
		if h.Kind == model.HostKindAgent && (inboundChanged || patch.Modules != nil || patch.Name != nil || patch.IATA != nil) {
			s.refreshExistingMeshTargetsForHostAsync(h.ID)
		}
		// hm:end
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host.update", h.ID, "config_v="+fmt.Sprint(h.DesiredConfigV), "ok")
	h.Modules = h.Modules.ForBuild()
	return h, nil
}

func normalizeBillingConfig(b model.BillingConfig) model.BillingConfig {
	// 计费固定按所选网卡（默认主网卡）1x 原始流量统计
	if len(b.IncludeNICs) > 0 {
		seen := make(map[string]struct{}, len(b.IncludeNICs))
		clean := make([]string, 0, len(b.IncludeNICs))
		for _, raw := range b.IncludeNICs {
			for _, part := range strings.Split(raw, ",") {
				name := strings.TrimSpace(part)
				if name == "" {
					continue
				}
				if _, ok := seen[name]; ok {
					continue
				}
				seen[name] = struct{}{}
				clean = append(clean, name)
			}
		}
		b.IncludeNICs = clean
	}
	return b
}

// HostNICOption 描述主机可供选择用于计费统计的网卡信息。
type HostNICOption struct {
	Name      string   `json:"name"`
	State     string   `json:"state,omitempty"`
	IsPrimary bool     `json:"is_primary,omitempty"`
	Addrs     []string `json:"addrs,omitempty"`
	RxBps     float64  `json:"rx_bps,omitempty"`
	TxBps     float64  `json:"tx_bps,omitempty"`
	Selected  bool     `json:"selected"`
}

// DiscoverHostNICs 汇总并可选实时探测主机上的非回环网卡，供管理员选择按主网卡或指定网卡 1x 计费。
func (s *Service) DiscoverHostNICs(ctx context.Context, caller Caller, hostID string, liveRefresh bool) ([]HostNICOption, string, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return nil, "", err
	}
	if err := s.Authorize(caller, model.ScopeReadOnly, hostID); err != nil {
		return nil, "", err
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, "", err
	}

	selectedSet := make(map[string]bool, len(h.Billing.IncludeNICs))
	for _, n := range h.Billing.IncludeNICs {
		selectedSet[strings.TrimSpace(n)] = true
	}

	optMap := make(map[string]*HostNICOption)
	ensure := func(name string) *HostNICOption {
		name = strings.TrimSpace(name)
		if name == "" || name == "lo" || name == "lo0" || name == "bonding_masters" {
			return nil
		}
		if o, ok := optMap[name]; ok {
			return o
		}
		o := &HostNICOption{Name: name, Selected: selectedSet[name]}
		optMap[name] = o
		return o
	}

	for _, n := range h.Capabilities.NetIfaces {
		ensure(n)
	}
	for _, n := range h.Billing.IncludeNICs {
		ensure(n)
	}
	if s.Metrics != nil {
		if lat, ok := s.Metrics.GetLatestHostMetric(h.ID); ok {
			for _, nic := range lat.NICs {
				if o := ensure(nic.Name); o != nil {
					o.RxBps = nic.RxBps
					o.TxBps = nic.TxBps
					if o.State == "" {
						o.State = "UP"
					}
				}
			}
		}
	}

	primaryIface := ""
	if liveRefresh && s.GW != nil && s.GW.IsOnline(h.ID) && h.Modules.Ops {
		const probeScript = `
set -u
PRIMARY=""
if command -v ip >/dev/null 2>&1; then
  PRIMARY="$(ip route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}')"
  if [ -z "$PRIMARY" ]; then
    PRIMARY="$(ip -6 route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}')"
  fi
  echo "PRIMARY:$PRIMARY"
  for p in /sys/class/net/*; do
    [ -d "$p" ] || continue
    n="$(basename "$p")"
    [ "$n" = "lo" ] && continue
    st="$(cat "$p/operstate" 2>/dev/null || echo unknown)"
    ips="$(ip -o addr show dev "$n" scope global 2>/dev/null | awk '{print $4}' | paste -sd, -)"
    echo "NIC:$n|$st|$ips"
  done
elif command -v route >/dev/null 2>&1 && command -v ifconfig >/dev/null 2>&1; then
  PRIMARY="$(route -n get default 2>/dev/null | awk '/interface:/{print $2; exit}')"
  echo "PRIMARY:$PRIMARY"
  for n in $(ifconfig -l 2>/dev/null); do
    [ "$n" = "lo0" ] && continue
    st="$(ifconfig "$n" 2>/dev/null | grep -q "status: active" && echo up || echo down)"
    ips="$(ifconfig "$n" 2>/dev/null | awk '/inet /{print $2}' | paste -sd, -)"
    echo "NIC:$n|$st|$ips"
  done
fi
`
		var outBuf strings.Builder
		var outMu sync.Mutex
		runCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		_, execErr := s.GW.ExecOnHost(runCtx, h.ID, protocol.ExecReqMsg{
			RunID:      fmt.Sprintf("nics_%s_%d", h.ID, time.Now().UnixNano()),
			AttemptID:  1,
			Kind:       "shell",
			Script:     probeScript,
			TimeoutSec: 10,
		}, func(stream, data string) {
			if stream == "stdout" {
				outMu.Lock()
				outBuf.WriteString(data)
				outMu.Unlock()
			}
		})
		if execErr == nil {
			var discoveredNames []string
			for _, line := range strings.Split(outBuf.String(), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "PRIMARY:") {
					primaryIface = strings.TrimSpace(strings.TrimPrefix(line, "PRIMARY:"))
				} else if strings.HasPrefix(line, "NIC:") {
					parts := strings.SplitN(strings.TrimPrefix(line, "NIC:"), "|", 3)
					if len(parts) >= 1 {
						if o := ensure(parts[0]); o != nil {
							discoveredNames = append(discoveredNames, o.Name)
							if len(parts) >= 2 && strings.TrimSpace(parts[1]) != "" {
								o.State = strings.ToUpper(strings.TrimSpace(parts[1]))
							}
							if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
								o.Addrs = strings.Split(strings.TrimSpace(parts[2]), ",")
							}
						}
					}
				}
			}
			if len(discoveredNames) > 0 {
				sort.Strings(discoveredNames)
				h.Capabilities.NetIfaces = discoveredNames
				_ = s.Meta.SaveHost(h)
			}
		}
	}

	out := make([]HostNICOption, 0, len(optMap))
	for _, o := range optMap {
		if primaryIface != "" && o.Name == primaryIface {
			o.IsPrimary = true
		}
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsPrimary != out[j].IsPrimary {
			return out[i].IsPrimary
		}
		if out[i].Selected != out[j].Selected {
			return out[i].Selected
		}
		return out[i].Name < out[j].Name
	})
	return out, primaryIface, nil
}

// IssueInstallCommands 为节点生成一次性短期注册 Token 和经严格单引号转义的一键安装与卸载命令（R-8）。
func (s *Service) IssueInstallCommands(caller Caller, hostID string) (*InstallCommands, error) {
	if err := s.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
		return nil, err
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	plain, bt, err := s.Meta.CreateBootstrapToken(h.ID, h.Profile, 60*time.Minute)
	if err != nil {
		return nil, err
	}
	pin := "sha256:" + s.Auth.RootPinSHA256()
	baseURL := strings.TrimRight(s.Cfg.ControlPublicURL, "/")
	agentAddr := s.Cfg.AgentPublicAddr

	args := []string{
		"--control", ShellQuote(agentAddr),
		"--download-base", ShellQuote(baseURL),
		"--token", ShellQuote(plain),
		"--ca-pin", ShellQuote(pin),
		"--profile", ShellQuote(string(h.Profile)),
	}
	if h.Inbound.Enabled && h.Inbound.ListenPort > 0 {
		args = append(args, "--listen-port", ShellQuote(fmt.Sprintf("%d", h.Inbound.ListenPort)))
		if h.Inbound.AdvertiseHost != "" {
			advPort := h.Inbound.AdvertisePort
			if advPort <= 0 {
				advPort = h.Inbound.ListenPort
			}
			args = append(args, "--advertise-addr", ShellQuote(net.JoinHostPort(h.Inbound.AdvertiseHost, fmt.Sprint(advPort))))
		}
	} else {
		args = append(args, "--no-inbound")
	}

	scriptURL := ShellQuote(baseURL + "/bootstrap/install.sh")
	cmd := fmt.Sprintf("curl -fsSL %s | sudo sh -s -- %s", scriptURL, strings.Join(args, " "))
	uninstallCmd := "sudo /usr/local/bin/hostmoon-agent uninstall --purge"

	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host.issue_install", h.ID, "boot="+bt.ID, "ok")
	return &InstallCommands{
		HostID:         h.ID,
		BootstrapToken: plain,
		ExpiresAt:      bt.ExpiresAt,
		CAPinSHA256:    pin,
		LinuxCommand:   cmd,
		MacOSCommand:   cmd,
		UninstallCmd:   uninstallCmd,
	}, nil
}

type AgentUninstallResult struct {
	Sent          bool   `json:"sent"`
	Revoked       bool   `json:"revoked"`
	Accepted      bool   `json:"accepted"`
	CleanupStatus string `json:"cleanup_status"`
	Note          string `json:"note"`
}

// SelfUninstallHost 保持已有调用方的 sent 语义。清理结果使用 SelfUninstallHostReport。
func (s *Service) SelfUninstallHost(caller Caller, hostID string, purge bool) (bool, error) {
	res, err := s.SelfUninstallHostReport(context.Background(), caller, hostID, purge)
	return res != nil && res.Sent, err
}

func (s *Service) SelfUninstallHostReport(ctx context.Context, caller Caller, hostID string, purge bool) (*AgentUninstallResult, error) {
	if err := s.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
		return nil, err
	}
	if err := model.SafeHostID(hostID); err != nil {
		return nil, err
	}
	host, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	res := &AgentUninstallResult{CleanupStatus: "not_sent"}
	audit := func(stage string) {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host.self_uninstall", hostID,
			fmt.Sprintf("install=%s purge=%v sent=%v revoked=%v accepted=%v cleanup=%s", host.ActiveInstallID, purge, res.Sent, res.Revoked, res.Accepted, res.CleanupStatus), stage)
	}
	var waiter *agentgw.UninstallWaiter
	if s.GW != nil && s.GW.IsOnline(hostID) {
		waiter, err = s.GW.BeginSelfUninstall(hostID, host.ActiveInstallID, purge)
		if err == nil {
			res.Sent = true
			res.CleanupStatus = "pending_verification"
			audit("sent")
		}
	}
	// 退役事务包含吊销证书和结案告警。不能为等待清理进度而保留控制面权限。
	_, revokeErr := s.Meta.RevokeExpectedInstallation(hostID, host.ActiveInstallID)
	if s.GW != nil {
		s.GW.KickInstallation(hostID, host.ActiveInstallID)
	}
	if revokeErr != nil {
		if waiter != nil {
			s.GW.ForgetSelfUninstall(waiter)
		}
		audit("revocation_failed")
		return res, fmt.Errorf("节点证书吊销失败（卸载指令已发送=%v）: %w", res.Sent, revokeErr)
	}
	res.Revoked = true
	audit("revoked")
	if s.Alerts != nil {
		s.Alerts.ClearHostActive(hostID)
	}
	if s.GW != nil {
		s.configSyncWg.Go(s.GW.BroadcastConfigRefresh)
	}
	s.InvalidatePublicCache()
	// hm:if network
	s.invalidateHostHealthCaches(hostID)
	// hm:end
	if res.Sent {
		res.CleanupStatus = s.GW.WaitSelfUninstall(ctx, waiter, func() {
			res.Accepted = true
			audit(protocol.UninstallAccepted)
		})
	}
	switch res.CleanupStatus {
	case protocol.UninstallCompleted:
		res.Accepted = true
		res.Note = "已确认清除服务、配置和程序"
		if !purge {
			res.Note = "已确认停用服务，按要求保留配置和程序"
		}
	case protocol.UninstallFailed:
		res.Note = "节点报告本机清理失败，请检查 Agent 日志并在本机处理"
	case "not_sent":
		res.Note = "节点已退役，卸载指令未送达，请在本机处理"
	default:
		res.Note = "节点已退役，未收到本机清理完成回执，请在本机核实"
	}
	audit(res.CleanupStatus)
	return res, nil
}

// DeleteHost 吊销节点证书、断开会话、结案活跃告警、可选清除分片、删除资产并全网推送吊销名单（P0-4b/O-14/O-15）。
func (s *Service) DeleteHost(caller Caller, hostID string, purgeMetrics bool) (reclaimedBytes int64, err error) {
	if err := s.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
		return 0, err
	}
	if err := model.SafeHostID(hostID); err != nil {
		return 0, err
	}
	_, _ = s.Meta.RevokeHostInstallations(hostID)
	if s.GW != nil {
		s.GW.KickHost(hostID)
	}
	_, _ = s.Meta.ResolveHostIncidents(hostID, "host deleted")
	if s.Alerts != nil {
		s.Alerts.ClearHostActive(hostID)
	}
	if purgeMetrics && s.Metrics != nil {
		reclaimedBytes, _, _ = s.Metrics.PurgeHostMetrics(hostID, 0)
	}
	if err := s.Meta.DeleteHost(hostID); err != nil {
		return reclaimedBytes, err
	}
	s.InvalidatePublicCache()
	// hm:if network
	s.invalidateHostHealthCaches(hostID)
	// hm:end
	if s.GW != nil {
		s.configSyncWg.Go(s.GW.BroadcastConfigRefresh)
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host.delete", hostID, fmt.Sprintf("purge=%v reclaimed=%d", purgeMetrics, reclaimedBytes), "ok")
	return reclaimedBytes, nil
}

// PurgeHostMetrics 严格校验管理权限、合法主机 ID、天数边界与显式全清意图后物理清理该主机历史时序分片（P0-1 / P0-2 / G3）。
// REST / MCP / ActionPlan 共享同一校验边界：拒绝负值、超范围值及未显式声明 purgeAll=true 的全清请求。
func (s *Service) PurgeHostMetrics(caller Caller, hostID string, olderThanDays int, purgeAll bool) (int64, int, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return 0, 0, err
	}
	if err := s.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
		return 0, 0, err
	}
	if olderThanDays < 0 || olderThanDays > model.MaxRetentionKeepDays {
		return 0, 0, fmt.Errorf("older_than_days 必须为 1 至 %d 的整数，或显式指定全量清空（purge_all=true）", model.MaxRetentionKeepDays)
	}
	if purgeAll && olderThanDays > 0 {
		return 0, 0, errors.New("purge_all=true 与 older_than_days>0 互斥，请勿同时指定")
	}
	if !purgeAll && olderThanDays == 0 {
		return 0, 0, errors.New("清空全量历史必须显式声明 purge_all=true，或指定 older_than_days >= 1")
	}
	var beforeMs int64
	if !purgeAll && olderThanDays > 0 {
		beforeMs = time.Now().UTC().AddDate(0, 0, -olderThanDays).UnixMilli()
	}
	b, c, err := s.Metrics.PurgeHostMetrics(hostID, beforeMs)
	if err != nil {
		return 0, 0, err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "metrics.purge", hostID, fmt.Sprintf("days=%d all=%v reclaimed=%d files=%d", olderThanDays, purgeAll, b, c), "ok")
	return b, c, nil
}

// GetStorageRetentionChecked 严格区分「未配置(ErrNotFound)」与真实读取错误，
// 防止定时清理在 DB/解码故障时错误回退默认天数并误删长保留历史数据（P1-14）。
func (s *Service) GetStorageRetentionChecked() (model.StorageRetentionConfig, error) {
	var cfg model.StorageRetentionConfig
	err := s.Meta.GetSetting("storage_retention", &cfg)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return cfg.Normalized(), nil
		}
		return model.StorageRetentionConfig{}, err
	}
	return cfg.Normalized(), nil
}

// GetStorageRetention 返回当前生效的全局数据保留策略与逐节点覆写（默认：节点监控 180 天、网络数据 365 天）。
func (s *Service) GetStorageRetention() model.StorageRetentionConfig {
	cfg, err := s.GetStorageRetentionChecked()
	if err != nil {
		var def model.StorageRetentionConfig
		return def.Normalized()
	}
	return cfg
}

// UpdateStorageRetention 更新全局默认数据保留策略（加互斥锁防并发覆写，保留已有未传覆写）。
func (s *Service) UpdateStorageRetention(caller Caller, req model.StorageRetentionConfig) (model.StorageRetentionConfig, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return model.StorageRetentionConfig{}, err
	}
	if req.DefaultMetricsKeepDays <= 0 || req.DefaultMetricsKeepDays > model.MaxRetentionKeepDays {
		return model.StorageRetentionConfig{}, fmt.Errorf("节点监控保留天数须在 1~%d 天之间", model.MaxRetentionKeepDays)
	}
	if req.DefaultNetworkKeepDays <= 0 || req.DefaultNetworkKeepDays > model.MaxRetentionKeepDays {
		return model.StorageRetentionConfig{}, fmt.Errorf("网络数据保留天数须在 1~%d 天之间", model.MaxRetentionKeepDays)
	}
	s.retentionMu.Lock()
	defer s.retentionMu.Unlock()

	cur, err := s.GetStorageRetentionChecked()
	if err != nil {
		return model.StorageRetentionConfig{}, fmt.Errorf("读取当前保留策略失败: %w", err)
	}
	if req.HostOverrides == nil {
		req.HostOverrides = cur.HostOverrides
	}
	next := req.Normalized()
	if err := s.Meta.SetSetting("storage_retention", next); err != nil {
		return model.StorageRetentionConfig{}, err
	}
	s.Meta.WriteAudit(
		caller.Actor,
		caller.SourceIP,
		"storage.retention.update",
		"global",
		fmt.Sprintf("metrics=%dd network=%dd overrides=%d", next.DefaultMetricsKeepDays, next.DefaultNetworkKeepDays, len(next.HostOverrides)),
		"ok",
	)
	return next, nil
}

// UpdateHostStorageRetention 更新单台主机的节点监控与网络数据保留天数（0 表示继承全局默认；并发互斥保护）。
func (s *Service) UpdateHostStorageRetention(caller Caller, hostID string, pol model.HostRetentionPolicy) (model.StorageRetentionConfig, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return model.StorageRetentionConfig{}, err
	}
	if err := s.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
		return model.StorageRetentionConfig{}, err
	}
	if pol.MetricsKeepDays < 0 || pol.MetricsKeepDays > model.MaxRetentionKeepDays {
		return model.StorageRetentionConfig{}, fmt.Errorf("节点监控保留天数须在 0~%d 天之间（0 表示继承默认）", model.MaxRetentionKeepDays)
	}
	if pol.NetworkKeepDays < 0 || pol.NetworkKeepDays > model.MaxRetentionKeepDays {
		return model.StorageRetentionConfig{}, fmt.Errorf("网络数据保留天数须在 0~%d 天之间（0 表示继承默认）", model.MaxRetentionKeepDays)
	}
	s.retentionMu.Lock()
	defer s.retentionMu.Unlock()

	cfg, err := s.GetStorageRetentionChecked()
	if err != nil {
		return model.StorageRetentionConfig{}, fmt.Errorf("读取当前保留策略失败: %w", err)
	}
	if cfg.HostOverrides == nil {
		cfg.HostOverrides = make(map[string]model.HostRetentionPolicy)
	}
	if pol.MetricsKeepDays == 0 && pol.NetworkKeepDays == 0 {
		delete(cfg.HostOverrides, hostID)
	} else {
		cfg.HostOverrides[hostID] = pol
	}
	next := cfg.Normalized()
	if err := s.Meta.SetSetting("storage_retention", next); err != nil {
		return model.StorageRetentionConfig{}, err
	}
	s.Meta.WriteAudit(
		caller.Actor,
		caller.SourceIP,
		"storage.retention.host_update",
		hostID,
		fmt.Sprintf("metrics=%dd network=%dd", pol.MetricsKeepDays, pol.NetworkKeepDays),
		"ok",
	)
	return next, nil
}

// EnforceStorageRetention 立即按当前全局及逐节点保留策略执行一次过期数据清理（读取策略失败则拒绝执行）。
func (s *Service) EnforceStorageRetention(caller Caller) (int64, int, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return 0, 0, err
	}
	cfg, err := s.GetStorageRetentionChecked()
	if err != nil {
		return 0, 0, fmt.Errorf("读取数据保留策略失败，已取消清理以防误删: %w", err)
	}
	reclaimed, removed := s.Metrics.EnforceRetentionWithPolicy(cfg)
	s.Meta.WriteAudit(
		caller.Actor,
		caller.SourceIP,
		"storage.retention.enforce",
		"global",
		fmt.Sprintf("reclaimed=%d files=%d", reclaimed, removed),
		"ok",
	)
	return reclaimed, removed, nil
}

func randomHexID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func (s *Service) ExecAdhoc(ctx context.Context, caller Caller, hostID string, kind model.StepKind, script, runAsUser string, timeoutSec int, idemKey string) (*model.TaskRun, error) {
	if hostID == "" {
		return nil, errors.New("host_id is required")
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, hostID); err != nil {
		return nil, err
	}
	if kind == "" {
		kind = model.StepShell
	}
	run, err := s.Sched.ExecAdhoc(ctx, hostID, kind, script, runAsUser, timeoutSec, caller.Actor, idemKey)
	if err != nil {
		return nil, err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "host.exec", hostID, "run_id="+run.ID+" kind="+string(kind), "ok")
	return run, nil
}

func (s *Service) StartFileTransfer(ctx context.Context, caller Caller, srcHostID, dstHostID, srcPath, dstPath string, routeMode model.TransferRouteMode, relayHostID string, maxBytes int64, source string, ipFamilies ...model.TransferIPFamily) (*model.TaskRun, error) {
	if srcHostID == "" || dstHostID == "" || srcPath == "" || dstPath == "" {
		return nil, errors.New("source_host_id, destination_host_id, source_path and destination_path are required")
	}
	ipFamily := model.TransferIPAuto
	if len(ipFamilies) > 0 {
		f, ok := model.NormalizeTransferIPFamily(model.TransferIPFamily(strings.ToLower(strings.TrimSpace(string(ipFamilies[0])))))
		if !ok {
			return nil, fmt.Errorf("无效的直连链路协议 %q（仅支持 auto / ipv4 / ipv6）", ipFamilies[0])
		}
		ipFamily = f
	}
	// 全局中继策略强制生效（fail-closed：读取全局规则失败绝不静默降级，G5）
	rule, hasRule, ruleErr := s.Meta.FindRelayRouteRuleChecked(srcHostID, dstHostID)
	if ruleErr != nil {
		return nil, fmt.Errorf("读取全局中继规则失败，已中止传输: %w", ruleErr)
	}
	if hasRule {
		if routeMode == model.TransferViaRelay && relayHostID != "" && relayHostID != rule.RelayHostID {
			return nil, errors.New("该路径已在中继设置中绑定中继节点，不允许叠加或指定其他中继")
		}
		routeMode = model.TransferViaRelay
		relayHostID = rule.RelayHostID
	}
	if routeMode == "" {
		routeMode = model.TransferViaControl
	}
	if routeMode == model.TransferViaRelay {
		if relayHostID == "" {
			return nil, errors.New("via_relay requires relay_host_id")
		}
		rh, err := s.Meta.GetHost(relayHostID)
		if err != nil || !rh.Inbound.Enabled || !rh.Inbound.RelayCapable {
			return nil, fmt.Errorf("relay host %s is not relay-capable", relayHostID)
		}
	}
	authHostIDs := []string{srcHostID, dstHostID}
	if relayHostID != "" {
		authHostIDs = append(authHostIDs, relayHostID)
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, authHostIDs...); err != nil {
		return nil, err
	}
	draft := &model.Task{
		Name: "跨主机流式传输", ScheduleType: model.ScheduleOnce, Notify: "never",
		AuthorizedHostIDs: authHostIDs,
		Steps: []model.TaskStep{{
			Name: "流式传输", Kind: model.StepTransfer,
			SourceHostID: srcHostID, DestinationHostID: dstHostID,
			SourcePath: srcPath, DestinationPath: dstPath,
			RouteMode: routeMode, IPFamily: ipFamily, RelayHostID: relayHostID, MaxBytes: maxBytes, TimeoutSec: 0,
		}},
	}
	if source == "" {
		source = "manual"
	}
	var key string
	run, err := s.Sched.EnqueueTask(ctx, draft, source, caller.Actor, key, nil)
	if err != nil {
		return nil, err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "file.transfer", srcHostID+"->"+dstHostID, "run_id="+run.ID+" mode="+string(routeMode)+" ip_family="+string(ipFamily), "ok")
	return run, nil
}

// validateAndNormalizeAlertRule 校验并规范化告警规则参数；forPreview 为 true 时允许规则名称暂为空。
func validateAndNormalizeAlertRule(r *model.AlertRule, forPreview bool) error {
	r.Name = strings.TrimSpace(r.Name)
	if !forPreview && r.Name == "" {
		return errors.New("alert rule name is required")
	}
	if strings.TrimSpace(string(r.Kind)) == "" {
		return errors.New("alert rule kind is required")
	}
	if !r.Kind.Available() {
		return fmt.Errorf("%w: unsupported alert rule kind %q", ErrBadRequest, r.Kind)
	}
	// hm:if network
	if r.Kind == model.AlertNetHealthDegraded {
		if r.Threshold <= 0 {
			r.Threshold = 2
		} else {
			lvl := math.Round(r.Threshold)
			if lvl < 1 || lvl > 5 {
				return fmt.Errorf("net_health_degraded threshold must be between 1 (elevated) and 5 (outage), got %.0f", r.Threshold)
			}
			r.Threshold = lvl
		}
	}
	// hm:end
	switch strings.ToLower(strings.TrimSpace(r.Severity)) {
	case "info", "warning", "critical":
		r.Severity = strings.ToLower(strings.TrimSpace(r.Severity))
	case "":
		r.Severity = "warning"
	default:
		return fmt.Errorf("invalid severity %q", r.Severity)
	}
	if r.ForSeconds < 0 {
		r.ForSeconds = 0
	}
	if r.CooldownSec < 0 {
		r.CooldownSec = 0
	}
	if r.Condition != nil {
		c := r.Condition
		c.CompareMode = strings.ToLower(strings.TrimSpace(c.CompareMode))
		switch c.CompareMode {
		case "", "absolute", "rise_pct", "rise_abs":
		default:
			return fmt.Errorf("invalid condition.compare_mode %q", c.CompareMode)
		}
		c.BaselineWindow = strings.ToLower(strings.TrimSpace(c.BaselineWindow))
		switch c.BaselineWindow {
		case "", "1h", "6h", "24h", "3d", "7d", "prev_day_same_hour":
		default:
			return fmt.Errorf("invalid condition.baseline_window %q", c.BaselineWindow)
		}
		c.MetricStat = strings.ToLower(strings.TrimSpace(c.MetricStat))
		switch c.MetricStat {
		case "", "p50", "mean", "p95":
		default:
			return fmt.Errorf("invalid condition.metric_stat %q", c.MetricStat)
		}
		if c.EvalWindowSec < 0 {
			c.EvalWindowSec = 0
		}
		if c.EvalWindowSec > 900 {
			c.EvalWindowSec = 900
		}
		if c.MinAbsDelta < 0 {
			return errors.New("condition.min_abs_delta cannot be negative")
		}
		if c.MinBaselinePts < 0 {
			c.MinBaselinePts = 0
		}
	}
	if r.RoutePolicy != nil {
		p := r.RoutePolicy
		p.AggregateMode = strings.ToLower(strings.TrimSpace(p.AggregateMode))
		switch p.AggregateMode {
		case "", "single", "host_isp_all", "host_isp_min", "scope_isp_all":
		default:
			return fmt.Errorf("invalid route_policy.aggregate_mode %q", p.AggregateMode)
		}
		p.ChangeType = strings.ToLower(strings.TrimSpace(p.ChangeType))
		switch p.ChangeType {
		case "", "any", "label_only", "downgrade_only":
		default:
			return fmt.Errorf("invalid route_policy.change_type %q", p.ChangeType)
		}
		if p.MinCities < 0 {
			p.MinCities = 0
		}
		if p.MinRatioPct < 0 {
			p.MinRatioPct = 0
		}
		if p.MinRatioPct > 100 {
			p.MinRatioPct = 100
		}
		if p.ConfirmRuns < 0 {
			p.ConfirmRuns = 0
		}
		if p.ConfirmRuns > 2 {
			p.ConfirmRuns = 2
		}
	}
	if r.QuietHours != nil {
		q := r.QuietHours
		q.Start = strings.TrimSpace(q.Start)
		q.End = strings.TrimSpace(q.End)
		q.Timezone = strings.TrimSpace(q.Timezone)
		if q.Enabled {
			if _, err := time.Parse("15:04", q.Start); err != nil {
				return fmt.Errorf("invalid quiet_hours.start %q (expected HH:MM)", q.Start)
			}
			if _, err := time.Parse("15:04", q.End); err != nil {
				return fmt.Errorf("invalid quiet_hours.end %q (expected HH:MM)", q.End)
			}
			if q.Timezone != "" {
				if _, err := time.LoadLocation(q.Timezone); err != nil {
					return fmt.Errorf("invalid quiet_hours.timezone %q", q.Timezone)
				}
			}
		}
	}
	return nil
}

// ListAlertRulesForCaller 列出调用方有权查看的告警规则；受主机限制的 Token 仅可见绑定到其授权主机子集的规则（P0-F）。
func (s *Service) ListAlertRulesForCaller(caller Caller) ([]model.AlertRule, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	rules, err := s.Meta.ListAlertRules()
	if err != nil {
		return nil, err
	}
	if !caller.IsHostScoped() {
		return rules, nil
	}
	out := make([]model.AlertRule, 0, len(rules))
	for _, r := range rules {
		if len(r.ScopeHostIDs) == 0 || len(r.ScopeFolderIDs) > 0 || len(r.ScopeTags) > 0 {
			continue
		}
		if s.Authorize(caller, model.ScopeReadOnly, r.ScopeHostIDs...) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// SaveAlertRule 校验规则作用域与既有规则所有权后持久化告警规则（禁止受限 Token 篡改全舰队规则，P0-F）。
func (s *Service) SaveAlertRule(caller Caller, r *model.AlertRule) error {
	if r == nil {
		return errors.New("alert rule is required")
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard); err != nil {
		return err
	}
	if err := validateAndNormalizeAlertRule(r, false); err != nil {
		return err
	}
	if caller.IsHostScoped() {
		if len(r.ScopeHostIDs) == 0 {
			return fmt.Errorf("%w: host-scoped token must specify scope_host_ids", ErrForbidden)
		}
		if len(r.ScopeFolderIDs) > 0 || len(r.ScopeTags) > 0 {
			return fmt.Errorf("%w: host-scoped token cannot use scope_folder_ids or scope_tags", ErrForbidden)
		}
		if err := s.Authorize(caller, model.ScopeOpsStandard, r.ScopeHostIDs...); err != nil {
			return err
		}
		if r.ID != "" {
			if existing, err := s.Meta.ListAlertRules(); err == nil {
				for _, old := range existing {
					if old.ID == r.ID {
						if len(old.ScopeHostIDs) == 0 || len(old.ScopeFolderIDs) > 0 || len(old.ScopeTags) > 0 {
							return fmt.Errorf("%w: host-scoped token cannot modify fleet-wide alert rule", ErrForbidden)
						}
						if err := s.Authorize(caller, model.ScopeOpsStandard, old.ScopeHostIDs...); err != nil {
							return err
						}
						break
					}
				}
			}
		}
	}
	if err := s.Meta.SaveAlertRule(r); err != nil {
		return err
	}
	if s.Alerts != nil {
		s.Alerts.ReconcileStaleIncidents()
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "alert.rule.save", r.ID, "name="+r.Name+" kind="+string(r.Kind), "ok")
	return nil
}

// PreviewAlertRule 对草稿告警规则执行只读试算（不落库、不发通知），严格按调用方主机权限过滤。
func (s *Service) PreviewAlertRule(ctx context.Context, caller Caller, r model.AlertRule) (*model.AlertRulePreviewResult, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	if err := validateAndNormalizeAlertRule(&r, true); err != nil {
		return nil, err
	}
	if s.Alerts == nil {
		return nil, errors.New("alert engine is not initialized")
	}
	allHosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	allowed := make([]model.Host, 0, len(allHosts))
	for _, h := range allHosts {
		if caller.CanAccessHost(h) {
			allowed = append(allowed, h)
		}
	}
	isOnline := func(hostID string) bool {
		return s.GW != nil && s.GW.IsOnline(hostID)
	}
	res := s.Alerts.PreviewRule(ctx, r, allowed, isOnline)
	return &res, nil
}

// DeleteAlertRule 校验既有规则作用域后删除告警规则（禁止受限 Token 删除全舰队规则，P0-F）。
func (s *Service) DeleteAlertRule(caller Caller, id string) error {
	if err := s.Authorize(caller, model.ScopeOpsStandard); err != nil {
		return err
	}
	if caller.IsHostScoped() {
		rules, err := s.Meta.ListAlertRules()
		if err != nil {
			return err
		}
		found := false
		for _, old := range rules {
			if old.ID == id {
				found = true
				if len(old.ScopeHostIDs) == 0 || len(old.ScopeFolderIDs) > 0 || len(old.ScopeTags) > 0 {
					return fmt.Errorf("%w: host-scoped token cannot delete fleet-wide alert rule", ErrForbidden)
				}
				if err := s.Authorize(caller, model.ScopeOpsStandard, old.ScopeHostIDs...); err != nil {
					return err
				}
				break
			}
		}
		if !found {
			return storage.ErrNotFound
		}
	}
	if err := s.Meta.DeleteAlertRule(id); err != nil {
		return err
	}
	if s.Alerts != nil {
		s.Alerts.ReconcileStaleIncidents()
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "alert.rule.delete", id, "", "ok")
	return nil
}

func (s *Service) SaveAlertChannel(caller Caller, ch *model.AlertChannel) error {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return err
	}
	if ch == nil {
		return errors.New("channel is required")
	}
	kind := model.WebhookChannelKind()
	if ch.Kind != "telegram" && ch.Kind != kind {
		return fmt.Errorf("渠道类型仅支持 telegram 或 %s", kind)
	}
	if ch.Kind == kind && ch.Config != nil {
		u, _ := ch.Config["url"].(string)
		allowHTTP, _ := ch.Config["allow_insecure_http"].(bool)
		allowPrivate, _ := ch.Config["allow_private_net"].(bool)
		if u != "" && u != storage.SecretPlaceholder {
			if err := alerting.ValidateWebhookURL(u, allowHTTP, allowPrivate); err != nil {
				return errors.New("无效的 Webhook 目标地址或不符合当前网络访问策略")
			}
		}
	}
	if err := s.Meta.SaveAlertChannel(ch); err != nil {
		return err
	}
	*ch = storage.MaskedAlertChannel(*ch)
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "alert.channel.save", ch.ID, "kind="+ch.Kind, "ok")
	return nil
}

func (s *Service) DeleteAlertChannel(caller Caller, id string) error {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return err
	}
	if err := s.Meta.DeleteAlertChannel(id); err != nil {
		return err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "alert.channel.delete", id, "", "ok")
	return nil
}

func (s *Service) TestAlertChannel(caller Caller, id string) error {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return err
	}
	chs, err := s.Meta.ListAlertChannels()
	if err != nil {
		return err
	}
	for _, ch := range chs {
		if ch.ID == id {
			err := s.Alerts.SendTestChannel(ch)
			res := "ok"
			if err != nil {
				res = "error"
			}
			s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "alert.channel.test", id, "kind="+ch.Kind, res)
			return err
		}
	}
	return storage.ErrNotFound
}

func (s *Service) AckIncident(caller Caller, id string) error {
	inc, err := s.Meta.GetIncident(id)
	if err != nil {
		return err
	}
	if strings.TrimSpace(inc.HostID) == "" {
		if err := s.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			return err
		}
	} else {
		if err := s.Authorize(caller, model.ScopeOpsStandard, inc.HostID); err != nil {
			return err
		}
	}
	if err := s.Meta.AckIncident(id, caller.Actor); err != nil {
		return err
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "alert.ack", id, "", "ok")
	return nil
}

func (s *Service) pushHostConfigAsync(hostID string) {
	if hostID == "" {
		return
	}
	_, _ = s.Meta.BumpHostDesiredConfig(hostID)
	if s.GW != nil {
		s.GW.InvalidateHostDigest(hostID)
		go func(id string) { _ = s.GW.PushDesiredConfig(id) }(hostID)
	}
}

// --- 二进制发布产物查找与 SHA-256 校验 ---

func (s *Service) ResolveAgentBinary(goos, goarch string) (filePath, sha256Hex, sigB64 string, err error) {
	filePath, sha256Hex, sigB64, _, err = s.resolveAgentBinarySigned(goos, goarch, false)
	return filePath, sha256Hex, sigB64, err
}

func (s *Service) resolveAgentBinarySigned(goos, goarch string, needPQ bool) (filePath, sha256Hex, sigB64, pqSigB64 string, err error) {
	goos = strings.ToLower(strings.TrimSpace(goos))
	goarch = strings.ToLower(strings.TrimSpace(goarch))
	name, p, pathErr := s.agentBinaryPath(goos, goarch)
	if pathErr != nil {
		return "", "", "", "", pathErr
	}
	absPath, absErr := filepath.Abs(p)
	if absErr != nil {
		absPath = p
	}
	info, statErr := os.Stat(p)
	if statErr != nil || info.IsDir() {
		if statErr == nil {
			statErr = errors.New("is a directory")
		}
		return "", "", "", "", fmt.Errorf("agent binary not built for %s/%s (%s): %w", goos, goarch, p, statErr)
	}
	var edPub, pqPub string
	if s.Auth != nil {
		edPub = s.Auth.ReleaseSignPublicKeyBase64()
		if needPQ {
			pqPub = s.Auth.ReleasePQPublicKeyBase64()
		}
	}
	ck := agentBinCacheKey{
		goos:        goos,
		goarch:      goarch,
		absPath:     absPath,
		size:        info.Size(),
		modTimeNano: info.ModTime().UnixNano(),
		edPub:       edPub,
		pqPub:       pqPub,
	}
	s.agentBinMu.RLock()
	if ent, ok := s.agentBinCache[ck]; ok && (!needPQ || ent.hasPQ) {
		s.agentBinMu.RUnlock()
		return p, ent.sha256Hex, ent.sigB64, ent.pqSigB64, nil
	}
	s.agentBinMu.RUnlock()

	flightKey := fmt.Sprintf("%s|%s|%s|%d|%d|%s|%s|%v", goos, goarch, absPath, ck.size, ck.modTimeNano, edPub, pqPub, needPQ)
	ent, ferr := s.agentBinFlight.Do(flightKey, func() (agentBinCacheEntry, error) {
		s.agentBinMu.RLock()
		if cached, ok := s.agentBinCache[ck]; ok && (!needPQ || cached.hasPQ) {
			s.agentBinMu.RUnlock()
			return cached, nil
		}
		// 若仅缺 PQ 签名且已有同文件非 PQ 条目，复用其 SHA-256 与 Ed25519 签名免重读磁盘
		var baseEnt agentBinCacheEntry
		hasBase := false
		if needPQ {
			baseKey := ck
			baseKey.pqPub = ""
			if cached, ok := s.agentBinCache[baseKey]; ok && cached.sha256Hex != "" {
				baseEnt = cached
				hasBase = true
			}
		}
		s.agentBinMu.RUnlock()

		out := baseEnt
		if !hasBase {
			f, oerr := os.Open(p)
			if oerr != nil {
				return agentBinCacheEntry{}, fmt.Errorf("agent binary not built for %s/%s (%s): %w", goos, goarch, p, oerr)
			}
			hasher := sha256.New()
			_, cerr := io.Copy(hasher, f)
			_ = f.Close()
			if cerr != nil {
				return agentBinCacheEntry{}, fmt.Errorf("agent binary not built for %s/%s (%s): %w", goos, goarch, p, cerr)
			}
			out.sha256Hex = hex.EncodeToString(hasher.Sum(nil))
			out.sigB64 = s.Auth.SignReleaseDigest([]byte(name + ":" + out.sha256Hex))
		}
		if needPQ && !out.hasPQ {
			pqSig, pqErr := s.Auth.SignReleaseDigestMLDSA87([]byte(name + ":" + out.sha256Hex))
			if pqErr != nil {
				return agentBinCacheEntry{}, fmt.Errorf("sign release ML-DSA-87 failed: %w", pqErr)
			}
			out.pqSigB64 = pqSig
			out.hasPQ = true
		}

		s.agentBinMu.Lock()
		if s.agentBinCache == nil {
			s.agentBinCache = make(map[agentBinCacheKey]agentBinCacheEntry, 8)
		}
		if len(s.agentBinCache) >= maxAgentBinCacheEntries {
			clear(s.agentBinCache)
		}
		s.agentBinCache[ck] = out
		if needPQ {
			baseKey := ck
			baseKey.pqPub = ""
			s.agentBinCache[baseKey] = agentBinCacheEntry{
				sha256Hex: out.sha256Hex,
				sigB64:    out.sigB64,
			}
		}
		s.agentBinMu.Unlock()
		return out, nil
	})
	if ferr != nil {
		return "", "", "", "", ferr
	}
	return p, ent.sha256Hex, ent.sigB64, ent.pqSigB64, nil
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
