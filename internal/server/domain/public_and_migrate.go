package domain

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// ErrStalePublicSnapshot 表示快照在构建/编码期间已被更新的公开策略代次取代，严禁发布或返回。
var ErrStalePublicSnapshot = errors.New("stale public snapshot discarded due to policy update")

// ErrPublicSnapshotNotReady 表示当前代次的安全公开快照尚未构建就绪。
var ErrPublicSnapshotNotReady = errors.New("public snapshot initializing")

// PublicEncodedPayload 保存不可变的预编码 JSON、预压缩 Gzip 与按表示区分的强 ETag，供 HTTP 层零计算直出（RFC 9110 §8.8.3.3）。
type PublicEncodedPayload struct {
	Raw          []byte
	Gzip         []byte
	ETag         string // identity 表示强 ETag（向后兼容旧字段名）
	ETagIdentity string
	ETagGzip     string
	ContentHash  string // 不含易变 generated_at 的业务内容指纹，用于跨轮次复用字节与强 ETag（提升 304 命中率）
}

// PublicSnapshot 为带策略代次保护的不可变游客全量与按需切片快照。
type PublicSnapshot struct {
	Gen            uint64
	BuiltAt        time.Time
	Proj           *model.PublicProjectionV1
	Summary        *model.PublicSummaryV1
	SummaryPayload PublicEncodedPayload
	// hm:if network
	NetworksByPubID     map[string]PublicEncodedPayload
	lazyNetworksByPubID map[string]*lazyEncodedPublicNet
	// hm:end
	publicProjectionIndex
	sampleFingerprint string

	prevOverviewSlim *PublicEncodedPayload
	prevOverviewFull *PublicEncodedPayload
	overviewSlimOnce sync.Once
	overviewSlimDone atomic.Bool
	overviewSlim     PublicEncodedPayload
	overviewFullOnce sync.Once
	overviewFullDone atomic.Bool
	overviewFull     PublicEncodedPayload
}

type publicProjectionIndex struct {
	pubCfgHash string
	// hm:if network
	chinaICMPEnabled    bool
	allowedSourcePubIDs map[string]struct{}
	seriesTargets       map[string][]model.NetProbeTarget
	// hm:end
}

var publicGzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

var generatedAtJSONKey = []byte(`"generated_at":"`)

// digestPublicRawSinglePass 单遍流式计算不含 "generated_at" 的内容摘要，同时返回用于派生强 ETag 的时间戳片段，
// 避免 encodePublicRawWithReuse 对同一份大型 JSON 载荷重复执行两次全量 SHA-256。
func digestPublicRawSinglePass(raw []byte) (cHash string, cSum [32]byte, tsVal []byte, valStart int, hasTS bool) {
	if len(raw) == 0 {
		return "", cSum, nil, 0, false
	}
	if idx := bytes.Index(raw, generatedAtJSONKey); idx >= 0 {
		vs := idx + len(generatedAtJSONKey)
		if endRel := bytes.IndexByte(raw[vs:], '"'); endRel >= 0 {
			ve := vs + endRel
			h := sha256.New()
			_, _ = h.Write(raw[:vs])
			_, _ = h.Write(raw[ve:])
			h.Sum(cSum[:0])
			return hex.EncodeToString(cSum[:12]), cSum, raw[vs:ve], vs, true
		}
	}
	cSum = sha256.Sum256(raw)
	return hex.EncodeToString(cSum[:12]), cSum, nil, 0, false
}

// encodePublicPayloadWithReuse 仅执行单次 json.Marshal、单遍 SHA-256 并复用 sync.Pool gzip writer；
// 当不含 generated_at 的业务内容指纹与上一份同代次切片完全一致时，直接复用原 Raw / Gzip / 强 ETag（RFC 9110）。
func encodePublicPayloadWithReuse(v any, prev *PublicEncodedPayload) PublicEncodedPayload {
	raw, err := json.Marshal(v)
	if err != nil {
		return PublicEncodedPayload{}
	}
	return encodePublicRawWithReuse(raw, prev)
}

func encodePublicRawWithReuse(raw []byte, prev *PublicEncodedPayload) PublicEncodedPayload {
	if len(raw) == 0 {
		return PublicEncodedPayload{}
	}
	cHash, cSum, tsVal, valStart, hasTS := digestPublicRawSinglePass(raw)
	if cHash != "" && prev != nil && len(prev.Raw) > 0 && prev.ContentHash == cHash {
		return *prev
	}
	var gzBuf bytes.Buffer
	gw := publicGzipWriterPool.Get().(*gzip.Writer)
	gw.Reset(&gzBuf)
	_, _ = gw.Write(raw)
	_ = gw.Close()
	gw.Reset(io.Discard)
	publicGzipWriterPool.Put(gw)

	etagSum := cSum
	if hasTS {
		var metaBuf [96]byte
		b := append(metaBuf[:0], cSum[:]...)
		b = binary.AppendUvarint(b, uint64(valStart))
		b = append(b, 0xff)
		b = append(b, tsVal...)
		etagSum = sha256.Sum256(b)
	}
	baseHash := hex.EncodeToString(etagSum[:10])
	etagID := `"` + baseHash + `-id"`
	etagGZ := `"` + baseHash + `-gz"`
	return PublicEncodedPayload{
		Raw:          raw,
		Gzip:         gzBuf.Bytes(),
		ETag:         etagID,
		ETagIdentity: etagID,
		ETagGzip:     etagGZ,
		ContentHash:  cHash,
	}
}

func (snap *PublicSnapshot) encodeOverview(full bool, prev *PublicEncodedPayload) PublicEncodedPayload {
	view := snap.Proj
	// hm:if network
	var sources []model.PublicNetworkSourceMetaDTO
	if snap.Summary != nil {
		sources = snap.Summary.NetworkSources
	} else {
		sources = snap.Proj.NetworkSources
	}
	view = buildPublicOverviewProjection(snap.Proj, sources, full)
	// hm:end
	return encodePublicPayloadWithReuse(view, prev)
}

// OverviewPayload 按需编码游客概览，并复用上一代内容相同的载荷。
func (snap *PublicSnapshot) OverviewPayload(full bool) PublicEncodedPayload {
	if snap == nil || snap.Proj == nil {
		return PublicEncodedPayload{}
	}
	if full {
		snap.overviewFullOnce.Do(func() {
			snap.overviewFull = snap.encodeOverview(true, snap.prevOverviewFull)
			snap.overviewFullDone.Store(true)
		})
		return snap.overviewFull
	}
	snap.overviewSlimOnce.Do(func() {
		snap.overviewSlim = snap.encodeOverview(false, snap.prevOverviewSlim)
		snap.overviewSlimDone.Store(true)
	})
	return snap.overviewSlim
}

func publicPortalConfigHash(cfg model.PublicPortalConfig) string {
	b, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// --- 轻量零依赖泛型 singleflight 合并器（消除游客投影缓存击穿，O-18） ---

type sfCall[T any] struct {
	wg  sync.WaitGroup
	val T
	err error
}

type typedSingleflight[T any] struct {
	mu   sync.Mutex
	call *sfCall[T]
}

func (g *typedSingleflight[T]) Do(fn func() (T, error)) (T, error) {
	g.mu.Lock()
	if c := g.call; c != nil {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &sfCall[T]{}
	c.wg.Add(1)
	g.call = c
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		if g.call == c {
			g.call = nil
		}
		g.mu.Unlock()
		c.wg.Done()
	}()

	c.val, c.err = fn()
	return c.val, c.err
}

type singleflightGroup = typedSingleflight[*model.PublicProjectionV1]

// --- 游客纯只读展示面板严格白名单 DTO 投影（P0-7 / O-18 / P1-11） ---

// InvalidatePublicProjectionOnly 仅递增公开策略代次并清空当前公开快照（含 seriesTargets 索引），
// 用于只影响公开投影的配置变更，保留管理端网络聚合、基线与路由途经点缓存。
func (s *Service) InvalidatePublicProjectionOnly() {
	s.projMu.Lock()
	s.projGen.Add(1)
	s.projSnap = nil
	s.projMu.Unlock()
}

// InvalidatePublicCache 在同一互斥边界内同步递增公开策略代次并清空当前快照与网络/舰队总览缓存；
// 任何旧代次正在进行中的后台计算在提交前会检测代次失配并直接丢弃且禁止通过 singleflight 返回（P1-11 / G1）。
// 不再默认连坐清空 baselineCache 与 traceWpCache（主机/目标/策略变更处按受影响主机精确失效）。
func (s *Service) InvalidatePublicCache() {
	s.InvalidatePublicProjectionOnly()
	// hm:if network
	s.invalidateNetworkOverviewCache()
	// hm:end
	s.invalidateFleetOverviewCache()
}

// isPublicHostVisible 统一判定某台纳管主机是否被管理员显式配置为允许在游客状态页公开展示。
// 与节点总览 Tab 过滤口径严格一致：须开启 public.visible、非 ops-lite 且未退役。
func isPublicHostVisible(h model.Host) bool {
	return strings.TrimSpace(h.ID) != "" &&
		h.Public.Visible &&
		h.Profile != model.ProfileOpsLite &&
		h.Status != model.HostStatusRetired
}

func publicHostID(hostID string) string {
	return "pub_" + storage.SHA256Hex("host|" + hostID)[:10]
}

var (
	reSensitiveIPv4   = regexp.MustCompile(`(?:\d{1,3}\.){3}\d{1,3}`)
	reSensitiveIPv6   = regexp.MustCompile(`(?i)(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}`)
	reSensitiveHostID = regexp.MustCompile(`(?i)host_[0-9a-f]{8,}`)
)

// sanitizePublicLabel 兜底拦截任何意外混入 IPv4/IPv6 或内部 host_id 的游客端文本。
func sanitizePublicLabel(label, fallback string) string {
	s := strings.TrimSpace(label)
	if s == "" || containsSensitiveIdentifier(s) {
		fb := strings.TrimSpace(fallback)
		if fb != "" && !containsSensitiveIdentifier(fb) {
			return fb
		}
		return "Node"
	}
	return s
}

func containsSensitiveIdentifier(s string) bool {
	if reSensitiveHostID.MatchString(s) || reSensitiveIPv4.MatchString(s) {
		return true
	}
	// IPv6 检测排除纯冒号端口或时间（如 14:42:46）
	if strings.Count(s, ":") >= 2 {
		for _, m := range reSensitiveIPv6.FindAllString(s, -1) {
			if len(m) < 4 && !strings.Contains(m, "::") {
				continue
			}
			// 排除 HH:MM:SS（恰 2 个冒号且全为 2 位十进制数字）
			parts := strings.Split(m, ":")
			if len(parts) == 3 && len(parts[0]) == 2 && len(parts[1]) == 2 && len(parts[2]) == 2 {
				allDec := true
				for _, p := range parts {
					for _, ch := range p {
						if ch < '0' || ch > '9' {
							allDec = false
							break
						}
					}
				}
				if allDec {
					continue
				}
			}
			if strings.Contains(m, "::") || len(parts) >= 4 {
				return true
			}
		}
	}
	return false
}

// safePublicHostAlias 绝不回退为真实主机名 h.Name，彻底杜绝内部资产命名泄露（P0-7）。
func safePublicHostAlias(h model.Host, pubID string) string {
	if alias := strings.TrimSpace(h.Public.PublicAlias); alias != "" && !containsSensitiveIdentifier(alias) {
		// 同时保护配置时误粘贴的 Agent 系统主机名、入口地址和内部编号。
		lower := strings.ToLower(alias)
		exposed := false
		for _, raw := range []string{h.ID, h.Capabilities.Hostname, h.Address, h.Inbound.AdvertiseHost} {
			if value := strings.ToLower(strings.TrimSpace(raw)); value != "" && strings.Contains(lower, value) {
				exposed = true
				break
			}
		}
		if !exposed {
			return alias
		}
	}
	var parts []string
	if strings.TrimSpace(h.Region) != "" {
		parts = append(parts, strings.TrimSpace(h.Region))
	}
	if strings.TrimSpace(h.IATA) != "" {
		parts = append(parts, strings.TrimSpace(h.IATA))
	}
	if len(parts) > 0 {
		return sanitizePublicLabel(strings.Join(parts, " ")+" Node", "Node")
	}
	suffix := pubID
	if len(suffix) > 8 {
		suffix = suffix[len(suffix)-4:]
	}
	return "Node-" + suffix
}

const (
	publicSnapFreshTTL  = 15 * time.Second
	publicSnapIdleAfter = 2 * time.Minute
	publicSnapIdleTTL   = 60 * time.Second
	publicSnapStaleMax  = 5 * time.Minute
)

func (s *Service) markPublicAccess() {
	if s != nil {
		s.lastPublicAccessUnix.Store(time.Now().Unix())
	}
}

func (s *Service) publicRefreshInterval() time.Duration {
	last := s.lastPublicAccessUnix.Load()
	if last <= 0 {
		return publicSnapIdleTTL
	}
	if time.Since(time.Unix(last, 0)) > publicSnapIdleAfter {
		return publicSnapIdleTTL
	}
	return publicSnapFreshTTL
}

type publicRefreshPreload struct {
	gen         uint64
	pubCfg      model.PublicPortalConfig
	cfgHash     string
	hosts       []model.Host
	hostsLoaded bool
	// hm:if network
	globalTraces model.GlobalTraceConfig
	// hm:end
	sampleFP string
	now      time.Time
}

func (s *Service) currentPublicSampleFingerprintWithData(
	pubCfg model.PublicPortalConfig,
	cfgHash string,
	gen uint64,
	now time.Time,
) (string, bool, *publicRefreshPreload) {
	pl := &publicRefreshPreload{
		gen:     gen,
		pubCfg:  pubCfg,
		cfgHash: cfgHash,
		now:     now,
	}
	if !pubCfg.Enabled {
		pl.sampleFP = fmt.Sprintf("off|%d|%s", gen, cfgHash)
		return pl.sampleFP, true, pl
	}
	if s.Metrics == nil {
		return "", false, pl
	}
	var traceGen uint64
	// hm:if network
	if s.Meta != nil {
		traceGen = s.Meta.TraceGen()
	}
	// hm:end
	if (pubCfg.ShowNodesTab || (model.NetworkEnabled() && pubCfg.ShowNetworkTab)) && s.Meta != nil {
		if list, err := s.Meta.ListHosts(); err == nil {
			pl.hosts = list
			pl.hostsLoaded = true
		} else {
			return "", false, pl
		}
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "on|%d|%s|%d|", gen, cfgHash, traceGen)
	nowMs := now.UnixMilli()

	if pubCfg.ShowNodesTab && pl.hostsLoaded {
		vis := make([]model.Host, 0, len(pl.hosts))
		for _, host := range pl.hosts {
			if isPublicHostVisible(host) {
				vis = append(vis, host)
			}
		}
		sort.Slice(vis, func(i, j int) bool { return vis[i].ID < vis[j].ID })
		for _, host := range vis {
			online := s.GW != nil && s.GW.IsOnline(host.ID)
			var ts int64
			var stale bool
			if latest, has := s.Metrics.GetLatestHostMetric(host.ID); has {
				ts = latest.TimestampMs
				stale = !online || (nowMs-ts > 60*1000)
			} else {
				stale = !online
			}
			_, _ = fmt.Fprintf(h, "n:%s=%t,%t,%d;", host.ID, online, stale, ts)
		}
	}

	// hm:if network
	s.writePublicNetworkFingerprint(h, pl)
	// hm:end

	pl.sampleFP = "on|" + hex.EncodeToString(h.Sum(nil)[:16])
	return pl.sampleFP, true, pl
}

// StartPublicProjectionRefresher 启动可取消的后台游客快照预热与周期刷新任务：
// - 有近期游客访问（<=2m）时按 15s 刷新；
// - 超过 2m 无游客访问时自动退避至 60s 降 CPU；
// - 无新样本或门户已关闭时跳过重算。
func (s *Service) StartPublicProjectionRefresher(ctx context.Context) {
	// 启动后立即预热首份快照
	_, _ = s.refreshPublicSnapshot()
	timer := time.NewTimer(s.publicRefreshInterval())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_, _ = s.refreshPublicSnapshotBackground()
			timer.Reset(s.publicRefreshInterval())
		}
	}
}

func (s *Service) refreshPublicSnapshotBackground() (*PublicSnapshot, error) {
	s.projMu.RLock()
	gen := s.projGen.Load()
	prev := s.projSnap
	s.projMu.RUnlock()
	var preload *publicRefreshPreload
	if prev != nil && prev.Gen == gen && time.Since(prev.BuiltAt) < publicSnapStaleMax-10*time.Second && s.Meta != nil {
		var pubCfg model.PublicPortalConfig
		_ = s.Meta.GetSetting("public_portal", &pubCfg)
		fp, canSkip, pl := s.currentPublicSampleFingerprintWithData(pubCfg, publicPortalConfigHash(pubCfg), gen, time.Now().UTC())
		if canSkip && fp != "" && prev.sampleFingerprint == fp {
			return prev, nil
		}
		preload = pl
	}
	return s.refreshPublicSnapshotWithPreload(preload)
}

func (s *Service) triggerAsyncPublicRefresh() {
	if !s.projRefreshRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.projRefreshRunning.Store(false)
		_, _ = s.refreshPublicSnapshot()
	}()
}

func (s *Service) refreshPublicSnapshot() (*PublicSnapshot, error) {
	return s.refreshPublicSnapshotWithPreload(nil)
}

func (s *Service) refreshPublicSnapshotWithPreload(preload *publicRefreshPreload) (*PublicSnapshot, error) {
	return s.projFlight.Do(func() (*PublicSnapshot, error) {
		s.projMu.RLock()
		gen := s.projGen.Load()
		prevSnap := s.projSnap
		s.projMu.RUnlock()

		usePreload := preload
		if usePreload != nil && usePreload.gen != gen {
			usePreload = nil
		}
		proj, idx, fp, err := s.computePublicProjectionWithIndex(gen, usePreload)
		if err != nil {
			return nil, err
		}
		if s.projGen.Load() != gen {
			return nil, ErrStalePublicSnapshot
		}
		if prevSnap != nil && prevSnap.Gen != gen {
			prevSnap = nil
		}
		snap := buildPublicSnapshotWithIndex(proj, idx, fp, gen, prevSnap)
		s.projMu.Lock()
		if s.projGen.Load() != gen {
			s.projMu.Unlock()
			return nil, ErrStalePublicSnapshot
		}
		s.projSnap = snap
		s.projMu.Unlock()
		return snap, nil
	})
}

func buildPublicSnapshotWithIndex(proj *model.PublicProjectionV1, idx *publicProjectionIndex, sampleFP string, gen uint64, prevSnap *PublicSnapshot) *PublicSnapshot {
	if prevSnap != nil && prevSnap.Gen != gen {
		prevSnap = nil
	}
	// hm:if network
	lazyNets := buildPublicNetworkPayloads(proj, prevSnap)
	// hm:end
	summary := &model.PublicSummaryV1{
		Version:     proj.Version,
		Config:      proj.Config,
		GeneratedAt: proj.GeneratedAt,
		Hosts:       proj.Hosts,
		// hm:if network
		NetworkSources: proj.NetworkSources,
		// hm:end
	}
	var prevSummary, prevOvSlim, prevOvFull *PublicEncodedPayload
	if prevSnap != nil {
		prevSummary = &prevSnap.SummaryPayload
		if prevSnap.overviewSlimDone.Load() && len(prevSnap.overviewSlim.Raw) > 0 {
			cp := prevSnap.overviewSlim
			prevOvSlim = &cp
		}
		if prevSnap.overviewFullDone.Load() && len(prevSnap.overviewFull.Raw) > 0 {
			cp := prevSnap.overviewFull
			prevOvFull = &cp
		}
	}
	snap := &PublicSnapshot{
		Gen:            gen,
		BuiltAt:        time.Now(),
		Proj:           proj,
		Summary:        summary,
		SummaryPayload: encodePublicPayloadWithReuse(summary, prevSummary),
		// hm:if network
		lazyNetworksByPubID: lazyNets,
		// hm:end
		sampleFingerprint: sampleFP,
		prevOverviewSlim:  prevOvSlim,
		prevOverviewFull:  prevOvFull,
	}
	if idx != nil {
		snap.publicProjectionIndex = *idx
	}
	return snap
}

// GetPublicSnapshot 返回带 SWR 后台异步刷新的不可变游客预编码快照（G1 强代次一致性）：
// - 新鲜窗口（<15s）：0ms 直出；
// - 陈旧宽限窗口（15s~5m）：0ms 秒返同代次快照并异步刷新，永不阻塞游客；
// - 冷启动或撤销公开后首次访问：仅返回已通过代次校验并成功发布的快照，绝不返回被撤销的旧代次。
func (s *Service) GetPublicSnapshot() (*PublicSnapshot, error) {
	s.markPublicAccess()
	s.projMu.RLock()
	curGen := s.projGen.Load()
	snap := s.projSnap
	s.projMu.RUnlock()

	if snap != nil && snap.Gen == curGen {
		age := time.Since(snap.BuiltAt)
		if age < publicSnapFreshTTL {
			return snap, nil
		}
		if age < publicSnapStaleMax {
			s.triggerAsyncPublicRefresh()
			return snap, nil
		}
	}

	for attempt := 0; attempt < 3; attempt++ {
		rebuilt, err := s.refreshPublicSnapshot()
		if errors.Is(err, ErrStalePublicSnapshot) {
			continue
		}
		if err != nil {
			s.projMu.RLock()
			liveGen := s.projGen.Load()
			liveSnap := s.projSnap
			s.projMu.RUnlock()
			if liveSnap != nil && liveSnap.Gen == liveGen {
				return liveSnap, nil
			}
			return nil, err
		}
		s.projMu.RLock()
		published := s.projSnap
		liveGen := s.projGen.Load()
		s.projMu.RUnlock()
		if published != nil && published.Gen == liveGen {
			return published, nil
		}
		if rebuilt != nil && rebuilt.Gen == liveGen {
			return rebuilt, nil
		}
	}
	return nil, ErrPublicSnapshotNotReady
}

// GetPublicProjection 返回严格白名单脱敏且经当前代次核验的 PublicProjectionV1（移除旁路回退，G1）。
func (s *Service) GetPublicProjection() (*model.PublicProjectionV1, error) {
	snap, err := s.GetPublicSnapshot()
	if err != nil {
		return nil, err
	}
	if snap == nil || snap.Proj == nil {
		return nil, ErrPublicSnapshotNotReady
	}
	return snap.Proj, nil
}

func (s *Service) computePublicProjectionWithIndex(gen uint64, preload *publicRefreshPreload) (*model.PublicProjectionV1, *publicProjectionIndex, string, error) {
	var (
		pubCfg      model.PublicPortalConfig
		cfgHash     string
		now         time.Time
		hosts       []model.Host
		hostsLoaded bool
		sampleFP    string
	)
	if preload != nil && preload.gen == gen {
		pubCfg = preload.pubCfg
		cfgHash = preload.cfgHash
		now = preload.now
		hosts = preload.hosts
		hostsLoaded = preload.hostsLoaded
		sampleFP = preload.sampleFP
	} else {
		_ = s.Meta.GetSetting("public_portal", &pubCfg)
		cfgHash = publicPortalConfigHash(pubCfg)
		now = time.Now().UTC()
		if pubCfg.Enabled {
			sampleFP, _, preload = s.currentPublicSampleFingerprintWithData(pubCfg, cfgHash, gen, now)
			hosts = preload.hosts
			hostsLoaded = preload.hostsLoaded
		} else {
			sampleFP = fmt.Sprintf("off|%d|%s", gen, cfgHash)
		}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	idx := &publicProjectionIndex{
		pubCfgHash: cfgHash,
		// hm:if network
		allowedSourcePubIDs: make(map[string]struct{}),
		seriesTargets:       make(map[string][]model.NetProbeTarget),
		// hm:end
	}

	proj := &model.PublicProjectionV1{
		Version: 1,
		Config: model.PublicPortalSettingsDTO{
			Enabled:      pubCfg.Enabled,
			SiteTitle:    pubCfg.SiteTitle,
			Subtitle:     pubCfg.Subtitle,
			Announcement: pubCfg.Announcement,
			DefaultTheme: pubCfg.DefaultTheme,
			ShowNodesTab: pubCfg.ShowNodesTab,
			// hm:if network
			ShowNetworkTab:      pubCfg.ShowNetworkTab,
			ShowCompareInPublic: pubCfg.ShowCompareInPublic,
			ShowMeshInPublic:    pubCfg.ShowMeshInPublic,
			ShowChinaTraces:     pubCfg.ShowChinaTraces,
			ShowGlobalTraces:    pubCfg.ShowGlobalTraces,
			ShowNetworkAlerts:   pubCfg.EffectiveShowNetworkAlerts(),
			// hm:end
			ProjectionVersion: pubCfg.ProjectionVersion,
		},
		GeneratedAt: now,
		Hosts:       []model.PublicHostDTO{},
	}
	if !pubCfg.Enabled {
		return proj, idx, sampleFP, nil
	}

	if !hostsLoaded && (pubCfg.ShowNodesTab || (model.NetworkEnabled() && pubCfg.ShowNetworkTab)) {
		hosts, _ = s.Meta.ListHosts()
	}

	// 节点 Tab：关闭时直接不产出数据；有界 8 并发计算指标与账单（共享 billingFlight 防惊群）
	if pubCfg.ShowNodesTab {
		visHosts := make([]model.Host, 0, len(hosts))
		for _, h := range hosts {
			if isPublicHostVisible(h) {
				visHosts = append(visHosts, h)
			}
		}
		if len(visHosts) > 0 {
			cards := make([]model.PublicHostDTO, len(visHosts))
			runBounded(len(visHosts), 8, func(i int) {
				h := visHosts[i]
				pubID := publicHostID(h.ID)
				online := s.GW != nil && s.GW.IsOnline(h.ID)
				card := model.PublicHostDTO{
					PublicID:    pubID,
					Alias:       safePublicHostAlias(h, pubID),
					Region:      h.Region,
					IATA:        h.IATA,
					CountryCode: h.CountryCode,
					GroupLabel:  h.GroupLabel,
					Lat:         h.Lat,
					Lon:         h.Lon,
					Online:      online,
				}
				if h.LastHeartbeatAt != nil {
					card.LastSeenMs = h.LastHeartbeatAt.UnixMilli()
				}
				if s.Metrics != nil {
					if latest, ok := s.Metrics.GetLatestHostMetric(h.ID); ok {
						if latest.TimestampMs > card.LastSeenMs {
							card.LastSeenMs = latest.TimestampMs
						}
						card.Stale = !online || (now.UnixMilli()-latest.TimestampMs > 60*1000)
						if h.Public.ShowSystem {
							card.HealthScore = round2(latest.HealthScore)
							card.CPUPct = round2(latest.CPUUsedPct)
							card.MemPct = round2(latest.MemUsedPct)
							card.MemTotal = latest.MemTotalBytes
							card.DiskAvail = latest.DiskAvailBytes
							card.UptimeSec = latest.UptimeSec
						}
						if h.Public.ShowBandwidth {
							card.RxBps = latest.NetRxBps
							card.TxBps = latest.NetTxBps
						}
					} else {
						card.Stale = !online
					}
					if h.Public.ShowBilling {
						b := s.computeBillingSummarySingleflight(h, now)
						card.Billing = &model.PublicBillingDTO{
							Cycle:         b.Cycle,
							PeriodStartMs: b.PeriodStartMs,
							PeriodEndMs:   b.PeriodEndMs,
							TxBytes:       b.TxBytes,
							RxBytes:       b.RxBytes,
							TotalBytes:    b.TotalBytes,
							BilledBytes:   b.BilledBytes,
							QuotaBytes:    b.QuotaBytes,
							QuotaUsedPct:  b.QuotaUsedPct,
							TxP95Mbps:     b.TxP95Mbps,
							RxP95Mbps:     b.RxP95Mbps,
							BilledP95Mbps: b.BilledP95Mbps,
							CoverageRatio: b.CoverageRatio,
							CoveragePct:   b.CoveragePct,
						}
					}
				}
				cards[i] = card
			})
			proj.Hosts = cards
		}
	}

	// hm:if network
	s.projectPublicNetwork(proj, idx, pubCfg, hosts, preload.globalTraces)
	// hm:end

	return proj, idx, sampleFP, nil
}
