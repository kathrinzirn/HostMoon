package domain

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

const (
	// FiberRoundTripKMPerMS 为单模石英光纤理论往返光速（km/ms，n ≈ 1.468）。
	FiberRoundTripKMPerMS = 102.0

	// linkLiveWindowMs 默认高频实时窗 3 分钟；慢轮单轮回退至 5 分钟。
	linkLiveWindowMs         int64 = 3 * 60 * 1000
	linkLiveFallbackWindowMs int64 = 5 * 60 * 1000
	// linkRecentCaptureMs 同趟扫描保留近 16 分钟轮次（支撑 prev3m 迟滞 + 10m recovering 回看，含 1m 余量）。
	linkRecentCaptureMs int64 = 16 * 60 * 1000
	// linkRawRTTCaptureMs 仅近 6 分钟保留逐包原始 RTT，用于精确计算 3m/5m/prev3m 的 P50/P95/MAD。
	linkRawRTTCaptureMs int64 = 6 * 60 * 1000
	// linkStaleCutoffMs 超过 5 分钟无新样本视为陈旧 unknown。
	linkStaleCutoffMs int64 = 5 * 60 * 1000
	// linkBaselineWindowMs 稳健基线默认读取近 24 小时 5m rollup 桶。
	linkBaselineWindowMs int64 = 24 * 60 * 60 * 1000
	// linkLossMinSentFor3m 3m 发包数 < 80 时，丢包判据辅扩至 5m 窗（展示值 live.loss_pct 仍为真实 3m）。
	linkLossMinSentFor3m = 80
	// wilsonZ95 95% 单侧置信下界 z 值。
	wilsonZ95 = 1.645

	incidentMergeGapDelayMs int64 = 8 * 60 * 1000
	incidentMergeGapLossyMs int64 = 15 * 60 * 1000
	incidentMinDurationMs   int64 = 3 * 60 * 1000
	incidentMaxSpans              = 20

	linkBaselineCacheTTL  = 5 * time.Minute
	traceWaypointCacheTTL = 5 * time.Minute
	maxHealthCacheHosts   = 256
)

// linkBaseline 保存单条链路经两阶段 Q25 单侧去污染后的稳健基线参数与慢性丢包/长期不可达画像。
type linkBaseline struct {
	Source             string  // rollup_24h | window_fallback | insufficient
	P50Ms              float64 // 去污染桶 P50 中位数
	MADMs              float64 // 去污染桶 P50 MAD
	JitterMs           float64 // 去污染桶轮内 stddev 中位数
	LossPct            float64 // 去污染桶丢包率中位数
	LossP75Pct         float64 // 去污染桶丢包率 P75（防晚高峰日常波动误报）
	ChronicLossFrac    float64 // 去污染 5m 桶中 loss >= 3% 的占比 [0, 1]
	ChronicUnreachable bool    // 近 24h 长期不可达（有效发包桶 >= 6 且有效延迟桶为 0 或总丢包率 >= 98%）
	TotalBucketCount   int     // 排除 icmp_unavailable 后的总有效发包 5m 桶数（含 100% timeout 桶）
	TotalLossPct       float64 // 排除 icmp_unavailable 后的累计丢包率 [0, 100]
	SigmaEffMs         float64 // 有效尺度下限：max(1.4826*MAD, jitter, 0.03*p50, 3.0)
	BucketCount        int     // 可达且 loss < 50% 的历史 5m 桶数
}

// linkPathInfo 描述物理路径折线距离与直连距离。
type linkPathInfo struct {
	Valid            bool
	PathDistanceKM   float64
	DirectDistanceKM float64
}

// linkRoundSample 为实时健康评估使用的单轮轻量样本。
type linkRoundSample struct {
	TimestampMs  int64
	SentCount    int
	SuccessCount int
	StatusCode   string
	P50Ms        float64
	P95Ms        float64
	StdDevMs     float64
	Rounds       int       // 原始样本为 1；rollup 桶可 >1
	RawRTTs      []float64 // 仅成功单包 RTT（>=0），可选
}

type windowSummary struct {
	rounds  int
	sent    int
	ok      int
	lost    int
	lossPct float64
	lossLB  float64
	p50     float64
	p95     float64
	jitter  float64 // 1.4826 * MAD
}

type lossEvalStats struct {
	sent        int
	lost        int
	lossPct     float64
	lossLB      float64
	badRounds   int
	totalRounds int // 参与丢包统计的总有效轮次数（用于慢轮节点自适应钳制 minBadRounds）
	primaryLost int // 主窗（3m）内的真实丢包数，避免 3m 已全零丢包时被 4~5m 前历史丢包误触发 enter
}

type cachedLinkBaseline struct {
	baseline linkBaseline
	buckets  []storage.NetRollup5mBucket
}

type cachedHostBaselines struct {
	byKey    map[linkKey]cachedLinkBaseline
	cachedAt time.Time
	nowMs    int64
}

type cachedTraceSummary struct {
	public      publicChinaTraceSummary
	RouteLabel  string
	RoutePath   string
	RouteDetail string
	RouteTier   string
	HopCount    int
	Waypoints   []geo.TraceWaypoint // 已剥离原始 Hops，零 IP/hostname
	CollectedAt time.Time
}

type cachedHostTraces struct {
	byKey    map[string]cachedTraceSummary
	metaGen  uint64
	epoch    uint64
	hostGen  uint64
	srcLat   float64
	srcLon   float64
	cachedAt time.Time
}

// healthGroupMember 描述参与四层共因聚合的单条链路摘要。
type healthGroupMember struct {
	MemberID      string // 管理端 target_id；游客端 public_target_id (ptgt_*)
	Label         string // 可读名称（游客端必须已脱敏）
	IsChinaISP    bool
	Family        string // ipv4 | ipv6
	Protocol      model.ProbeProtocol
	ISP           string // 电信 | 联通 | 移动 | 教育网
	IATA          string // PEK | SHA | CAN | ...
	Region        string // APAC | NA | EU | CN | ...
	RouteLabel    string // 如 CUP-9929 | CTG-GIA | CMIN2
	RouteTier     string // premium | direct | transit | normal
	State         model.LinkHealthState
	LiveP50Ms     float64
	BaselineP50Ms float64
	Ratio         float64
	JitterMs      float64
	LossPct       float64
	StartedAtMs   *int64
	RecoveredAtMs *int64
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10) / 10
}

// computeExpectedRTTMs 根据物理路径距离（km）计算现实直连预期 RTT（含 6ms 短距地板与 1.35× 陆海缆迂回系数）。
func computeExpectedRTTMs(pathKM float64) (fiberMs, expectedMs float64) {
	if math.IsNaN(pathKM) || math.IsInf(pathKM, 0) || pathKM < 0 {
		pathKM = 0
	}
	fiberMs = pathKM / FiberRoundTripKMPerMS
	expectedMs = math.Max(6.0, 6.0+1.35*fiberMs)
	return fiberMs, expectedMs
}

// computeLinkPathInfo 计算起终点沿脱敏途经点折线的累计大圆距离与直连大圆距离。
func computeLinkPathInfo(srcLat, srcLon, dstLat, dstLon float64, waypoints []geo.TraceWaypoint) linkPathInfo {
	pathKM, directKM, ok := geo.ComputePathDistanceKM(srcLat, srcLon, dstLat, dstLon, waypoints)
	if !ok {
		return linkPathInfo{}
	}
	return linkPathInfo{
		Valid:            true,
		PathDistanceKM:   pathKM,
		DirectDistanceKM: directKM,
	}
}

// wilsonLowerPct 计算丢包率的单侧 Wilson 置信下界（百分比 0~100）。
func wilsonLowerPct(lost, sent int, z float64) float64 {
	if sent <= 0 || lost <= 0 {
		return 0
	}
	if lost > sent {
		lost = sent
	}
	p := float64(lost) / float64(sent)
	n := float64(sent)
	z2 := z * z
	denom := 1.0 + z2/n
	center := p + z2/(2.0*n)
	half := z * math.Sqrt((p*(1.0-p)+z2/(4.0*n))/n)
	lb := (center - half) / denom
	if lb <= 0 {
		return 0
	}
	if lb > 1 {
		lb = 1
	}
	return lb * 100.0
}

// IsPremiumThreeISPLink 判断探测链路是否属于「中国三网（电信/联通/移动，严格排除教育网）高级/直连线路（premium/direct）」。
func IsPremiumThreeISPLink(category, region, isp, routeTier string) bool {
	cat := strings.ToLower(strings.TrimSpace(category))
	if cat == "mesh" {
		return false
	}
	ispNorm := strings.TrimSpace(isp)
	if ispNorm != "电信" && ispNorm != "联通" && ispNorm != "移动" {
		return false
	}
	reg := strings.ToUpper(strings.TrimSpace(region))
	if cat != "china_isp" && reg != "CN" {
		return false
	}
	tier := strings.ToLower(strings.TrimSpace(routeTier))
	return tier == "premium" || tier == "direct"
}

// applyScopeSuppression 在开启「仅关注三网高级线路」且链路不在关注范围内时，
// 保留真实物理流态 flow_state 及全部延迟/基线/stretch 指标，将告警 state 压制为 healthy（原 unknown 保持 unknown）。
func applyScopeSuppression(h *model.NetLinkHealthDTO) {
	if h == nil {
		return
	}
	if h.FlowState == "" {
		h.FlowState = h.State
	}
	if h.State != model.LinkHealthUnknown {
		h.State = model.LinkHealthHealthy
	}
	h.Reasons = nil
	h.StartedAtMs = nil
	h.RecoveredAtMs = nil
	h.Suppressed = true
	h.SuppressReason = "scope_filtered"
}

// isChronicLossBaseline 判断链路是否属于常年高丢包/晚高峰慢性拥塞线路。
// 要求中位基线丢包非零（>=1.2% 或 >=2.5%），避免平时 0% 丢包的干净线路在突发数小时丢包后被误判为慢性高丢包。
func isChronicLossBaseline(base linkBaseline) bool {
	if base.Source == "" || base.Source == "insufficient" {
		return false
	}
	baseLoss := math.Max(0, base.LossPct)
	if baseLoss >= 2.5 {
		return true
	}
	if baseLoss >= 1.2 && (base.ChronicLossFrac >= 0.30 || base.LossP75Pct >= 5.0) {
		return true
	}
	if base.Source == "rollup_24h" && base.ChronicLossFrac >= 0.45 && baseLoss >= 0.8 {
		return true
	}
	return false
}

type anomalySensitivityProfile struct {
	level model.AnomalySensitivity

	// 中断 / 连续超时门控
	outageTailTO     int
	outageLossTailTO int
	outageLossEnter  float64
	outageLossHold   float64
	lossyTailTO      int

	// 轮次与近端确认
	minBadRounds             int
	requireTail2LossOnDegElv bool
	critFrac                 float64
	degFrac                  float64

	// 干净线路丢包阈值（enter）
	lossyRaw, lossyLB, lossyBaseAdd, lossyLBBaseAdd float64
	lossyMinLost                                    int
	degRaw, degLB, degBaseAdd, degLBBaseAdd         float64
	degMinLost                                      int
	elvRaw, elvLB, elvBaseAdd, elvLBBaseAdd         float64
	elvMinLost                                      int
	elvDeltaRaw, elvDeltaMin                        float64
	mixCritLB, mixCritLBBaseAdd                     float64

	// 干净线路丢包阈值（hold）
	hLossyRaw, hLossyLB, hLossyBaseAdd, hLossyLBBaseAdd float64
	hLossyMinLost                                       int
	hDegRaw, hDegLB, hDegBaseAdd, hDegLBBaseAdd         float64
	hDegMinLost                                         int
	hElvRaw, hElvLB, hElvBaseAdd, hElvLBBaseAdd         float64
	hElvMinLost                                         int
	hMixCritLB, hMixCritLBBaseAdd                       float64

	// 慢性丢包线路增量缩放
	chronicScale      float64
	chronicMinLostAdd int

	// 延迟阈值（enter / hold / tail2）
	elvRatio, elvDelta, elvZ, elvShortRatio, elvShortDelta           float64
	hElvRatio, hElvDelta, hElvZ, hElvShortRatio, hElvShortDelta      float64
	hRoundShortRatio, hRoundShortDelta                               float64
	tail2Ratio, tail2Delta, tail2Z, tail2ShortRatio, tail2ShortDelta float64

	degRatio, degDelta, degZ, degShortRatio, degShortDelta      float64
	hDegRatio, hDegDelta, hDegZ, hDegShortRatio, hDegShortDelta float64

	critRatio, critDelta, critZ, critShortRatio, critShortDelta                   float64
	hCritRatio, hCritDelta, hCritZ, hCritShortRatio, hCritShortDelta              float64
	mixRatio, mixDelta, mixZ, mixJitter                                           float64
	hMixRatio, hMixDelta, hMixZ                                                   float64
	jitCritP95Ratio, hJitCritP95Ratio, jitCritP95Delta, jitCritJit, jitCritJRatio float64

	// 抖动阈值
	jitDeg, jitDegDelta, jitDegRatio, jitDegP95Delta    float64
	hJitDeg, hJitDegDelta, hJitDegRatio                 float64
	jitElvP95Ratio, jitElvP95Delta, jitElv, jitElvRatio float64

	// 无基线绕行兜底与异常区段最短时长
	stretchTh             float64
	stretchMinP50Ms       float64
	incidentMinDurationMs int64
}

func resolveAnomalySensitivityProfile(sens model.AnomalySensitivity) anomalySensitivityProfile {
	switch sens {
	case model.AnomalySensitivityHigh:
		// 高灵敏：100% 沿用原现行阈值与行为
		return anomalySensitivityProfile{
			level:            model.AnomalySensitivityHigh,
			outageTailTO:     3,
			outageLossTailTO: 2,
			outageLossEnter:  80.0,
			outageLossHold:   65.0,
			lossyTailTO:      2,

			minBadRounds:             2,
			requireTail2LossOnDegElv: false,
			critFrac:                 0.45,
			degFrac:                  0.30,

			lossyRaw: 10.0, lossyLB: 6.5, lossyBaseAdd: 8.0, lossyLBBaseAdd: 8.0, lossyMinLost: 4,
			degRaw: 5.5, degLB: 3.6, degBaseAdd: 5.0, degLBBaseAdd: 4.5, degMinLost: 3,
			elvRaw: 2.5, elvLB: 1.4, elvBaseAdd: 2.5, elvLBBaseAdd: 1.8, elvMinLost: 2,
			elvDeltaRaw: 3.5, elvDeltaMin: 1.5,
			mixCritLB: 6.0, mixCritLBBaseAdd: 6.0,

			hLossyRaw: 7.0, hLossyLB: 4.2, hLossyBaseAdd: 5.5, hLossyLBBaseAdd: 5.5, hLossyMinLost: 3,
			hDegRaw: 3.8, hDegLB: 2.2, hDegBaseAdd: 3.2, hDegLBBaseAdd: 2.8, hDegMinLost: 2,
			hElvRaw: 1.6, hElvLB: 0.8, hElvBaseAdd: 1.6, hElvLBBaseAdd: 1.0, hElvMinLost: 2,
			hMixCritLB: 4.5, hMixCritLBBaseAdd: 4.5,

			chronicScale: 1.0, chronicMinLostAdd: 0,

			elvRatio: 1.22, elvDelta: 12.0, elvZ: 3.5, elvShortRatio: 1.50, elvShortDelta: 8.0,
			hElvRatio: 1.16, hElvDelta: 9.0, hElvZ: 3.0, hElvShortRatio: 1.35, hElvShortDelta: 6.0,
			hRoundShortRatio: 1.32, hRoundShortDelta: 6.5,
			tail2Ratio: 1.18, tail2Delta: 10.0, tail2Z: 3.0, tail2ShortRatio: 1.40, tail2ShortDelta: 7.0,

			degRatio: 1.45, degDelta: 25.0, degZ: 5.0, degShortRatio: 2.0, degShortDelta: 15.0,
			hDegRatio: 1.32, hDegDelta: 20.0, hDegZ: 4.0, hDegShortRatio: 1.75, hDegShortDelta: 12.0,

			critRatio: 2.0, critDelta: 50.0, critZ: 8.0, critShortRatio: 3.0, critShortDelta: 25.0,
			hCritRatio: 1.72, hCritDelta: 40.0, hCritZ: 6.5, hCritShortRatio: 2.6, hCritShortDelta: 20.0,
			mixRatio: 1.65, mixDelta: 40.0, mixZ: 6.0, mixJitter: 35.0,
			hMixRatio: 1.48, hMixDelta: 32.0, hMixZ: 5.0,
			jitCritP95Ratio: 2.5, hJitCritP95Ratio: 2.1, jitCritP95Delta: 100.0, jitCritJit: 55.0, jitCritJRatio: 4.5,

			jitDeg: 25.0, jitDegDelta: 20.0, jitDegRatio: 3.5, jitDegP95Delta: 40.0,
			hJitDeg: 20.0, hJitDegDelta: 15.0, hJitDegRatio: 2.8,
			jitElvP95Ratio: 1.5, jitElvP95Delta: 25.0, jitElv: 15.0, jitElvRatio: 2.5,

			stretchTh: 2.8, stretchMinP50Ms: 60.0,
			incidentMinDurationMs: incidentMinDurationMs, // 3m
		}
	case model.AnomalySensitivityLow:
		// 低灵敏（稳健）：仅对显著且持续的劣化、高丢包或明确中断触发
		return anomalySensitivityProfile{
			level:            model.AnomalySensitivityLow,
			outageTailTO:     5,
			outageLossTailTO: 4,
			outageLossEnter:  90.0,
			outageLossHold:   75.0,
			lossyTailTO:      4,

			minBadRounds:             4,
			requireTail2LossOnDegElv: true,
			critFrac:                 0.65,
			degFrac:                  0.50,

			lossyRaw: 22.0, lossyLB: 15.0, lossyBaseAdd: 18.0, lossyLBBaseAdd: 18.0, lossyMinLost: 8,
			degRaw: 13.0, degLB: 9.0, degBaseAdd: 11.5, degLBBaseAdd: 10.0, degMinLost: 6,
			elvRaw: 7.5, elvLB: 4.5, elvBaseAdd: 6.5, elvLBBaseAdd: 5.0, elvMinLost: 4,
			elvDeltaRaw: 9.0, elvDeltaMin: 4.0,
			mixCritLB: 13.5, mixCritLBBaseAdd: 13.5,

			hLossyRaw: 15.0, hLossyLB: 10.0, hLossyBaseAdd: 12.5, hLossyLBBaseAdd: 12.5, hLossyMinLost: 6,
			hDegRaw: 9.0, hDegLB: 6.0, hDegBaseAdd: 7.8, hDegLBBaseAdd: 6.8, hDegMinLost: 4,
			hElvRaw: 4.8, hElvLB: 2.8, hElvBaseAdd: 4.0, hElvLBBaseAdd: 3.0, hElvMinLost: 3,
			hMixCritLB: 9.8, hMixCritLBBaseAdd: 9.8,

			chronicScale: 1.65, chronicMinLostAdd: 2,

			elvRatio: 1.50, elvDelta: 30.0, elvZ: 5.5, elvShortRatio: 2.00, elvShortDelta: 18.0,
			hElvRatio: 1.34, hElvDelta: 21.0, hElvZ: 4.4, hElvShortRatio: 1.68, hElvShortDelta: 13.0,
			hRoundShortRatio: 1.65, hRoundShortDelta: 13.0,
			tail2Ratio: 1.40, tail2Delta: 24.0, tail2Z: 4.6, tail2ShortRatio: 1.80, tail2ShortDelta: 14.0,

			degRatio: 1.90, degDelta: 55.0, degZ: 7.5, degShortRatio: 2.70, degShortDelta: 30.0,
			hDegRatio: 1.64, hDegDelta: 40.0, hDegZ: 6.0, hDegShortRatio: 2.25, hDegShortDelta: 22.0,

			critRatio: 2.80, critDelta: 95.0, critZ: 11.0, critShortRatio: 4.00, critShortDelta: 45.0,
			hCritRatio: 2.28, hCritDelta: 72.0, hCritZ: 8.8, hCritShortRatio: 3.35, hCritShortDelta: 34.0,
			mixRatio: 2.20, mixDelta: 75.0, mixZ: 8.5, mixJitter: 60.0,
			hMixRatio: 1.88, hMixDelta: 56.0, hMixZ: 6.8,
			jitCritP95Ratio: 3.6, hJitCritP95Ratio: 3.0, jitCritP95Delta: 170.0, jitCritJit: 90.0, jitCritJRatio: 6.0,

			jitDeg: 50.0, jitDegDelta: 40.0, jitDegRatio: 5.0, jitDegP95Delta: 75.0,
			hJitDeg: 38.0, hJitDegDelta: 30.0, hJitDegRatio: 4.0,
			jitElvP95Ratio: 2.0, jitElvP95Delta: 50.0, jitElv: 32.0, jitElvRatio: 3.8,

			stretchTh: 3.8, stretchMinP50Ms: 100.0,
			incidentMinDurationMs: 6 * 60 * 1000, // 6m
		}
	default:
		// 中档（默认推荐）：过滤短暂间歇超时与滑窗恢复拖尾误报，兼顾真实故障检出速度
		return anomalySensitivityProfile{
			level:            model.AnomalySensitivityMedium,
			outageTailTO:     4,
			outageLossTailTO: 3,
			outageLossEnter:  85.0,
			outageLossHold:   70.0,
			lossyTailTO:      3,

			minBadRounds:             3,
			requireTail2LossOnDegElv: true,
			critFrac:                 0.55,
			degFrac:                  0.40,

			lossyRaw: 15.0, lossyLB: 10.0, lossyBaseAdd: 12.0, lossyLBBaseAdd: 12.0, lossyMinLost: 6,
			degRaw: 8.5, degLB: 5.8, degBaseAdd: 7.5, degLBBaseAdd: 6.8, degMinLost: 4,
			elvRaw: 4.5, elvLB: 2.6, elvBaseAdd: 4.0, elvLBBaseAdd: 3.0, elvMinLost: 3,
			elvDeltaRaw: 5.5, elvDeltaMin: 2.5,
			mixCritLB: 9.0, mixCritLBBaseAdd: 9.0,

			hLossyRaw: 10.5, hLossyLB: 6.5, hLossyBaseAdd: 8.5, hLossyLBBaseAdd: 8.5, hLossyMinLost: 4,
			hDegRaw: 5.8, hDegLB: 3.8, hDegBaseAdd: 5.0, hDegLBBaseAdd: 4.4, hDegMinLost: 3,
			hElvRaw: 2.8, hElvLB: 1.5, hElvBaseAdd: 2.5, hElvLBBaseAdd: 1.8, hElvMinLost: 2,
			hMixCritLB: 6.8, hMixCritLBBaseAdd: 6.8,

			chronicScale: 1.30, chronicMinLostAdd: 1,

			elvRatio: 1.35, elvDelta: 20.0, elvZ: 4.5, elvShortRatio: 1.70, elvShortDelta: 12.0,
			hElvRatio: 1.24, hElvDelta: 14.0, hElvZ: 3.6, hElvShortRatio: 1.48, hElvShortDelta: 9.0,
			hRoundShortRatio: 1.45, hRoundShortDelta: 9.0,
			tail2Ratio: 1.28, tail2Delta: 16.0, tail2Z: 3.8, tail2ShortRatio: 1.55, tail2ShortDelta: 10.0,

			degRatio: 1.65, degDelta: 38.0, degZ: 6.0, degShortRatio: 2.30, degShortDelta: 22.0,
			hDegRatio: 1.46, hDegDelta: 28.0, hDegZ: 4.8, hDegShortRatio: 1.95, hDegShortDelta: 16.0,

			critRatio: 2.35, critDelta: 70.0, critZ: 9.5, critShortRatio: 3.50, critShortDelta: 35.0,
			hCritRatio: 1.95, hCritDelta: 54.0, hCritZ: 7.6, hCritShortRatio: 2.95, hCritShortDelta: 26.0,
			mixRatio: 1.90, mixDelta: 55.0, mixZ: 7.2, mixJitter: 45.0,
			hMixRatio: 1.65, hMixDelta: 42.0, hMixZ: 5.8,
			jitCritP95Ratio: 3.0, hJitCritP95Ratio: 2.5, jitCritP95Delta: 130.0, jitCritJit: 70.0, jitCritJRatio: 5.2,

			jitDeg: 35.0, jitDegDelta: 28.0, jitDegRatio: 4.2, jitDegP95Delta: 55.0,
			hJitDeg: 27.0, hJitDegDelta: 21.0, hJitDegRatio: 3.4,
			jitElvP95Ratio: 1.7, jitElvP95Delta: 35.0, jitElv: 22.0, jitElvRatio: 3.0,

			stretchTh: 3.2, stretchMinP50Ms: 80.0,
			incidentMinDurationMs: 4 * 60 * 1000, // 4m
		}
	}
}

func effectiveMinBadRounds(target, totalRounds int) int {
	if target < 2 {
		target = 2
	}
	if totalRounds <= 2 {
		return 2
	}
	if target > totalRounds {
		return totalRounds
	}
	return target
}

type lossThresholdSet struct {
	lossyRaw      float64
	lossyLB       float64
	lossyMinLost  int
	degRaw        float64
	degLB         float64
	degMinLost    int
	elvRaw        float64
	elvLB         float64
	elvMinLost    int
	mixCritLB     float64
	useP75Floor   bool
	p75ElvFloor   float64
	p75DegFloor   float64
	p75LossyFloor float64
	checkElvDelta bool
	elvDeltaRaw   float64
	elvDeltaMin   float64
}

func resolveLossThresholdsWithProfile(base linkBaseline, hold bool, burstMode bool, p anomalySensitivityProfile) lossThresholdSet {
	if !burstMode {
		// 真实物理链路流态（flow_state）：按绝对丢包率与 95% Wilson 下界计算，不受慢性基线与告警灵敏度抑制。
		if hold {
			return lossThresholdSet{
				lossyRaw: 7.0, lossyLB: 4.2, lossyMinLost: 3,
				degRaw: 3.8, degLB: 2.2, degMinLost: 2,
				elvRaw: 1.6, elvLB: 0.8, elvMinLost: 2,
				mixCritLB: 6.0,
			}
		}
		return lossThresholdSet{
			lossyRaw: 10.0, lossyLB: 6.0, lossyMinLost: 4,
			degRaw: 5.5, degLB: 3.6, degMinLost: 3,
			elvRaw: 2.5, elvLB: 1.4, elvMinLost: 2,
			mixCritLB: 6.0,
		}
	}

	if isChronicLossBaseline(base) {
		baseLoss := math.Max(0, base.LossPct)
		sc := p.chronicScale
		if sc <= 0 {
			sc = 1.0
		}
		addLost := p.chronicMinLostAdd
		var p75Eff float64
		if base.LossP75Pct > 0 {
			// 对 p75 做单侧封顶，保留晚高峰日常波动保护同时防止长时真突发反噬基线。
			p75Cap := math.Max(baseLoss*1.6+4.0, baseLoss+10.0)
			p75Eff = math.Min(math.Max(baseLoss, base.LossP75Pct), p75Cap)
		}
		if hold {
			elvLB := math.Min(math.Max(baseLoss+4.5*sc, baseLoss*(1.0+0.40*sc)+3.0*sc), baseLoss+18.0*sc)
			degLB := math.Min(math.Max(baseLoss+7.5*sc, baseLoss*(1.0+0.52*sc)+4.5*sc), baseLoss+21.0*sc)
			lossyLB := math.Max(14.0*sc, math.Min(math.Max(baseLoss+11.5*sc, baseLoss*(1.0+0.62*sc)+6.0*sc), baseLoss+24.0*sc))
			return lossThresholdSet{
				lossyRaw:      math.Max(lossyLB, baseLoss+14.0*sc),
				lossyLB:       lossyLB,
				lossyMinLost:  4 + addLost,
				degRaw:        math.Max(degLB, baseLoss+9.0*sc),
				degLB:         degLB,
				degMinLost:    3 + addLost,
				elvRaw:        math.Max(elvLB, baseLoss+5.0*sc),
				elvLB:         elvLB,
				elvMinLost:    3 + addLost,
				mixCritLB:     degLB,
				useP75Floor:   p75Eff > 0,
				p75ElvFloor:   p75Eff + 1.8*sc,
				p75DegFloor:   p75Eff + 3.0*sc,
				p75LossyFloor: p75Eff + 4.0*sc,
			}
		}
		elvLB := math.Min(math.Max(baseLoss+6.0*sc, baseLoss*(1.0+0.55*sc)+4.0*sc), baseLoss+22.0*sc)
		degLB := math.Min(math.Max(baseLoss+10.0*sc, baseLoss*(1.0+0.70*sc)+6.0*sc), baseLoss+25.0*sc)
		lossyLB := math.Max(18.0*sc, math.Min(math.Max(baseLoss+15.0*sc, baseLoss*(1.0+0.80*sc)+8.0*sc), baseLoss+28.0*sc))
		return lossThresholdSet{
			lossyRaw:      math.Max(lossyLB, baseLoss+18.0*sc),
			lossyLB:       lossyLB,
			lossyMinLost:  4 + addLost,
			degRaw:        math.Max(degLB, baseLoss+12.0*sc),
			degLB:         degLB,
			degMinLost:    3 + addLost,
			elvRaw:        math.Max(elvLB, baseLoss+7.0*sc),
			elvLB:         elvLB,
			elvMinLost:    3 + addLost,
			mixCritLB:     degLB,
			useP75Floor:   p75Eff > 0,
			p75ElvFloor:   p75Eff + 3.0*sc,
			p75DegFloor:   p75Eff + 4.5*sc,
			p75LossyFloor: p75Eff + 6.0*sc,
		}
	}

	// 平时干净的线路（baseLoss < 2.5% 且非晚高峰慢性拥塞）：按灵敏度档位扣除基线丢包判定突发丢包。
	baseLoss := 0.0
	if base.Source != "" && base.Source != "insufficient" {
		baseLoss = math.Max(0, base.LossPct)
	}
	if hold {
		return lossThresholdSet{
			lossyRaw:     math.Max(p.hLossyRaw, baseLoss+p.hLossyBaseAdd),
			lossyLB:      math.Max(p.hLossyLB, baseLoss+p.hLossyLBBaseAdd),
			lossyMinLost: p.hLossyMinLost,
			degRaw:       math.Max(p.hDegRaw, baseLoss+p.hDegBaseAdd),
			degLB:        math.Max(p.hDegLB, baseLoss+p.hDegLBBaseAdd),
			degMinLost:   p.hDegMinLost,
			elvRaw:       math.Max(p.hElvRaw, baseLoss+p.hElvBaseAdd),
			elvLB:        math.Max(p.hElvLB, baseLoss+p.hElvLBBaseAdd),
			elvMinLost:   p.hElvMinLost,
			mixCritLB:    math.Max(p.hMixCritLB, baseLoss+p.hMixCritLBBaseAdd),
		}
	}
	return lossThresholdSet{
		lossyRaw:      math.Max(p.lossyRaw, baseLoss+p.lossyBaseAdd),
		lossyLB:       math.Max(p.lossyLB, baseLoss+p.lossyLBBaseAdd),
		lossyMinLost:  p.lossyMinLost,
		degRaw:        math.Max(p.degRaw, baseLoss+p.degBaseAdd),
		degLB:         math.Max(p.degLB, baseLoss+p.degLBBaseAdd),
		degMinLost:    p.degMinLost,
		elvRaw:        math.Max(p.elvRaw, baseLoss+p.elvBaseAdd),
		elvLB:         math.Max(p.elvLB, baseLoss+p.elvLBBaseAdd),
		elvMinLost:    p.elvMinLost,
		mixCritLB:     math.Max(p.mixCritLB, baseLoss+p.mixCritLBBaseAdd),
		checkElvDelta: true,
		elvDeltaRaw:   p.elvDeltaRaw,
		elvDeltaMin:   p.elvDeltaMin,
	}
}

func (ts lossThresholdSet) matchLossy(rawPct, lbPct float64, lost int) bool {
	if lost < ts.lossyMinLost || rawPct < ts.lossyRaw || lbPct < ts.lossyLB {
		return false
	}
	if ts.useP75Floor && !(lbPct > ts.p75LossyFloor) {
		return false
	}
	return true
}

func (ts lossThresholdSet) matchDegraded(rawPct, lbPct float64, lost int) bool {
	if lost < ts.degMinLost || rawPct < ts.degRaw || lbPct < ts.degLB {
		return false
	}
	if ts.useP75Floor && !(lbPct > ts.p75DegFloor) {
		return false
	}
	return true
}

func (ts lossThresholdSet) matchElevated(rawPct, lbPct float64, lost int, baseLoss float64) bool {
	if lost < ts.elvMinLost || rawPct < ts.elvRaw || lbPct < ts.elvLB {
		return false
	}
	if ts.useP75Floor && !(lbPct > ts.p75ElvFloor) {
		return false
	}
	if ts.checkElvDelta {
		delta := math.Max(0, rawPct-baseLoss)
		rawGate := ts.elvDeltaRaw
		if rawGate <= 0 {
			rawGate = 3.5
		}
		deltaGate := ts.elvDeltaMin
		if deltaGate <= 0 {
			deltaGate = 1.5
		}
		if !(rawPct >= rawGate || delta >= deltaGate) {
			return false
		}
	}
	return true
}

// ComputeLinkBaseline 对 5m Rollup 桶执行两阶段 Q25 单侧去污染，产出崩溃点 ~75% 的稳健基线，
// 同时统计 24h 慢性丢包画像（LossP75Pct / ChronicLossFrac）与长期不可达标记（ChronicUnreachable）。
func ComputeLinkBaseline(buckets []storage.NetRollup5mBucket, nowMs int64) linkBaseline {
	filterAll := func(excludeRecent bool) []storage.NetRollup5mBucket {
		out := make([]storage.NetRollup5mBucket, 0, len(buckets))
		cutoff := nowMs - linkLiveWindowMs
		for _, b := range buckets {
			if excludeRecent && nowMs > 0 && b.BucketMs >= cutoff {
				continue
			}
			if b.StatusCode == "icmp_unavailable" || b.SentCount <= 0 {
				continue
			}
			out = append(out, b)
		}
		return out
	}
	allHist := filterAll(true)
	if len(allHist) < 6 {
		allHist = filterAll(false)
	}
	totalBuckets := len(allHist)
	var totalSent, totalOk, validRTTBuckets int
	for _, b := range allHist {
		totalSent += b.SentCount
		okc := b.SuccessCount
		if okc < 0 {
			okc = 0
		}
		if okc > b.SentCount {
			okc = b.SentCount
		}
		totalOk += okc
		if okc > 0 && b.P50Ms > 0 {
			validRTTBuckets++
		}
	}
	totalLossPct := 0.0
	if totalSent > 0 {
		totalLossPct = float64(totalSent-totalOk) * 100.0 / float64(totalSent)
	}
	chronicUnreachable := totalBuckets >= 6 && (validRTTBuckets == 0 || totalLossPct >= 98.0)

	filterBuckets := func(excludeRecent bool) []storage.NetRollup5mBucket {
		out := make([]storage.NetRollup5mBucket, 0, len(buckets))
		cutoff := nowMs - linkLiveWindowMs
		for _, b := range buckets {
			if excludeRecent && nowMs > 0 && b.BucketMs >= cutoff {
				continue
			}
			if b.StatusCode == "icmp_unavailable" {
				continue
			}
			if b.SentCount <= 0 || b.SuccessCount <= 0 || b.LossPct >= 50.0 || b.P50Ms <= 0 {
				continue
			}
			out = append(out, b)
		}
		return out
	}

	hist := filterBuckets(true)
	if len(hist) < 6 {
		hist = filterBuckets(false)
	}
	if len(hist) < 6 {
		return linkBaseline{
			Source:             "insufficient",
			ChronicUnreachable: chronicUnreachable,
			TotalBucketCount:   totalBuckets,
			TotalLossPct:       totalLossPct,
			BucketCount:        len(hist),
		}
	}

	p50s := make([]float64, len(hist))
	for i, b := range hist {
		p50s[i] = b.P50Ms
	}
	b0 := model.ExactPercentile(p50s, 0.25)
	upper := math.Max(b0*1.35, b0+18.0)

	clean := make([]storage.NetRollup5mBucket, 0, len(hist))
	for _, b := range hist {
		if b.P50Ms <= upper {
			clean = append(clean, b)
		}
	}
	minKeep := int(math.Ceil(0.25 * float64(len(hist))))
	if minKeep < 6 {
		minKeep = 6
	}
	if len(clean) < minKeep {
		sorted := make([]storage.NetRollup5mBucket, len(hist))
		copy(sorted, hist)
		sort.Slice(sorted, func(i, j int) bool {
			return sorted[i].P50Ms < sorted[j].P50Ms
		})
		keep := int(math.Ceil(0.40 * float64(len(hist))))
		if keep < minKeep {
			keep = minKeep
		}
		if keep > len(sorted) {
			keep = len(sorted)
		}
		clean = sorted[:keep]
	}

	cleanP50 := make([]float64, len(clean))
	cleanStd := make([]float64, len(clean))
	cleanLoss := make([]float64, len(clean))
	lossGe3Count := 0
	for i, b := range clean {
		cleanP50[i] = b.P50Ms
		cleanStd[i] = math.Max(0, b.StdDevMs)
		lv := math.Max(0, b.LossPct)
		cleanLoss[i] = lv
		if lv >= 3.0 {
			lossGe3Count++
		}
	}
	bp := model.ExactPercentile(cleanP50, 0.50)
	devs := make([]float64, len(cleanP50))
	for i, v := range cleanP50 {
		devs[i] = math.Abs(v - bp)
	}
	mad := model.ExactPercentile(devs, 0.50)
	jit := model.ExactPercentile(cleanStd, 0.50)
	loss := model.ExactPercentile(cleanLoss, 0.50)
	lossP75 := model.ExactPercentile(cleanLoss, 0.75)
	chronicLossFrac := 0.0
	if len(cleanLoss) > 0 {
		chronicLossFrac = float64(lossGe3Count) / float64(len(cleanLoss))
	}

	sig := math.Max(1.4826*mad, jit)
	sig = math.Max(sig, 0.03*bp)
	sig = math.Max(sig, 3.0)

	src := "window_fallback"
	if len(hist) >= 72 {
		src = "rollup_24h"
	}
	return linkBaseline{
		Source:             src,
		P50Ms:              bp,
		MADMs:              mad,
		JitterMs:           jit,
		LossPct:            loss,
		LossP75Pct:         lossP75,
		ChronicLossFrac:    chronicLossFrac,
		ChronicUnreachable: chronicUnreachable,
		TotalBucketCount:   totalBuckets,
		TotalLossPct:       totalLossPct,
		SigmaEffMs:         sig,
		BucketCount:        len(hist),
	}
}

// buildRollup5mFromSamples 从原始 NetProbeSample 切片临时聚合 5m 桶（供基线回退与离线单测使用）。
func buildRollup5mFromSamples(samples []model.NetProbeSample) []storage.NetRollup5mBucket {
	const bucketSizeMs int64 = 5 * 60 * 1000
	type acc struct {
		bms    int64
		rounds int
		sent   int
		ok     int
		minMs  float64
		maxMs  float64
		mwSum  float64
		mwCnt  int
		stdSum float64
		p50s   []float64
		p95s   []float64
		hist   []uint32
		tid    string
		proto  model.ProbeProtocol
		fam    string
		rmode  model.ProbeRouteMode
		relay  string
	}
	byBms := make(map[int64]*acc)
	for i := range samples {
		sm := &samples[i]
		if sm.StatusCode == "icmp_unavailable" {
			continue
		}
		bms := (sm.TimestampMs / bucketSizeMs) * bucketSizeMs
		a, ok := byBms[bms]
		if !ok {
			a = &acc{
				bms:   bms,
				minMs: math.MaxFloat64,
				tid:   sm.TargetID,
				proto: sm.Protocol,
				fam:   sm.Family,
				rmode: sm.RouteMode,
				relay: sm.RelayHostID,
			}
			byBms[bms] = a
		}
		a.rounds++
		a.sent += sm.SentCount
		a.ok += sm.SuccessCount
		if sm.SuccessCount > 0 {
			if sm.MinMs > 0 && sm.MinMs < a.minMs {
				a.minMs = sm.MinMs
			}
			if sm.MaxMs > a.maxMs {
				a.maxMs = sm.MaxMs
			}
			mean := sm.MeanMs
			if mean <= 0 {
				mean = sm.P50Ms
			}
			if mean > 0 {
				a.mwSum += mean * float64(sm.SuccessCount)
				a.mwCnt += sm.SuccessCount
				if sm.StdDevMs > 0 {
					a.stdSum += sm.StdDevMs * float64(sm.SuccessCount)
				}
			}
			if sm.P50Ms > 0 {
				a.p50s = append(a.p50s, sm.P50Ms)
			}
			if sm.P95Ms > 0 {
				a.p95s = append(a.p95s, sm.P95Ms)
			}
			if len(sm.HistBuckets) > 0 {
				a.hist = model.MergeHistBuckets(a.hist, sm.HistBuckets)
			} else if len(sm.RawSamplesMs) > 0 {
				if len(a.hist) < len(model.HistBoundsMs) {
					next := make([]uint32, len(model.HistBoundsMs))
					copy(next, a.hist)
					a.hist = next
				}
				for _, rv := range sm.RawSamplesMs {
					model.AddSampleToHist(a.hist, rv)
				}
			} else if len(sm.RawSamplesBlob) > 0 {
				if dec := model.DecodeRawSamplesMs(sm.RawSamplesBlob); len(dec) > 0 {
					if len(a.hist) < len(model.HistBoundsMs) {
						next := make([]uint32, len(model.HistBoundsMs))
						copy(next, a.hist)
						a.hist = next
					}
					for _, rv := range dec {
						model.AddSampleToHist(a.hist, rv)
					}
				}
			}
		}
	}
	if len(byBms) == 0 {
		return nil
	}
	keys := make([]int64, 0, len(byBms))
	for k := range byBms {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]storage.NetRollup5mBucket, 0, len(keys))
	for _, k := range keys {
		a := byBms[k]
		mn := a.minMs
		if mn == math.MaxFloat64 {
			mn = 0
		}
		mx := a.maxMs
		b := storage.NetRollup5mBucket{
			BucketMs:     a.bms,
			TargetID:     a.tid,
			Protocol:     a.proto,
			Family:       a.fam,
			RouteMode:    a.rmode,
			RelayHostID:  a.relay,
			Rounds:       a.rounds,
			SentCount:    a.sent,
			SuccessCount: a.ok,
			MinMs:        mn,
			MaxMs:        mx,
			StatusCode:   "ok",
		}
		if a.sent > 0 {
			lost := a.sent - a.ok
			if lost < 0 {
				lost = 0
			}
			b.LossPct = float64(lost) * 100.0 / float64(a.sent)
			if a.ok == 0 {
				b.StatusCode = "timeout"
			}
		}
		if a.mwCnt > 0 {
			b.MeanMs = a.mwSum / float64(a.mwCnt)
			b.StdDevMs = a.stdSum / float64(a.mwCnt)
		}
		if len(a.hist) > 0 && a.ok > 0 {
			b.P50Ms = model.QuantileFromHistClamped(a.hist, 0.50, mn, mx)
			b.P95Ms = model.QuantileFromHistClamped(a.hist, 0.95, mn, mx)
		} else if len(a.p50s) > 0 {
			b.P50Ms = model.ExactPercentile(a.p50s, 0.50)
			if len(a.p95s) > 0 {
				b.P95Ms = model.ExactPercentile(a.p95s, 0.95)
			} else {
				b.P95Ms = b.P50Ms
			}
		} else {
			b.P50Ms = b.MeanMs
			b.P95Ms = b.MeanMs
		}
		out = append(out, b)
	}
	return out
}

// roundSummaryScratch 供滑窗统计复用工作切片，避免 DetectNetIncidentsWithSensitivity / traceOnsetMs 每步重复堆分配。
type roundSummaryScratch struct {
	vals []float64
	devs []float64
	p50s []float64
	p95s []float64
	stds []float64
}

// percentileIndex 与 model.ExactPercentiles 保持完全一致的 nearest-rank（ceil(n*q)-1）分位下标公式。
func percentileIndex(n int, q float64) int {
	if q <= 0 {
		return 0
	}
	if q >= 1 {
		return n - 1
	}
	idx := int(math.Ceil(float64(n)*q)) - 1
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}

// quickselectFloat64 原地选取非空切片 a（不含 NaN）中第 k 小元素（0 <= k < len(a)），
// 返回后满足 a[:k] 均 <= a[k] 且 a[k+1:] 均 >= a[k]；三路划分防止重复 RTT 退化为平方复杂度。
func quickselectFloat64(a []float64, k int) float64 {
	lo, hi := 0, len(a)-1
	for lo < hi {
		if hi-lo <= 16 {
			for i := lo + 1; i <= hi; i++ {
				v := a[i]
				j := i - 1
				for j >= lo && a[j] > v {
					a[j+1] = a[j]
					j--
				}
				a[j+1] = v
			}
			return a[k]
		}
		mid := lo + (hi-lo)/2
		if a[mid] < a[lo] {
			a[lo], a[mid] = a[mid], a[lo]
		}
		if a[hi] < a[lo] {
			a[lo], a[hi] = a[hi], a[lo]
		}
		if a[hi] < a[mid] {
			a[mid], a[hi] = a[hi], a[mid]
		}
		pivot := a[mid]
		lt, i, gt := lo, lo, hi
		for i <= gt {
			if a[i] < pivot {
				a[lt], a[i] = a[i], a[lt]
				lt++
				i++
			} else if a[i] > pivot {
				a[i], a[gt] = a[gt], a[i]
				gt--
			} else {
				i++
			}
		}
		if k < lt {
			hi = lt - 1
		} else if k > gt {
			lo = gt + 1
		} else {
			return pivot
		}
	}
	return a[k]
}

// robustMADJitterInPlace 在调用方提供的工作切片 devBuf 上原地计算 σ = 1.4826 * MAD（vals 须均为合法非负有限值）。
func robustMADJitterInPlace(vals, devBuf []float64, med float64) (float64, []float64) {
	if len(vals) < 2 {
		return 0, devBuf
	}
	if cap(devBuf) < len(vals) {
		devBuf = make([]float64, len(vals))
	} else {
		devBuf = devBuf[:len(vals)]
	}
	for i, v := range vals {
		devBuf[i] = math.Abs(v - med)
	}
	mad := quickselectFloat64(devBuf, percentileIndex(len(devBuf), 0.50))
	return 1.4826 * mad, devBuf
}

func summarizeLinkRounds(rows []linkRoundSample) windowSummary {
	var sc roundSummaryScratch
	return summarizeLinkRoundsWithScratch(rows, &sc)
}

func summarizeLinkRoundsWithScratch(rows []linkRoundSample, sc *roundSummaryScratch) windowSummary {
	var w windowSummary
	if len(rows) == 0 {
		return w
	}
	rawCap := 0
	for i := range rows {
		r := &rows[i]
		rc := r.Rounds
		if rc <= 0 {
			rc = 1
		}
		w.rounds += rc
		w.sent += r.SentCount
		w.ok += r.SuccessCount
		rawCap += len(r.RawRTTs)
	}
	if w.sent > w.ok {
		w.lost = w.sent - w.ok
	}
	if w.sent > 0 {
		w.lossPct = float64(w.lost) * 100.0 / float64(w.sent)
		w.lossLB = wilsonLowerPct(w.lost, w.sent, wilsonZ95)
	}
	if rawCap > 0 {
		if cap(sc.vals) < rawCap {
			sc.vals = make([]float64, 0, rawCap)
		}
		raw := sc.vals[:0]
		for i := range rows {
			for _, v := range rows[i].RawRTTs {
				if v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
					raw = append(raw, v)
				}
			}
		}
		sc.vals = raw
		if n := len(raw); n > 0 {
			k50 := percentileIndex(n, 0.50)
			k95 := percentileIndex(n, 0.95)
			w.p50 = quickselectFloat64(raw, k50)
			if k95 == k50 {
				w.p95 = w.p50
			} else {
				w.p95 = quickselectFloat64(raw[k50+1:], k95-k50-1)
			}
			w.jitter, sc.devs = robustMADJitterInPlace(raw, sc.devs, w.p50)
			return w
		}
	}
	if cap(sc.p50s) < len(rows) {
		sc.p50s = make([]float64, 0, len(rows))
		sc.p95s = make([]float64, 0, len(rows))
		sc.stds = make([]float64, 0, len(rows))
	}
	p50s := sc.p50s[:0]
	p95s := sc.p95s[:0]
	stds := sc.stds[:0]
	for i := range rows {
		r := &rows[i]
		if r.P50Ms > 0 && !math.IsInf(r.P50Ms, 0) {
			p50s = append(p50s, r.P50Ms)
		}
		if r.P95Ms > 0 && !math.IsInf(r.P95Ms, 0) {
			p95s = append(p95s, r.P95Ms)
		}
		if r.SuccessCount > 0 && r.StdDevMs >= 0 && !math.IsInf(r.StdDevMs, 0) {
			stds = append(stds, r.StdDevMs)
		}
	}
	sc.p50s, sc.p95s, sc.stds = p50s, p95s, stds
	if len(p50s) > 0 {
		w.p50 = quickselectFloat64(p50s, percentileIndex(len(p50s), 0.50))
		if len(p95s) > 0 {
			w.p95 = quickselectFloat64(p95s, percentileIndex(len(p95s), 0.95))
		} else {
			w.p95 = w.p50
		}
		var madJ float64
		madJ, sc.devs = robustMADJitterInPlace(p50s, sc.devs, w.p50)
		stdJ := 0.0
		if len(stds) > 0 {
			stdJ = quickselectFloat64(stds, percentileIndex(len(stds), 0.50))
		}
		w.jitter = math.Max(madJ, stdJ)
	}
	return w
}

func buildLossEvalStats(primary []linkRoundSample, extended []linkRoundSample) lossEvalStats {
	calc := func(rows []linkRoundSample) (sent, lost, bad, total int) {
		for i := range rows {
			r := &rows[i]
			if r.SentCount <= 0 {
				continue
			}
			rc := r.Rounds
			if rc <= 0 {
				rc = 1
			}
			total += rc
			sent += r.SentCount
			l := r.SentCount - r.SuccessCount
			if l > 0 {
				lost += l
				bad += rc
			}
		}
		return sent, lost, bad, total
	}
	pSent, pLost, pBad, pTotal := calc(primary)
	useSent, useLost, useBad, useTotal := pSent, pLost, pBad, pTotal
	if len(extended) > len(primary) {
		eSent, eLost, eBad, eTotal := calc(extended)
		if eSent > pSent {
			useSent, useLost, useBad, useTotal = eSent, eLost, eBad, eTotal
		}
	}
	pct := 0.0
	lb := 0.0
	if useSent > 0 {
		pct = float64(useLost) * 100.0 / float64(useSent)
		lb = wilsonLowerPct(useLost, useSent, wilsonZ95)
	}
	return lossEvalStats{
		sent:        useSent,
		lost:        useLost,
		lossPct:     pct,
		lossLB:      lb,
		badRounds:   useBad,
		totalRounds: useTotal,
		primaryLost: pLost,
	}
}

func roundIsLatBadWithProfile(r linkRoundSample, base linkBaseline, hold bool, p anomalySensitivityProfile) bool {
	bp := base.P50Ms
	if bp <= 0 || base.SigmaEffMs <= 0 || r.P50Ms <= 0 {
		return false
	}
	short := bp < 25.0
	ratioTh := p.elvRatio
	deltaTh := p.elvDelta
	zTh := p.elvZ
	if short {
		ratioTh = p.elvShortRatio
		deltaTh = p.elvShortDelta
	}
	if hold {
		if short {
			ratioTh = p.hRoundShortRatio
			deltaTh = p.hRoundShortDelta
		} else {
			ratioTh = p.hElvRatio
			deltaTh = p.hElvDelta
		}
		zTh = p.hElvZ
	}
	delta := r.P50Ms - bp
	return (r.P50Ms/bp >= ratioTh) && (delta >= deltaTh) && (delta/base.SigmaEffMs >= zTh)
}

func roundIsTail2LatBadWithProfile(r linkRoundSample, base linkBaseline, p anomalySensitivityProfile) bool {
	bp := base.P50Ms
	if bp <= 0 || base.SigmaEffMs <= 0 || r.P50Ms <= 0 {
		return false
	}
	short := bp < 25.0
	ratioTh := p.tail2Ratio
	deltaTh := p.tail2Delta
	if short {
		ratioTh = p.tail2ShortRatio
		deltaTh = p.tail2ShortDelta
	}
	delta := r.P50Ms - bp
	return (r.P50Ms/bp >= ratioTh) && (delta >= deltaTh) && (delta/base.SigmaEffMs >= p.tail2Z)
}

func classifyLinkWindowWithMode(
	w windowSummary,
	lossSt lossEvalStats,
	rows []linkRoundSample,
	base linkBaseline,
	stretch float64,
	hold bool,
	burstMode bool,
) (model.LinkHealthState, []string) {
	return classifyLinkWindowWithProfile(w, lossSt, rows, base, stretch, hold, burstMode, resolveAnomalySensitivityProfile(model.AnomalySensitivityHigh))
}

func classifyLinkWindowWithProfile(
	w windowSummary,
	lossSt lossEvalStats,
	rows []linkRoundSample,
	base linkBaseline,
	stretch float64,
	hold bool,
	burstMode bool,
	p anomalySensitivityProfile,
) (model.LinkHealthState, []string) {
	if w.rounds < 2 || w.sent < 10 {
		return model.LinkHealthUnknown, []string{"insufficient_samples"}
	}
	// 物理流态（flow_state, burstMode=false）始终使用 high 绝对阈值，不受降噪灵敏度压制
	if !burstMode {
		p = resolveAnomalySensitivityProfile(model.AnomalySensitivityHigh)
	}

	R := w.rounds
	// 尾连续 100% 超时快速判定 outage（单轮超时不触发；慢轮节点按总轮数自适应钳制防死锁）
	tailTO := 0
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r.SentCount > 0 && r.SuccessCount == 0 {
			rc := r.Rounds
			if rc <= 0 {
				rc = 1
			}
			tailTO += rc
		} else {
			break
		}
	}
	outageLossTh := p.outageLossEnter
	if hold {
		outageLossTh = p.outageLossHold
	}
	effOutageLossTail := effectiveMinBadRounds(p.outageLossTailTO, R)
	if tailTO >= p.outageTailTO || (w.lossPct >= outageLossTh && tailTO >= effOutageLossTail) {
		return model.LinkHealthOutage, []string{"timeout"}
	}

	lossTh := resolveLossThresholdsWithProfile(base, hold, burstMode, p)
	bp := base.P50Ms
	hasBase := bp > 0 && base.SigmaEffMs > 0
	var ratio, delta, z, p95Ratio, jRatio, jDelta float64
	if hasBase && w.p50 > 0 {
		ratio = w.p50 / bp
		delta = w.p50 - bp
		z = delta / base.SigmaEffMs
	}
	if hasBase && w.p95 > 0 {
		p95Ratio = w.p95 / bp
	}
	jRef := 4.0
	if hasBase {
		jRef = math.Max(base.JitterMs, math.Max(0.04*bp, 4.0))
	}
	jRatio = w.jitter / jRef
	jDelta = w.jitter - base.JitterMs
	short := hasBase && bp < 25.0

	latBadRounds := 0
	for i := range rows {
		if roundIsLatBadWithProfile(rows[i], base, hold, p) {
			rc := rows[i].Rounds
			if rc <= 0 {
				rc = 1
			}
			latBadRounds += rc
		}
	}
	tailStart := len(rows) - 2
	if tailStart < 0 {
		tailStart = 0
	}
	tail2LatBad := false
	tail2LossBad := false
	chronicLoss := burstMode && isChronicLossBaseline(base)
	for i := tailStart; i < len(rows); i++ {
		if roundIsTail2LatBadWithProfile(rows[i], base, p) {
			tail2LatBad = true
		}
		if rows[i].SentCount > 0 && rows[i].SuccessCount < rows[i].SentCount {
			if !chronicLoss {
				tail2LossBad = true
			} else {
				rLoss := float64(rows[i].SentCount-rows[i].SuccessCount) * 100.0 / float64(rows[i].SentCount)
				if rLoss >= math.Max(base.LossPct+6.0*p.chronicScale, base.LossPct*(1.0+0.3*p.chronicScale)) {
					tail2LossBad = true
				}
			}
		}
	}

	minLatRounds := effectiveMinBadRounds(p.minBadRounds, R)
	needCrit := int(math.Ceil(p.critFrac * float64(R)))
	if needCrit < minLatRounds {
		needCrit = minLatRounds
	}
	if needCrit > R && R >= 2 {
		needCrit = R
	}
	needDeg := int(math.Ceil(p.degFrac * float64(R)))
	if needDeg < minLatRounds {
		needDeg = minLatRounds
	}
	if needDeg > R && R >= 2 {
		needDeg = R
	}
	lossAvailRounds := lossSt.totalRounds
	if lossAvailRounds <= 0 {
		lossAvailRounds = R
	}
	needLossRounds := effectiveMinBadRounds(p.minBadRounds, lossAvailRounds)

	// 允许丢包 enter 的前提：主 3m 窗内确实存在丢包（防 3m 已恢复全 0 丢包却被 5m 辅窗拖住）
	lossEnterOK := hold || lossSt.primaryLost > 0
	// 中/低灵敏度下，degraded / elevated 丢包 enter 同样要求近 2 轮仍存在丢包，避免刚恢复被滑窗拖尾误报
	degElvTailOK := hold || tail2LossBad || (!chronicLoss && !p.requireTail2LossOnDegElv)

	// 1. CRITICAL（延迟/抖动剧烈劣化，优先级高于 lossy）
	if hasBase && w.p50 > 0 && latBadRounds >= needCrit && (hold || tail2LatBad) {
		critRatio := p.critRatio
		critDelta := p.critDelta
		critZ := p.critZ
		if short {
			critRatio = p.critShortRatio
			critDelta = p.critShortDelta
		}
		if hold {
			if short {
				critRatio = p.hCritShortRatio
				critDelta = p.hCritShortDelta
			} else {
				critRatio = p.hCritRatio
				critDelta = p.hCritDelta
			}
			critZ = p.hCritZ
		}
		latCrit := ratio >= critRatio && delta >= critDelta && z >= critZ

		mixRatio, mixDelta, mixZ := p.mixRatio, p.mixDelta, p.mixZ
		if hold {
			mixRatio, mixDelta, mixZ = p.hMixRatio, p.hMixDelta, p.hMixZ
		}
		mixLossHit := lossEnterOK && lossSt.lossLB >= lossTh.mixCritLB && (!lossTh.useP75Floor || lossSt.lossLB > lossTh.p75DegFloor)
		mixCrit := ratio >= mixRatio && delta >= mixDelta && z >= mixZ && (w.jitter >= p.mixJitter || mixLossHit)

		jitP95Ratio := p.jitCritP95Ratio
		if hold {
			jitP95Ratio = p.hJitCritP95Ratio
		}
		jitCrit := p95Ratio >= jitP95Ratio && (w.p95-bp) >= p.jitCritP95Delta && w.jitter >= p.jitCritJit && jRatio >= p.jitCritJRatio

		if latCrit || mixCrit || jitCrit {
			reasons := make([]string, 0, 3)
			if ratio >= p.hMixRatio {
				reasons = append(reasons, "latency_spike")
			}
			if w.jitter >= p.mixJitter {
				reasons = append(reasons, "high_jitter")
			}
			if mixLossHit {
				reasons = append(reasons, "packet_loss")
			}
			if len(reasons) == 0 {
				reasons = append(reasons, "latency_spike")
			}
			return model.LinkHealthCritical, reasons
		}
	}

	// 2. LOSSY（高丢包断续：95% 单侧 Wilson 下界 + 突发模式相对基线突增门控）
	if (lossEnterOK && lossTh.matchLossy(lossSt.lossPct, lossSt.lossLB, lossSt.lost) && lossSt.badRounds >= needLossRounds && (hold || tail2LossBad)) || tailTO >= p.lossyTailTO {
		return model.LinkHealthLossy, []string{"packet_loss"}
	}

	// 3. DEGRADED（明显延迟/抖动劣化或中度丢包）
	degRatio, degDelta, degZ := p.degRatio, p.degDelta, p.degZ
	if short {
		degRatio, degDelta = p.degShortRatio, p.degShortDelta
	}
	if hold {
		if short {
			degRatio, degDelta = p.hDegShortRatio, p.hDegShortDelta
		} else {
			degRatio, degDelta = p.hDegRatio, p.hDegDelta
		}
		degZ = p.hDegZ
	}
	latDeg := hasBase && w.p50 > 0 && latBadRounds >= needDeg && (hold || tail2LatBad) &&
		ratio >= degRatio && delta >= degDelta && z >= degZ

	jitTh, jitDeltaTh, jitRatioTh := p.jitDeg, p.jitDegDelta, p.jitDegRatio
	if hold {
		jitTh, jitDeltaTh, jitRatioTh = p.hJitDeg, p.hJitDegDelta, p.hJitDegRatio
	}
	jitDeg := hasBase && R >= minLatRounds && w.jitter >= jitTh && jDelta >= jitDeltaTh && jRatio >= jitRatioTh && (w.p95-bp) >= p.jitDegP95Delta

	lossDeg := lossEnterOK && lossTh.matchDegraded(lossSt.lossPct, lossSt.lossLB, lossSt.lost) && lossSt.badRounds >= needLossRounds && degElvTailOK

	if latDeg || jitDeg || lossDeg {
		reasons := make([]string, 0, 3)
		if latDeg {
			reasons = append(reasons, "latency_spike")
		}
		if jitDeg {
			reasons = append(reasons, "high_jitter")
		}
		if lossDeg {
			reasons = append(reasons, "packet_loss")
		}
		return model.LinkHealthDegraded, reasons
	}

	// 4. ELEVATED（轻度升高/尾部抖动/微丢包）
	elvRatio, elvDelta, elvZ := p.elvRatio, p.elvDelta, p.elvZ
	if short {
		elvRatio, elvDelta = p.elvShortRatio, p.elvShortDelta
	}
	if hold {
		if short {
			elvRatio, elvDelta = p.hElvShortRatio, p.hElvShortDelta
		} else {
			elvRatio, elvDelta = p.hElvRatio, p.hElvDelta
		}
		elvZ = p.hElvZ
	}
	latElv := hasBase && w.p50 > 0 && latBadRounds >= minLatRounds && ratio >= elvRatio && delta >= elvDelta && z >= elvZ
	jitElv := hasBase && R >= minLatRounds && p95Ratio >= p.jitElvP95Ratio && (w.p95-bp) >= p.jitElvP95Delta && w.jitter >= p.jitElv && jRatio >= p.jitElvRatio

	lossElv := lossEnterOK && lossSt.badRounds >= needLossRounds &&
		lossTh.matchElevated(lossSt.lossPct, lossSt.lossLB, lossSt.lost, math.Max(0, base.LossPct)) &&
		degElvTailOK
	if latElv || jitElv || lossElv {
		reasons := make([]string, 0, 3)
		if latElv {
			reasons = append(reasons, "latency_spike")
		}
		if jitElv {
			reasons = append(reasons, "high_jitter")
		}
		if lossElv {
			reasons = append(reasons, "packet_loss")
		}
		return model.LinkHealthElevated, reasons
	}

	// 5. 无基线兜底：仅在极端绕行时轻提示 elevated
	if !hasBase && stretch >= p.stretchTh && w.p50 >= p.stretchMinP50Ms {
		return model.LinkHealthElevated, []string{"route_stretch"}
	}

	return model.LinkHealthHealthy, nil
}

func sliceRoundsInRange(sorted []linkRoundSample, loMs, hiMs int64, hiInclusive bool) []linkRoundSample {
	if len(sorted) == 0 {
		return nil
	}
	l := sort.Search(len(sorted), func(i int) bool {
		return sorted[i].TimestampMs >= loMs
	})
	var r int
	if hiInclusive {
		r = sort.Search(len(sorted), func(i int) bool {
			return sorted[i].TimestampMs > hiMs
		})
	} else {
		r = sort.Search(len(sorted), func(i int) bool {
			return sorted[i].TimestampMs >= hiMs
		})
	}
	if l >= r {
		return nil
	}
	return sorted[l:r]
}

func roundMatchesReasonsWithProfile(r linkRoundSample, base linkBaseline, reasons []string, state model.LinkHealthState, p anomalySensitivityProfile) bool {
	if state == model.LinkHealthOutage {
		if r.SentCount > 0 && r.SuccessCount == 0 {
			return true
		}
	}
	wantLat, wantLoss, wantTimeout := false, false, false
	for _, rs := range reasons {
		switch rs {
		case "latency_spike", "high_jitter":
			wantLat = true
		case "packet_loss":
			wantLoss = true
		case "timeout":
			wantTimeout = true
		}
	}
	isLat := roundIsLatBadWithProfile(r, base, false, p)
	isLoss := false
	if r.SentCount > 0 && r.SuccessCount < r.SentCount {
		if isChronicLossBaseline(base) {
			rLoss := float64(r.SentCount-r.SuccessCount) * 100.0 / float64(r.SentCount)
			isLoss = rLoss >= math.Max(base.LossPct+10.0*p.chronicScale, base.LossPct*(1.0+0.5*p.chronicScale))
		} else {
			isLoss = true
		}
	}
	isTO := r.SentCount > 0 && r.SuccessCount == 0
	if wantTimeout && !wantLat && !wantLoss {
		return isTO || isLoss
	}
	if wantLat && !wantLoss {
		return isLat
	}
	if wantLoss && !wantLat {
		return isLoss
	}
	return isLat || isLoss
}

func isRollupBucketAbnormalWithProfile(b storage.NetRollup5mBucket, base linkBaseline, reasons []string, state model.LinkHealthState, p anomalySensitivityProfile) bool {
	if b.StatusCode == "icmp_unavailable" || b.SentCount <= 0 {
		return false
	}
	wantLat, wantLoss, wantTimeout := false, false, false
	for _, rs := range reasons {
		switch rs {
		case "latency_spike", "high_jitter":
			wantLat = true
		case "packet_loss":
			wantLoss = true
		case "timeout":
			wantTimeout = true
		}
	}
	if state == model.LinkHealthOutage {
		wantTimeout = true
	}
	isTO := b.SuccessCount == 0
	lost := b.SentCount - b.SuccessCount
	if lost < 0 {
		lost = 0
	}
	rollupLossLB := wilsonLowerPct(lost, b.SentCount, wilsonZ95)
	rollupLossTh := resolveLossThresholdsWithProfile(base, false, true, p)
	isLoss := rollupLossTh.matchElevated(b.LossPct, rollupLossLB, lost, math.Max(0, base.LossPct))
	isLat := false
	if base.P50Ms > 0 && base.SigmaEffMs > 0 && b.P50Ms > 0 {
		short := base.P50Ms < 25.0
		rTh, dTh := p.hElvRatio, p.hElvDelta
		if short {
			rTh, dTh = p.hRoundShortRatio, p.hRoundShortDelta
		}
		delta := b.P50Ms - base.P50Ms
		if b.P50Ms/base.P50Ms >= rTh && delta >= dTh && delta/base.SigmaEffMs >= p.hElvZ {
			isLat = true
		} else if b.P95Ms/base.P50Ms >= p.jitElvP95Ratio && (b.P95Ms-base.P50Ms) >= p.jitElvP95Delta && b.StdDevMs >= p.jitElv {
			isLat = true
		}
	}
	if wantTimeout && !wantLat && !wantLoss {
		return isTO || b.LossPct >= 50.0
	}
	if wantLat && !wantLoss {
		return isLat
	}
	if wantLoss && !wantLat {
		return isLoss || isTO
	}
	return isLat || isLoss || isTO
}

// traceOnsetMs 回溯精确到单轮的异常起始时刻：
// 1. 优先沿内存已有 rounds（近 16m 或完整序列）以 1m 步长倒序回溯 3m 窗；
// 2. 若故障早于 rounds 起点，续扫已缓存的 24h net_rollup_5m 桶定位拐点，再窄查拐点附近 [b-5m, b+5m] 原始单轮样本。
func traceOnsetMs(
	sortedRounds []linkRoundSample,
	nowMs int64,
	base linkBaseline,
	state model.LinkHealthState,
	reasons []string,
	rollupBuckets []storage.NetRollup5mBucket,
	rawRangeFn func(fromMs, toMs int64) []linkRoundSample,
	p anomalySensitivityProfile,
) *int64 {
	if len(sortedRounds) == 0 {
		return nil
	}
	minRoundTs := sortedRounds[0].TimestampMs
	okNeed := 5
	if state == model.LinkHealthLossy {
		okNeed = 15
	}

	var earliestBadWinHi int64
	hasBad := false
	okStreak := 0
	stoppedByHealthy := false

	var sumScratch roundSummaryScratch
	for t := nowMs; t >= minRoundTs; t -= 60_000 {
		seg := sliceRoundsInRange(sortedRounds, t-linkLiveWindowMs, t, true)
		if len(seg) < 2 {
			continue
		}
		w := summarizeLinkRoundsWithScratch(seg, &sumScratch)
		var ext []linkRoundSample
		if w.sent < linkLossMinSentFor3m {
			ext = sliceRoundsInRange(sortedRounds, t-linkLiveFallbackWindowMs, t, true)
		}
		st, _ := classifyLinkWindowWithProfile(w, buildLossEvalStats(seg, ext), seg, base, 0, true, true, p)
		if model.LinkHealthSeverity(st) >= model.LinkHealthSeverity(model.LinkHealthElevated) {
			earliestBadWinHi = t
			hasBad = true
			okStreak = 0
		} else if hasBad {
			okStreak++
			if okStreak >= okNeed {
				stoppedByHealthy = true
				break
			}
		}
	}

	// 若未在内存 rounds 内找到明确恢复前的健康段，尝试续扫 24h net_rollup_5m 桶
	if !stoppedByHealthy && len(rollupBuckets) > 0 {
		maxGapMs := incidentMergeGapDelayMs
		if state == model.LinkHealthLossy {
			maxGapMs = incidentMergeGapLossyMs
		}
		anchorMs := minRoundTs
		if hasBad && earliestBadWinHi-linkLiveWindowMs < anchorMs {
			anchorMs = earliestBadWinHi - linkLiveWindowMs
		}
		var earliestBucketMs int64
		foundRollup := false
		lastBadBucketMs := anchorMs
		for i := len(rollupBuckets) - 1; i >= 0; i-- {
			b := rollupBuckets[i]
			if b.BucketMs > anchorMs {
				continue
			}
			if lastBadBucketMs-b.BucketMs > maxGapMs+5*60*1000 {
				break
			}
			if isRollupBucketAbnormalWithProfile(b, base, reasons, state, p) {
				earliestBucketMs = b.BucketMs
				lastBadBucketMs = b.BucketMs
				foundRollup = true
			}
		}
		if foundRollup {
			if rawRangeFn != nil {
				narrow := rawRangeFn(earliestBucketMs-5*60*1000, earliestBucketMs+5*60*1000)
				if len(narrow) > 0 {
					sort.Slice(narrow, func(i, j int) bool {
						return narrow[i].TimestampMs < narrow[j].TimestampMs
					})
					for _, r := range narrow {
						if r.StatusCode == "icmp_unavailable" {
							continue
						}
						if roundMatchesReasonsWithProfile(r, base, reasons, state, p) {
							ts := r.TimestampMs
							return &ts
						}
					}
					for _, r := range narrow {
						if r.StatusCode != "icmp_unavailable" && (roundIsLatBadWithProfile(r, base, true, p) || (r.SentCount > 0 && r.SuccessCount < r.SentCount)) {
							ts := r.TimestampMs
							return &ts
						}
					}
				}
			}
			ts := earliestBucketMs
			return &ts
		}
	}

	if !hasBad {
		// 兜底：例如仅在最后 2~3 轮快速触发 outage，或回退 5m 窗仅 2 轮
		cand := sliceRoundsInRange(sortedRounds, nowMs-linkLiveFallbackWindowMs, nowMs+5_000, true)
		for _, r := range cand {
			if roundMatchesReasonsWithProfile(r, base, reasons, state, p) {
				ts := r.TimestampMs
				return &ts
			}
		}
		if len(cand) > 0 {
			ts := cand[0].TimestampMs
			return &ts
		}
		return nil
	}

	cand := sliceRoundsInRange(sortedRounds, earliestBadWinHi-240_000, earliestBadWinHi, true)
	for _, r := range cand {
		if roundMatchesReasonsWithProfile(r, base, reasons, state, p) {
			ts := r.TimestampMs
			return &ts
		}
	}
	for _, r := range cand {
		if roundIsLatBadWithProfile(r, base, true, p) || (r.SentCount > 0 && r.SuccessCount < r.SentCount) {
			ts := r.TimestampMs
			return &ts
		}
	}
	if len(cand) > 0 {
		ts := cand[0].TimestampMs
		return &ts
	}
	ts := earliestBadWinHi
	return &ts
}

// evaluateLinkLiveAndHealth 为兼容既有边界单测的包装入口（固定使用 high 高灵敏档位）。
func evaluateLinkLiveAndHealth(
	rounds []linkRoundSample,
	lastAnyTsMs int64,
	base linkBaseline,
	nowMs int64,
	pathInfo linkPathInfo,
	rollupBuckets []storage.NetRollup5mBucket,
	rawRangeFn func(fromMs, toMs int64) []linkRoundSample,
) (*model.NetLinkLiveDTO, *model.NetLinkHealthDTO) {
	return evaluateLinkLiveAndHealthWithSensitivity(rounds, lastAnyTsMs, base, nowMs, pathInfo, rollupBuckets, rawRangeFn, model.AnomalySensitivityHigh)
}

// evaluateLinkLiveAndHealthWithSensitivity 为纯函数、无状态双窗施密特迟滞评估入口，按全局灵敏度档位执行突发异常研判。
func evaluateLinkLiveAndHealthWithSensitivity(
	rounds []linkRoundSample,
	lastAnyTsMs int64,
	base linkBaseline,
	nowMs int64,
	pathInfo linkPathInfo,
	rollupBuckets []storage.NetRollup5mBucket,
	rawRangeFn func(fromMs, toMs int64) []linkRoundSample,
	sensitivity model.AnomalySensitivity,
) (*model.NetLinkLiveDTO, *model.NetLinkHealthDTO) {
	prof := resolveAnomalySensitivityProfile(model.NormalizeAnomalySensitivity(sensitivity))
	// 过滤 icmp_unavailable 并确保升序（允许 <=5s 轻微时钟超前）
	hiBound := nowMs + 5_000
	valid := make([]linkRoundSample, 0, len(rounds))
	lastTs := lastAnyTsMs
	alreadySorted := true
	var prevTs int64
	for _, r := range rounds {
		if r.TimestampMs > hiBound {
			continue
		}
		if r.StatusCode == "icmp_unavailable" {
			continue
		}
		if r.TimestampMs > lastTs {
			lastTs = r.TimestampMs
		}
		if len(valid) > 0 && r.TimestampMs < prevTs {
			alreadySorted = false
		}
		prevTs = r.TimestampMs
		valid = append(valid, r)
	}
	if !alreadySorted {
		sort.Slice(valid, func(i, j int) bool {
			return valid[i].TimestampMs < valid[j].TimestampMs
		})
	}

	// 主实时窗 [now-3m, now]；若 3m 内仅 1 轮（慢轮节点），自动平滑回退 5m 且 window_sec=300
	windowSec := 180
	recent := sliceRoundsInRange(valid, nowMs-linkLiveWindowMs, hiBound, true)
	if len(recent) < 2 && lastTs > 0 && nowMs-lastTs <= linkStaleCutoffMs {
		ext := sliceRoundsInRange(valid, nowMs-linkLiveFallbackWindowMs, hiBound, true)
		if len(ext) >= 2 {
			recent = ext
			windowSec = 300
		}
	}

	wCur := summarizeLinkRounds(recent)
	updatedAt := lastTs
	if len(recent) > 0 {
		updatedAt = recent[len(recent)-1].TimestampMs
	}
	live := &model.NetLinkLiveDTO{
		WindowSec:   windowSec,
		Rounds:      wCur.rounds,
		Samples:     wCur.sent,
		P50Ms:       round2(wCur.p50),
		P95Ms:       round2(wCur.p95),
		JitterMs:    round2(wCur.jitter),
		LossPct:     round2(wCur.lossPct),
		UpdatedAtMs: updatedAt,
	}

	health := &model.NetLinkHealthDTO{
		State:          model.LinkHealthUnknown,
		BaselineSource: base.Source,
	}
	if health.BaselineSource == "" {
		health.BaselineSource = "insufficient"
	}
	if base.P50Ms > 0 {
		health.BaselineP50Ms = round2(base.P50Ms)
		health.BaselineMADMs = round2(base.MADMs)
		health.BaselineJitterMs = round2(base.JitterMs)
		health.BaselineLossPct = round2(base.LossPct)
	}
	var stretch float64
	if pathInfo.Valid {
		fiberMs, expMs := computeExpectedRTTMs(pathInfo.PathDistanceKM)
		health.PathDistanceKM = round1(pathInfo.PathDistanceKM)
		health.DirectDistanceKM = round1(pathInfo.DirectDistanceKM)
		health.FiberRTTMs = round2(fiberMs)
		health.ExpectedRTTMs = round2(expMs)
		if wCur.p50 > 0 && expMs > 0 {
			stretch = wCur.p50 / expMs
			health.Stretch = round2(stretch)
		}
	}
	if base.P50Ms > 0 && wCur.p50 > 0 {
		health.Ratio = round2(wCur.p50 / base.P50Ms)
		health.DeltaMs = round2(wCur.p50 - base.P50Ms)
		if base.SigmaEffMs > 0 {
			health.ZScore = round1((wCur.p50 - base.P50Ms) / base.SigmaEffMs)
		}
	}

	// min_samples 与陈旧门控
	if wCur.rounds < 2 || wCur.sent < 10 || updatedAt <= 0 || nowMs-updatedAt > linkStaleCutoffMs {
		health.State = model.LinkHealthUnknown
		health.FlowState = model.LinkHealthUnknown
		health.Reasons = []string{"insufficient_samples"}
		return live, health
	}

	// 若主窗为 3m 且发包数 < 80，丢包判据辅扩至 5m 窗（展示字段 live.loss_pct 仍为真实 3m）
	var extLossRows []linkRoundSample
	if windowSec == 180 && wCur.sent < linkLossMinSentFor3m {
		extLossRows = sliceRoundsInRange(valid, nowMs-linkLiveFallbackWindowMs, hiBound, true)
	}
	lossCur := buildLossEvalStats(recent, extLossRows)

	// 无状态双窗施密特迟滞：预计算上一 3m 窗 [now-6m, now-3m) 摘要，供告警 state（突发模式）与物理 flow_state（绝对模式）共用
	prev3 := sliceRoundsInRange(valid, nowMs-2*linkLiveWindowMs, nowMs-linkLiveWindowMs, false)
	var wPrev windowSummary
	var lossPrev lossEvalStats
	var prevStretch float64
	hasPrev3 := len(prev3) >= 2
	if hasPrev3 {
		wPrev = summarizeLinkRounds(prev3)
		var prevExt []linkRoundSample
		if wPrev.sent < linkLossMinSentFor3m {
			prevExt = sliceRoundsInRange(valid, nowMs-linkLiveWindowMs-linkLiveFallbackWindowMs, nowMs-linkLiveWindowMs, false)
		}
		lossPrev = buildLossEvalStats(prev3, prevExt)
		if health.ExpectedRTTMs > 0 && wPrev.p50 > 0 {
			prevStretch = wPrev.p50 / health.ExpectedRTTMs
		}
	}

	// 1) 真实物理链路流态（flow_state）：基于绝对 live 指标，不受慢性高丢包或长期不可达抑制
	flowEnter, _ := classifyLinkWindowWithMode(wCur, lossCur, recent, base, stretch, false, false)
	flowState := flowEnter
	if hasPrev3 {
		flowPrev, _ := classifyLinkWindowWithMode(wPrev, lossPrev, prev3, base, prevStretch, false, false)
		if model.LinkHealthSeverity(flowPrev) > model.LinkHealthSeverity(flowEnter) {
			flowHold, _ := classifyLinkWindowWithMode(wCur, lossCur, recent, base, stretch, true, false)
			if model.LinkHealthSeverity(flowHold) > model.LinkHealthSeverity(flowEnter) {
				if model.LinkHealthSeverity(flowHold) <= model.LinkHealthSeverity(flowPrev) {
					flowState = flowHold
				} else {
					flowState = flowPrev
				}
			}
		}
	}
	health.FlowState = flowState

	// 2) 长期不可达 / 无协议栈降噪（如主机无 IPv6 出口，近 24h >=6 桶且有效延迟桶为 0 或总丢包 >=98%）
	if base.ChronicUnreachable && (flowState == model.LinkHealthOutage || wCur.lossPct >= 90.0) {
		health.FlowState = model.LinkHealthOutage
		health.State = model.LinkHealthUnknown
		health.Reasons = nil
		health.Suppressed = true
		health.SuppressReason = "chronic_unreachable"
		return live, health
	}

	// 3) 告警态（state）：突发模式（扣除常态基线丢包与慢性拥塞 P75 保护，并按全局灵敏度档位判定）
	stEnter, rEnter := classifyLinkWindowWithProfile(wCur, lossCur, recent, base, stretch, false, true, prof)
	stPrev := model.LinkHealthHealthy
	if hasPrev3 {
		stPrev, _ = classifyLinkWindowWithProfile(wPrev, lossPrev, prev3, base, prevStretch, false, true, prof)
	}

	state, reasons := stEnter, rEnter
	if model.LinkHealthSeverity(stPrev) > model.LinkHealthSeverity(stEnter) {
		stHold, rHold := classifyLinkWindowWithProfile(wCur, lossCur, recent, base, stretch, true, true, prof)
		if model.LinkHealthSeverity(stHold) > model.LinkHealthSeverity(stEnter) {
			if model.LinkHealthSeverity(stHold) <= model.LinkHealthSeverity(stPrev) {
				state = stHold
			} else {
				state = stPrev
			}
			reasons = rHold
		}
	}

	// recovering 无状态回看：[now-13m, now-3m] 内存在 >= degraded 的突发异常 3m 窗，维持 10 分钟
	if state == model.LinkHealthHealthy {
		for offM := int64(3); offM <= 12; offM++ {
			tHi := nowMs - offM*60_000
			seg := sliceRoundsInRange(valid, tHi-linkLiveWindowMs, tHi, true)
			if len(seg) < 2 {
				continue
			}
			ws := summarizeLinkRounds(seg)
			var sExt []linkRoundSample
			if ws.sent < linkLossMinSentFor3m {
				sExt = sliceRoundsInRange(valid, tHi-linkLiveFallbackWindowMs, tHi, true)
			}
			sp, sr := classifyLinkWindowWithProfile(ws, buildLossEvalStats(seg, sExt), seg, base, 0, false, true, prof)
			if model.LinkHealthSeverity(sp) >= model.LinkHealthSeverity(model.LinkHealthDegraded) {
				state = model.LinkHealthRecovering
				reasons = []string{"recovering"}
				// 锚定到异常窗内最后一条异常样本时间戳（不随 nowMs 每 15s 漂移，保护游客端 ETag/304）
				recTs := seg[len(seg)-1].TimestampMs
				for i := len(seg) - 1; i >= 0; i-- {
					if roundMatchesReasonsWithProfile(seg[i], base, sr, sp, prof) {
						recTs = seg[i].TimestampMs
						break
					}
				}
				health.RecoveredAtMs = &recTs
				break
			}
		}
	}

	health.State = state
	health.Reasons = reasons
	// 当常态高丢包降噪将告警 state 压回 healthy/unknown 而物理流态仍为 >= elevated 时，标记 suppressed=true
	if (state == model.LinkHealthHealthy || state == model.LinkHealthUnknown) &&
		model.LinkHealthSeverity(flowState) >= model.LinkHealthSeverity(model.LinkHealthElevated) {
		if isChronicLossBaseline(base) {
			health.Suppressed = true
			health.SuppressReason = "chronic_loss"
		}
	}
	if model.LinkHealthSeverity(state) >= model.LinkHealthSeverity(model.LinkHealthElevated) {
		health.StartedAtMs = traceOnsetMs(valid, nowMs, base, state, reasons, rollupBuckets, rawRangeFn, prof)
	}
	return live, health
}

func samplesToLinkRounds(samples []model.NetProbeSample, includeRaw bool) []linkRoundSample {
	var arena []float64
	if includeRaw {
		totalRaw := 0
		for i := range samples {
			sm := &samples[i]
			if sm.StatusCode == "icmp_unavailable" || sm.SuccessCount <= 0 {
				continue
			}
			if len(sm.RawSamplesMs) > 0 {
				totalRaw += len(sm.RawSamplesMs)
			} else if len(sm.RawSamplesBlob) > 0 {
				totalRaw += sm.SuccessCount
			}
		}
		if totalRaw > 0 {
			arena = make([]float64, 0, totalRaw)
		}
	}
	var p50Scratch []float64
	out := make([]linkRoundSample, 0, len(samples))
	for i := range samples {
		sm := &samples[i]
		if sm.StatusCode == "icmp_unavailable" {
			continue
		}
		var raw []float64
		if sm.SuccessCount > 0 && (includeRaw || (sm.P50Ms <= 0 && len(sm.HistBuckets) == 0)) {
			raw = sm.RawSamplesMs
			if len(raw) == 0 && len(sm.RawSamplesBlob) > 0 {
				raw = model.DecodeRawSamplesMs(sm.RawSamplesBlob)
			}
		}
		var succ []float64
		if len(raw) > 0 {
			if includeRaw {
				off := len(arena)
				for _, v := range raw {
					if v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
						arena = append(arena, v)
					}
				}
				if end := len(arena); end > off {
					succ = arena[off:end:end]
				}
			} else {
				p50Scratch = p50Scratch[:0]
				for _, v := range raw {
					if v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
						p50Scratch = append(p50Scratch, v)
					}
				}
				succ = p50Scratch
			}
		}
		p50 := sm.P50Ms
		if p50 <= 0 && sm.SuccessCount > 0 {
			if len(succ) > 0 {
				if includeRaw {
					if cap(p50Scratch) < len(succ) {
						p50Scratch = make([]float64, len(succ))
					} else {
						p50Scratch = p50Scratch[:len(succ)]
					}
					copy(p50Scratch, succ)
					p50 = quickselectFloat64(p50Scratch, percentileIndex(len(p50Scratch), 0.50))
				} else {
					p50 = quickselectFloat64(succ, percentileIndex(len(succ), 0.50))
				}
			} else {
				p50 = model.ComputeSampleP50(sm)
			}
		}
		r := linkRoundSample{
			TimestampMs:  sm.TimestampMs,
			SentCount:    sm.SentCount,
			SuccessCount: sm.SuccessCount,
			StatusCode:   sm.StatusCode,
			P50Ms:        p50,
			P95Ms:        sm.P95Ms,
			StdDevMs:     sm.StdDevMs,
			Rounds:       1,
		}
		if includeRaw && len(succ) > 0 {
			r.RawRTTs = succ
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].TimestampMs < out[j].TimestampMs
	})
	return out
}

// DetectNetIncidents 基于降采样前的全量样本生成权威异常区段（默认允许末尾进行中区段）。
func DetectNetIncidents(samples []model.NetProbeSample, base linkBaseline) []model.NetIncidentSpanDTO {
	return DetectNetIncidentsWithOptions(samples, base, true)
}

// DetectNetIncidentsWithOptions 为兼容既有边界单测的包装入口（固定使用 high 高灵敏档位）。
func DetectNetIncidentsWithOptions(samples []model.NetProbeSample, base linkBaseline, allowOngoing bool) []model.NetIncidentSpanDTO {
	return DetectNetIncidentsWithSensitivity(samples, base, allowOngoing, model.AnomalySensitivityHigh)
}

// DetectNetIncidentsWithSensitivity 在 downsampleNetSamples 之前基于全量样本按灵敏度档位切分权威异常区段（含 lossy）。
// 同步应用长期不可达过滤与相对常态基线的突发丢包判据；
// lossy 合并间隔 15 分钟，延迟/中断合并间隔 8 分钟，最短持续 3/4/6 分钟（按 high/medium/low；进行中区段例外），最多返回末尾 20 段。
func DetectNetIncidentsWithSensitivity(samples []model.NetProbeSample, base linkBaseline, allowOngoing bool, sensitivity model.AnomalySensitivity) []model.NetIncidentSpanDTO {
	prof := resolveAnomalySensitivityProfile(model.NormalizeAnomalySensitivity(sensitivity))
	if base.ChronicUnreachable {
		return []model.NetIncidentSpanDTO{}
	}
	pts := samplesToLinkRounds(samples, true)
	if len(pts) < 2 {
		return []model.NetIncidentSpanDTO{}
	}
	t0 := pts[0].TimestampMs
	t1 := pts[len(pts)-1].TimestampMs
	if t1 <= t0 {
		return []model.NetIncidentSpanDTO{}
	}

	dts := make([]float64, 0, len(pts)-1)
	for i := 1; i < len(pts); i++ {
		if d := pts[i].TimestampMs - pts[i-1].TimestampMs; d > 0 {
			dts = append(dts, float64(d))
		}
	}
	var medDt int64 = 15_000
	if len(dts) > 0 {
		medDt = int64(model.ExactPercentile(dts, 0.50))
	}

	isRollupGranularity := medDt >= 240_000
	effWin := linkLiveWindowMs
	effStep := int64(60_000)
	if isRollupGranularity {
		if medDt*2 > effWin {
			effWin = medDt * 2
		}
		if medDt > effStep {
			effStep = medDt
		}
		// Rollup 桶本身代表 5m/1h 内多轮聚合，还原估算轮次以通过 rounds>=2 门控
		for i := range pts {
			est := pts[i].SentCount / 10
			if est < 2 && pts[i].SentCount >= 10 {
				est = 2
			}
			if est > 1 {
				pts[i].Rounds = est
			}
		}
	} else {
		if medDt*3 > effWin {
			effWin = medDt * 3
		}
		if medDt > effStep {
			effStep = medDt
		}
	}
	lossWin := effWin
	if lossWin < linkLiveFallbackWindowMs {
		lossWin = linkLiveFallbackWindowMs
	}

	type rawSeg struct {
		startMs     int64
		endMs       int64
		state       model.LinkHealthState
		peakP50Ms   float64
		peakP95Ms   float64
		peakLossPct float64
	}
	mergeGapFor := func(a, b model.LinkHealthState) int64 {
		if a == model.LinkHealthLossy || b == model.LinkHealthLossy {
			return incidentMergeGapLossyMs
		}
		return incidentMergeGapDelayMs
	}
	findFirstBadTs := func(segRows []linkRoundSample, reasons []string, st model.LinkHealthState, fallback int64) int64 {
		for _, r := range segRows {
			if roundMatchesReasonsWithProfile(r, base, reasons, st, prof) {
				return r.TimestampMs
			}
		}
		for _, r := range segRows {
			if roundIsLatBadWithProfile(r, base, true, prof) || (r.SentCount > 0 && r.SuccessCount < r.SentCount) {
				return r.TimestampMs
			}
		}
		return fallback
	}

	var segs []rawSeg
	var cur *rawSeg
	n := len(pts)
	idxL, idxR, idxLossL := 0, 0, 0
	t := t0 + effWin
	if t > t1 {
		t = t1
	}

	var sumScratch roundSummaryScratch
	for {
		ct := t
		if ct > t1 {
			ct = t1
		}
		for idxR < n && pts[idxR].TimestampMs <= ct {
			idxR++
		}
		for idxL < idxR && pts[idxL].TimestampMs < ct-effWin {
			idxL++
		}
		for idxLossL < idxR && pts[idxLossL].TimestampMs < ct-lossWin {
			idxLossL++
		}
		segRows := pts[idxL:idxR]
		lossRows := pts[idxLossL:idxR]
		minLen := 2
		if isRollupGranularity {
			minLen = 1
		}
		if len(segRows) >= minLen {
			w := summarizeLinkRoundsWithScratch(segRows, &sumScratch)
			lossSt := buildLossEvalStats(segRows, lossRows)
			hold := cur != nil && ct-cur.endMs <= mergeGapFor(cur.state, cur.state)
			st, reasons := classifyLinkWindowWithProfile(w, lossSt, segRows, base, 0, hold, true, prof)
			if model.LinkHealthSeverity(st) >= model.LinkHealthSeverity(model.LinkHealthDegraded) {
				if cur == nil {
					stTs := findFirstBadTs(segRows, reasons, st, ct)
					cur = &rawSeg{
						startMs:     stTs,
						endMs:       ct,
						state:       st,
						peakP50Ms:   w.p50,
						peakP95Ms:   w.p95,
						peakLossPct: w.lossPct,
					}
				} else if ct-cur.endMs <= mergeGapFor(cur.state, st) {
					cur.endMs = ct
					if model.LinkHealthSeverity(st) > model.LinkHealthSeverity(cur.state) {
						cur.state = st
					}
					if w.p50 > cur.peakP50Ms {
						cur.peakP50Ms = w.p50
					}
					if w.p95 > cur.peakP95Ms {
						cur.peakP95Ms = w.p95
					}
					if w.lossPct > cur.peakLossPct {
						cur.peakLossPct = w.lossPct
					}
				} else {
					segs = append(segs, *cur)
					stTs := findFirstBadTs(segRows, reasons, st, segRows[0].TimestampMs)
					cur = &rawSeg{
						startMs:     stTs,
						endMs:       ct,
						state:       st,
						peakP50Ms:   w.p50,
						peakP95Ms:   w.p95,
						peakLossPct: w.lossPct,
					}
				}
			}
		}
		if ct >= t1 {
			break
		}
		t += effStep
	}
	if cur != nil {
		segs = append(segs, *cur)
	}
	if len(segs) == 0 {
		return []model.NetIncidentSpanDTO{}
	}

	// 二次邻段归并（避免因精确 startMs 回推或状态升级留下微小间隙碎片）
	merged := make([]rawSeg, 0, len(segs))
	for _, sg := range segs {
		if len(merged) > 0 {
			last := &merged[len(merged)-1]
			if sg.startMs-last.endMs <= mergeGapFor(last.state, sg.state) {
				if sg.endMs > last.endMs {
					last.endMs = sg.endMs
				}
				if model.LinkHealthSeverity(sg.state) > model.LinkHealthSeverity(last.state) {
					last.state = sg.state
				}
				if sg.peakP50Ms > last.peakP50Ms {
					last.peakP50Ms = sg.peakP50Ms
				}
				if sg.peakP95Ms > last.peakP95Ms {
					last.peakP95Ms = sg.peakP95Ms
				}
				if sg.peakLossPct > last.peakLossPct {
					last.peakLossPct = sg.peakLossPct
				}
				continue
			}
		}
		merged = append(merged, sg)
	}

	out := make([]model.NetIncidentSpanDTO, 0, len(merged))
	for _, sg := range merged {
		gap := mergeGapFor(sg.state, sg.state)
		ongoing := allowOngoing && (t1-sg.endMs) <= gap
		if ongoing || isRollupGranularity || (sg.endMs-sg.startMs) >= prof.incidentMinDurationMs {
			var endPtr *int64
			if !ongoing {
				e := sg.endMs
				endPtr = &e
			}
			out = append(out, model.NetIncidentSpanDTO{
				StartMs:     sg.startMs,
				EndMs:       endPtr,
				State:       sg.state,
				PeakP50Ms:   round1(sg.peakP50Ms),
				PeakP95Ms:   round1(sg.peakP95Ms),
				PeakLossPct: round1(sg.peakLossPct),
			})
		}
	}
	if len(out) > incidentMaxSpans {
		out = out[len(out)-incidentMaxSpans:]
	}
	return out
}

// --- 四层共因聚合（source > route > isp > region > target） ---

var (
	ispDisplayOrder  = map[string]int{"电信": 1, "联通": 2, "移动": 3, "教育网": 4}
	cityDisplayOrder = func() map[string]int {
		order := make(map[string]int, len(geo.ChinaProbeCities))
		for i, city := range geo.ChinaProbeCities {
			order[city.IATA] = i
		}
		return order
	}()
	scopeOrder     = map[string]int{"source": 0, "route": 1, "isp": 2, "region": 3, "target": 4}
	routeTierOrder = map[string]int{"premium": 4, "direct": 3, "transit": 2, "normal": 1}

	reSensitiveIPv4   = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	reSensitiveIPv6   = regexp.MustCompile(`(?i)(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}`)
	reSensitiveHostID = regexp.MustCompile(`\bhost_[0-9a-fA-F]{8,}\b`)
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
			if len(m) < 4 {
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

func sortUniqueISPs(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		oi, oki := ispDisplayOrder[out[i]]
		oj, okj := ispDisplayOrder[out[j]]
		if oki && okj && oi != oj {
			return oi < oj
		}
		if oki != okj {
			return oki
		}
		return out[i] < out[j]
	})
	return out
}

func sortUniqueCities(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.ToUpper(strings.TrimSpace(s))
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		oi, oki := cityDisplayOrder[out[i]]
		oj, okj := cityDisplayOrder[out[j]]
		if oki && okj && oi != oj {
			return oi < oj
		}
		if oki != okj {
			return oki
		}
		return out[i] < out[j]
	})
	return out
}

func summarizeHealthGroup(
	scope, key, label, family string,
	proto model.ProbeProtocol,
	affected []healthGroupMember,
	memberTotal int,
) model.NetHealthGroupDTO {
	memberSeen := make(map[string]struct{}, len(affected))
	memberIDs := make([]string, 0, len(affected))
	var isps, cities []string
	var liveP50s, baseP50s, ratios, jitters, losses []float64
	worst := model.LinkHealthUnknown
	bestTier := ""
	var minStart *int64
	var maxRecovered *int64

	for _, m := range affected {
		if m.MemberID != "" {
			if _, ok := memberSeen[m.MemberID]; !ok {
				memberSeen[m.MemberID] = struct{}{}
				memberIDs = append(memberIDs, m.MemberID)
			}
		}
		if m.ISP != "" {
			isps = append(isps, m.ISP)
		}
		if m.IATA != "" {
			cities = append(cities, m.IATA)
		}
		if model.LinkHealthSeverity(m.State) > model.LinkHealthSeverity(worst) {
			worst = m.State
		}
		if routeTierOrder[m.RouteTier] > routeTierOrder[bestTier] {
			bestTier = m.RouteTier
		}
		if m.LiveP50Ms > 0 {
			liveP50s = append(liveP50s, m.LiveP50Ms)
		}
		if m.BaselineP50Ms > 0 {
			baseP50s = append(baseP50s, m.BaselineP50Ms)
		}
		if m.Ratio > 0 {
			ratios = append(ratios, m.Ratio)
		}
		if m.JitterMs >= 0 && m.LiveP50Ms > 0 {
			jitters = append(jitters, m.JitterMs)
		}
		losses = append(losses, math.Max(0, m.LossPct))
		if m.StartedAtMs != nil {
			v := *m.StartedAtMs
			if minStart == nil || v < *minStart {
				cp := v
				minStart = &cp
			}
		}
		if m.RecoveredAtMs != nil {
			v := *m.RecoveredAtMs
			if maxRecovered == nil || v > *maxRecovered {
				cp := v
				maxRecovered = &cp
			}
		}
	}
	sort.Strings(memberIDs)
	if memberTotal < len(affected) {
		memberTotal = len(affected)
	}
	g := model.NetHealthGroupDTO{
		Scope:         scope,
		Key:           key,
		Label:         label,
		Family:        family,
		Protocol:      proto,
		RouteTier:     bestTier,
		ISPs:          sortUniqueISPs(isps),
		Cities:        sortUniqueCities(cities),
		State:         worst,
		Members:       memberIDs,
		AffectedCount: len(affected),
		MemberTotal:   memberTotal,
		StartedAtMs:   minStart,
	}
	if worst == model.LinkHealthRecovering {
		g.RecoveredAtMs = maxRecovered
	}
	if len(liveP50s) > 0 {
		g.LiveP50Ms = round2(model.ExactPercentile(liveP50s, 0.50))
	}
	if len(baseP50s) > 0 {
		g.BaselineP50Ms = round2(model.ExactPercentile(baseP50s, 0.50))
	}
	if len(ratios) > 0 {
		g.Ratio = round2(model.ExactPercentile(ratios, 0.50))
	}
	if len(jitters) > 0 {
		g.JitterMs = round2(model.ExactPercentile(jitters, 0.50))
	}
	if len(losses) > 0 {
		g.LossPct = round2(model.ExactPercentile(losses, 0.50))
	}
	return g
}

// BuildNetHealthGroups 按 source > route > isp > region > target 优先级执行共因归因聚合。
// 默认只吸收 state >= degraded 的异常链路（已被高层吸收的成员不重复弹出低层态势条）；
// 对未处于异常的 recovering 链路单独按同样层次归并并排在末尾，供前端展示 10 分钟恢复提示。
func BuildNetHealthGroups(members []healthGroupMember) []model.NetHealthGroupDTO {
	return buildNetHealthGroupsByTiers(members, false)
}

// buildElevatedNetHealthGroups 仅在存在 elevated（延迟升高）成员时按 route > isp > region > target 聚合，
// 供 net_health_degraded 告警规则（threshold=1）及试算预览 TopNear 复用，不改变对外 HealthGroups 横幅语义。
func buildElevatedNetHealthGroups(members []healthGroupMember) []model.NetHealthGroupDTO {
	hasElevated := false
	for _, m := range members {
		if m.State == model.LinkHealthElevated {
			hasElevated = true
			break
		}
	}
	if !hasElevated {
		return nil
	}
	return buildNetHealthGroupsByTiers(members, true)
}

func buildNetHealthGroupsByTiers(members []healthGroupMember, elevatedOnly bool) []model.NetHealthGroupDTO {
	if len(members) == 0 {
		return nil
	}
	norm := make([]healthGroupMember, len(members))
	for i, m := range members {
		fam := strings.ToLower(strings.TrimSpace(m.Family))
		if fam != "ipv6" {
			fam = "ipv4"
		}
		m.Family = fam
		m.IATA = strings.ToUpper(strings.TrimSpace(m.IATA))
		m.ISP = strings.TrimSpace(m.ISP)
		m.Region = strings.ToUpper(strings.TrimSpace(m.Region))
		m.RouteLabel = strings.TrimSpace(m.RouteLabel)
		m.RouteTier = strings.TrimSpace(m.RouteTier)
		norm[i] = m
	}

	aggregateTier := func(matchFn func(model.LinkHealthState) bool, allowSourceScope bool) []model.NetHealthGroupDTO {
		absorbed := make([]bool, len(norm))
		var groups []model.NetHealthGroupDTO

		// 1. source（源节点整机出口）：按 family 聚合
		if allowSourceScope {
			fams := []string{"ipv4", "ipv6"}
			for _, fam := range fams {
				var famIdx []int
				chinaRoutes := make(map[string]struct{})
				chinaISPs := make(map[string]struct{})
				hasAnyTrace := false
				globalTotal := 0
				globalAff := 0
				totalInFam := 0
				for i, m := range norm {
					if m.Family != fam {
						continue
					}
					totalInFam++
					if !m.IsChinaISP {
						globalTotal++
					}
					if !matchFn(m.State) {
						continue
					}
					famIdx = append(famIdx, i)
					if m.IsChinaISP {
						if m.RouteLabel != "" {
							hasAnyTrace = true
							chinaRoutes[m.RouteLabel] = struct{}{}
						}
						if m.ISP != "" {
							chinaISPs[m.ISP] = struct{}{}
						}
					} else {
						globalAff++
					}
				}
				chinaTrigger := (hasAnyTrace && len(chinaRoutes) >= 3) || (!hasAnyTrace && len(chinaISPs) >= 3)
				globalTrigger := globalTotal >= 4 && globalAff >= 4 && float64(globalAff)/float64(globalTotal) >= 0.5
				if chinaTrigger || globalTrigger {
					aff := make([]healthGroupMember, 0, len(famIdx))
					for _, idx := range famIdx {
						absorbed[idx] = true
						aff = append(aff, norm[idx])
					}
					groups = append(groups, summarizeHealthGroup(
						"source",
						"source",
						"整机出口 ("+strings.ToUpper(fam)+")",
						fam,
						"",
						aff,
						totalInFam,
					))
				}
			}
		}

		// 2. route（跨运营商共因路由）：四网按 (family, protocol, route_label) 分组
		type routeKey struct {
			fam   string
			proto model.ProbeProtocol
			label string
		}
		routeTotals := make(map[routeKey]int)
		routeAffIdx := make(map[routeKey][]int)
		var routeKeys []routeKey
		for i, m := range norm {
			if !m.IsChinaISP || m.RouteLabel == "" {
				continue
			}
			rk := routeKey{fam: m.Family, proto: m.Protocol, label: m.RouteLabel}
			if _, ok := routeTotals[rk]; !ok {
				routeKeys = append(routeKeys, rk)
			}
			routeTotals[rk]++
			if !absorbed[i] && matchFn(m.State) {
				routeAffIdx[rk] = append(routeAffIdx[rk], i)
			}
		}
		sort.Slice(routeKeys, func(i, j int) bool {
			if routeKeys[i].fam != routeKeys[j].fam {
				return routeKeys[i].fam < routeKeys[j].fam
			}
			if routeKeys[i].proto != routeKeys[j].proto {
				return routeKeys[i].proto < routeKeys[j].proto
			}
			return routeKeys[i].label < routeKeys[j].label
		})
		for _, rk := range routeKeys {
			idxs := routeAffIdx[rk]
			total := routeTotals[rk]
			if len(idxs) >= 2 && total > 0 && float64(len(idxs))/float64(total) >= 0.6 {
				aff := make([]healthGroupMember, 0, len(idxs))
				for _, idx := range idxs {
					absorbed[idx] = true
					aff = append(aff, norm[idx])
				}
				groups = append(groups, summarizeHealthGroup(
					"route",
					rk.label,
					rk.label,
					rk.fam,
					rk.proto,
					aff,
					total,
				))
			}
		}

		// 3. isp（运营商级回退）：未被 route 吸收的四网链路，按 (family, protocol, isp) 分组
		type ispKey struct {
			fam   string
			proto model.ProbeProtocol
			isp   string
		}
		ispTotals := make(map[ispKey]int)
		ispAffIdx := make(map[ispKey][]int)
		var ispKeys []ispKey
		for i, m := range norm {
			if !m.IsChinaISP || m.ISP == "" {
				continue
			}
			ik := ispKey{fam: m.Family, proto: m.Protocol, isp: m.ISP}
			if _, ok := ispTotals[ik]; !ok {
				ispKeys = append(ispKeys, ik)
			}
			ispTotals[ik]++
			if !absorbed[i] && matchFn(m.State) {
				ispAffIdx[ik] = append(ispAffIdx[ik], i)
			}
		}
		sort.Slice(ispKeys, func(i, j int) bool {
			if ispKeys[i].fam != ispKeys[j].fam {
				return ispKeys[i].fam < ispKeys[j].fam
			}
			if ispKeys[i].proto != ispKeys[j].proto {
				return ispKeys[i].proto < ispKeys[j].proto
			}
			return ispKeys[i].isp < ispKeys[j].isp
		})
		for _, ik := range ispKeys {
			idxs := ispAffIdx[ik]
			if len(idxs) >= 2 {
				aff := make([]healthGroupMember, 0, len(idxs))
				uniqRoute := ""
				sameRoute := true
				for _, idx := range idxs {
					absorbed[idx] = true
					m := norm[idx]
					aff = append(aff, m)
					if m.RouteLabel != "" {
						if uniqRoute == "" {
							uniqRoute = m.RouteLabel
						} else if uniqRoute != m.RouteLabel {
							sameRoute = false
						}
					} else {
						sameRoute = false
					}
				}
				lbl := ik.isp
				if sameRoute && uniqRoute != "" {
					lbl = ik.isp + " " + uniqRoute
				}
				groups = append(groups, summarizeHealthGroup(
					"isp",
					ik.isp,
					lbl,
					ik.fam,
					ik.proto,
					aff,
					ispTotals[ik],
				))
			}
		}

		// 4. region（全球大区级）：全球目标按 (family, region) 分组
		type regKey struct {
			fam string
			reg string
		}
		regTotals := make(map[regKey]int)
		regAffIdx := make(map[regKey][]int)
		var regKeys []regKey
		for i, m := range norm {
			if m.IsChinaISP || m.Region == "" {
				continue
			}
			rk := regKey{fam: m.Family, reg: m.Region}
			if _, ok := regTotals[rk]; !ok {
				regKeys = append(regKeys, rk)
			}
			regTotals[rk]++
			if !absorbed[i] && matchFn(m.State) {
				regAffIdx[rk] = append(regAffIdx[rk], i)
			}
		}
		sort.Slice(regKeys, func(i, j int) bool {
			if regKeys[i].fam != regKeys[j].fam {
				return regKeys[i].fam < regKeys[j].fam
			}
			return regKeys[i].reg < regKeys[j].reg
		})
		for _, rk := range regKeys {
			idxs := regAffIdx[rk]
			total := regTotals[rk]
			if len(idxs) >= 2 && total > 0 && float64(len(idxs))/float64(total) >= 0.5 {
				aff := make([]healthGroupMember, 0, len(idxs))
				for _, idx := range idxs {
					absorbed[idx] = true
					aff = append(aff, norm[idx])
				}
				groups = append(groups, summarizeHealthGroup(
					"region",
					rk.reg,
					rk.reg,
					rk.fam,
					"",
					aff,
					total,
				))
			}
		}

		// 5. target（单点独立异常）
		for i, m := range norm {
			if absorbed[i] || !matchFn(m.State) {
				continue
			}
			lbl := strings.TrimSpace(m.Label)
			if lbl == "" {
				lbl = m.MemberID
			}
			groups = append(groups, summarizeHealthGroup(
				"target",
				m.MemberID,
				lbl,
				m.Family,
				m.Protocol,
				[]healthGroupMember{m},
				1,
			))
		}
		return groups
	}

	sortGroups := func(list []model.NetHealthGroupDTO) {
		sort.Slice(list, func(i, j int) bool {
			si, sj := scopeOrder[list[i].Scope], scopeOrder[list[j].Scope]
			if si != sj {
				return si < sj
			}
			vi, vj := model.LinkHealthSeverity(list[i].State), model.LinkHealthSeverity(list[j].State)
			if vi != vj {
				return vi > vj
			}
			if list[i].AffectedCount != list[j].AffectedCount {
				return list[i].AffectedCount > list[j].AffectedCount
			}
			if list[i].Family != list[j].Family {
				return list[i].Family < list[j].Family
			}
			if list[i].Protocol != list[j].Protocol {
				return list[i].Protocol < list[j].Protocol
			}
			return list[i].Key < list[j].Key
		})
	}

	if elevatedOnly {
		elevated := aggregateTier(func(st model.LinkHealthState) bool {
			return st == model.LinkHealthElevated
		}, false)
		sortGroups(elevated)
		if len(elevated) == 0 {
			return nil
		}
		return elevated
	}

	active := aggregateTier(func(st model.LinkHealthState) bool {
		return model.LinkHealthSeverity(st) >= model.LinkHealthSeverity(model.LinkHealthDegraded)
	}, true)
	recovering := aggregateTier(func(st model.LinkHealthState) bool {
		return st == model.LinkHealthRecovering
	}, false)

	sortGroups(active)
	sortGroups(recovering)

	out := make([]model.NetHealthGroupDTO, 0, len(active)+len(recovering))
	out = append(out, active...)
	out = append(out, recovering...)
	if len(out) == 0 {
		return nil
	}
	return out
}

// inferChinaISP 兜底推断中国四网目标的运营商名称。
func inferChinaISP(t model.NetProbeTarget) string {
	if s := strings.TrimSpace(t.ISP); s != "" {
		return s
	}
	id := strings.ToLower(t.ID)
	name := t.Name
	switch {
	case strings.Contains(id, "-4134") || strings.Contains(name, "电信"):
		return "电信"
	case strings.Contains(id, "-4837") || strings.Contains(name, "联通"):
		return "联通"
	case strings.Contains(id, "-9808") || strings.Contains(name, "移动"):
		return "移动"
	case strings.Contains(id, "-4538") || strings.Contains(name, "教育"):
		return "教育网"
	default:
		return ""
	}
}

// --- Service 级双缓存：24h 基线缓存（5m TTL + per-host keyedSingleflight）与脱敏路由途经点缓存（5m TTL + per-host gen / epoch + singleflight） ---

func (s *Service) hostTraceGenValue(hostID string) uint64 {
	if s == nil || hostID == "" {
		return 0
	}
	if v, ok := s.hostTraceGen.Load(hostID); ok {
		return v.(*atomic.Uint64).Load()
	}
	return 0
}

// InvalidateHostTraceCache 仅递增并清除单个源主机的脱敏路由途经点缓存，避免波及其他节点。
func (s *Service) InvalidateHostTraceCache(hostID string) {
	if s == nil || hostID == "" {
		return
	}
	v, _ := s.hostTraceGen.LoadOrStore(hostID, new(atomic.Uint64))
	v.(*atomic.Uint64).Add(1)
	s.traceWpMu.Lock()
	delete(s.traceWpCache, hostID)
	s.traceWpMu.Unlock()
}

func (s *Service) invalidateHostBaselineCache(hostID string) {
	if s == nil || hostID == "" {
		return
	}
	s.baselineMu.Lock()
	delete(s.baselineCache, hostID)
	s.baselineMu.Unlock()
}

func (s *Service) invalidateHostHealthCaches(hostID string) {
	s.invalidateHostBaselineCache(hostID)
	s.InvalidateHostTraceCache(hostID)
}

func (s *Service) invalidateHealthCaches() {
	s.baselineMu.Lock()
	if s.baselineCache != nil {
		clear(s.baselineCache)
	}
	s.baselineMu.Unlock()

	s.traceWpEpoch.Add(1)
	s.traceWpMu.Lock()
	if s.traceWpCache != nil {
		clear(s.traceWpCache)
	}
	s.traceWpMu.Unlock()
}

func (s *Service) getHostBaselines(sourceHostID string, nowMs int64) *cachedHostBaselines {
	if s == nil || s.Metrics == nil || strings.TrimSpace(sourceHostID) == "" {
		return nil
	}
	s.baselineMu.RLock()
	if ent, ok := s.baselineCache[sourceHostID]; ok && time.Since(ent.cachedAt) < linkBaselineCacheTTL {
		s.baselineMu.RUnlock()
		return ent
	}
	s.baselineMu.RUnlock()

	res, _ := s.baselineFlight.Do(sourceHostID, func() (*cachedHostBaselines, error) {
		// double-check
		s.baselineMu.RLock()
		if ent, ok := s.baselineCache[sourceHostID]; ok && time.Since(ent.cachedAt) < linkBaselineCacheTTL {
			s.baselineMu.RUnlock()
			return ent, nil
		}
		s.baselineMu.RUnlock()

		rows, err := s.Metrics.QueryHostNetRollup5m(sourceHostID, nil, nowMs-linkBaselineWindowMs, nowMs)
		if err != nil {
			return nil, err
		}
		grouped := make(map[linkKey][]storage.NetRollup5mBucket)
		for _, b := range rows {
			k := makeLinkKey(b.TargetID, b.Protocol, b.Family, b.RouteMode, b.RelayHostID)
			grouped[k] = append(grouped[k], b)
		}
		byKey := make(map[linkKey]cachedLinkBaseline, len(grouped))
		for k, bs := range grouped {
			byKey[k] = cachedLinkBaseline{
				baseline: ComputeLinkBaseline(bs, nowMs),
				buckets:  bs,
			}
		}
		ent := &cachedHostBaselines{
			byKey:    byKey,
			cachedAt: time.Now(),
			nowMs:    nowMs,
		}
		s.baselineMu.Lock()
		if s.baselineCache == nil {
			s.baselineCache = make(map[string]*cachedHostBaselines)
		}
		if len(s.baselineCache) >= maxHealthCacheHosts {
			for k, v := range s.baselineCache {
				if time.Since(v.cachedAt) >= linkBaselineCacheTTL {
					delete(s.baselineCache, k)
				}
			}
			if len(s.baselineCache) >= maxHealthCacheHosts {
				clear(s.baselineCache)
			}
		}
		s.baselineCache[sourceHostID] = ent
		s.baselineMu.Unlock()
		return ent, nil
	})
	return res
}

func lookupHostBaselineFromCache(hb *cachedHostBaselines, targetID, protocol, family, routeMode, relayHostID string) (linkBaseline, []storage.NetRollup5mBucket) {
	if hb == nil || len(hb.byKey) == 0 {
		return linkBaseline{Source: "insufficient"}, nil
	}
	origRouteMode := routeMode
	if routeMode == "" {
		routeMode = string(model.RouteDirect)
	}
	exact := makeLinkKey(targetID, model.ProbeProtocol(protocol), family, model.ProbeRouteMode(routeMode), relayHostID)
	if clb, ok := hb.byKey[exact]; ok {
		return clb.baseline, clb.buckets
	}
	// 仅当调用方省略可选维度（或传入非小写维度名）时才回退扫描，绝不在明确指定全部维度时错配其他线路基线。
	if targetID != "" && protocol != "" && family != "" && origRouteMode != "" &&
		protocol == strings.ToLower(protocol) && family == strings.ToLower(family) && origRouteMode == strings.ToLower(origRouteMode) {
		return linkBaseline{Source: "insufficient"}, nil
	}
	for _, clb := range hb.byKey {
		if len(clb.buckets) == 0 {
			continue
		}
		b0 := clb.buckets[0]
		if targetID != "" && b0.TargetID != targetID {
			continue
		}
		if b0.RelayHostID != relayHostID {
			continue
		}
		if protocol != "" && !strings.EqualFold(string(b0.Protocol), protocol) {
			continue
		}
		if family != "" && !strings.EqualFold(b0.Family, family) {
			continue
		}
		if !strings.EqualFold(string(b0.RouteMode), routeMode) {
			continue
		}
		return clb.baseline, clb.buckets
	}
	return linkBaseline{Source: "insufficient"}, nil
}

func (s *Service) lookupHostBaseline(sourceHostID, targetID, protocol, family, routeMode, relayHostID string, nowMs int64) (linkBaseline, []storage.NetRollup5mBucket) {
	hb := s.getHostBaselines(sourceHostID, nowMs)
	return lookupHostBaselineFromCache(hb, targetID, protocol, family, routeMode, relayHostID)
}

// getHostTraceSummaries 返回某观测源最新成功中国四网路由的脱敏摘要与途经点（5m TTL + per-host gen/epoch/Meta.TraceGen 联合键 + singleflight）。
func (s *Service) getHostTraceSummaries(srcHost model.Host) map[string]cachedTraceSummary {
	if s == nil || s.Meta == nil || strings.TrimSpace(srcHost.ID) == "" {
		return nil
	}
	metaGen := s.Meta.TraceGen()
	epoch := s.traceWpEpoch.Load()
	hostGen := s.hostTraceGenValue(srcHost.ID)
	s.traceWpMu.RLock()
	if ent, ok := s.traceWpCache[srcHost.ID]; ok &&
		ent.metaGen == metaGen &&
		ent.epoch == epoch &&
		ent.hostGen == hostGen &&
		ent.srcLat == srcHost.Lat &&
		ent.srcLon == srcHost.Lon &&
		time.Since(ent.cachedAt) < traceWaypointCacheTTL {
		s.traceWpMu.RUnlock()
		return ent.byKey
	}
	s.traceWpMu.RUnlock()

	flightKey := fmt.Sprintf("%s|%d|%d|%d|%.6f|%.6f", srcHost.ID, metaGen, epoch, hostGen, srcHost.Lat, srcHost.Lon)
	res, _ := s.traceWpFlight.Do(flightKey, func() (map[string]cachedTraceSummary, error) {
		s.traceWpMu.RLock()
		if ent, ok := s.traceWpCache[srcHost.ID]; ok &&
			ent.metaGen == metaGen &&
			ent.epoch == epoch &&
			ent.hostGen == hostGen &&
			ent.srcLat == srcHost.Lat &&
			ent.srcLon == srcHost.Lon &&
			time.Since(ent.cachedAt) < traceWaypointCacheTTL {
			s.traceWpMu.RUnlock()
			return ent.byKey, nil
		}
		s.traceWpMu.RUnlock()

		byKey := make(map[string]cachedTraceSummary)
		geoOverrides, _ := s.Meta.GetIPGeoOverrideMap()
		if traces, err := s.Meta.ListLatestSuccessNetTraces(srcHost.ID); err == nil {
			for _, tr := range traces {
				if !tr.Success {
					continue
				}
				fam := strings.ToLower(strings.TrimSpace(tr.Family))
				if fam != "ipv6" {
					fam = "ipv4"
				}
				var wps []geo.TraceWaypoint
				if len(tr.Hops) > 0 {
					hops := model.ApplyIPGeoOverrides(tr.Hops, geoOverrides)
					wps = model.ExtractTraceWaypoints(srcHost.Lat, srcHost.Lon, tr.IATA, hops)
				}
				k := fam + "|" + strings.ToUpper(strings.TrimSpace(tr.IATA)) + "|" + strings.TrimSpace(tr.ISP)
				byKey[k] = cachedTraceSummary{
					public:      newPublicChinaTraceSummary(tr, wps),
					RouteLabel:  tr.RouteLabel,
					RoutePath:   tr.RoutePath,
					RouteDetail: tr.RouteDetail,
					RouteTier:   tr.RouteTier,
					HopCount:    tr.HopCount,
					Waypoints:   wps,
					CollectedAt: tr.CollectedAt,
				}
			}
		}

		if s.Meta.TraceGen() == metaGen && s.traceWpEpoch.Load() == epoch && s.hostTraceGenValue(srcHost.ID) == hostGen {
			s.traceWpMu.Lock()
			if s.Meta.TraceGen() == metaGen && s.traceWpEpoch.Load() == epoch && s.hostTraceGenValue(srcHost.ID) == hostGen {
				if s.traceWpCache == nil {
					s.traceWpCache = make(map[string]*cachedHostTraces)
				}
				if len(s.traceWpCache) >= maxHealthCacheHosts {
					clear(s.traceWpCache)
				}
				s.traceWpCache[srcHost.ID] = &cachedHostTraces{
					byKey:    byKey,
					metaGen:  metaGen,
					epoch:    epoch,
					hostGen:  hostGen,
					srcLat:   srcHost.Lat,
					srcLon:   srcHost.Lon,
					cachedAt: time.Now(),
				}
			}
			s.traceWpMu.Unlock()
		}
		return byKey, nil
	})
	return res
}

// getNetworkProbeSettingsOrDefault 读取平台网络探测策略；Meta 不可用或出错时按安全默认（anomaly_premium_three_isp_only=true, anomaly_sensitivity="medium"）兜底。
func (s *Service) getNetworkProbeSettingsOrDefault() model.NetworkProbeSettings {
	def := model.NetworkProbeSettings{
		AnomalyPremiumThreeISPOnly: true,
		AnomalySensitivity:         model.AnomalySensitivityMedium,
	}
	if s == nil || s.Meta == nil {
		return def
	}
	cfg, err := s.Meta.GetNetworkProbeSettings()
	if err != nil {
		return def
	}
	cfg.AnomalySensitivity = model.NormalizeAnomalySensitivity(cfg.AnomalySensitivity)
	return cfg
}

func (s *Service) isSeriesLinkAlertEligibleWithHints(
	sourceHostID, targetID, family string,
	probeSettings model.NetworkProbeSettings,
	tgtHint *model.NetProbeTarget,
	hostHint *model.Host,
) bool {
	if !probeSettings.AnomalyPremiumThreeISPOnly {
		return true
	}
	if s == nil || s.Meta == nil || strings.TrimSpace(sourceHostID) == "" || strings.TrimSpace(targetID) == "" {
		return false
	}
	tgt := tgtHint
	if tgt == nil {
		if found, ok := s.LookupNetProbeTarget(targetID); ok && found.SourceHostID == sourceHostID {
			tgt = found
		}
	}
	if tgt == nil || !model.IsChinaISPTarget(*tgt) {
		return false
	}
	ispName := inferChinaISP(*tgt)
	iata := strings.ToUpper(strings.TrimSpace(tgt.IATA))
	if ispName == "" || iata == "" {
		return false
	}
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == "" {
		fam = strings.ToLower(strings.TrimSpace(tgt.AddressFamily))
	}
	if fam != "ipv6" {
		fam = "ipv4"
	}
	srcHost := hostHint
	if srcHost == nil || srcHost.ID != sourceHostID {
		fetched, err := s.Meta.GetHost(sourceHostID)
		if err != nil || fetched == nil {
			return false
		}
		srcHost = fetched
	}
	traces := s.getHostTraceSummaries(*srcHost)
	tr, ok := traces[fam+"|"+iata+"|"+ispName]
	if !ok {
		return false
	}
	return IsPremiumThreeISPLink(tgt.Category, tgt.Region, ispName, tr.RouteTier)
}

// GetNetworkSeriesWithMeta 返回管理端带 24h 基线与权威异常区段的延迟序列包络（incidents 在降采样前基于全量样本计算）。
func (s *Service) GetNetworkSeriesWithMeta(querySrcID, targetID, protocol, family, routeMode string, fromMs, toMs int64, maxPoints int) (*model.NetSeriesMetaDTO, error) {
	return s.getNetworkSeriesWithMetaHints(querySrcID, targetID, protocol, family, routeMode, fromMs, toMs, maxPoints, time.Now().UTC().UnixMilli(), s.getNetworkProbeSettingsOrDefault(), nil, nil)
}

func (s *Service) getNetworkSeriesWithMetaHints(
	querySrcID, targetID, protocol, family, routeMode string,
	fromMs, toMs int64,
	maxPoints int,
	nowMs int64,
	probeSettings model.NetworkProbeSettings,
	tgtHint *model.NetProbeTarget,
	hostHint *model.Host,
) (*model.NetSeriesMetaDTO, error) {
	if maxPoints <= 0 {
		maxPoints = 1500
	}
	var (
		preBase     linkBaseline
		preEligible bool
		preChecked  bool
	)
	if targetID != "" && !strings.HasPrefix(targetID, "diag_") {
		preBase, _ = s.lookupHostBaseline(querySrcID, targetID, protocol, family, routeMode, "", nowMs)
		preEligible = s.isSeriesLinkAlertEligibleWithHints(querySrcID, targetID, family, probeSettings, tgtHint, hostHint)
		preChecked = true
		if preBase.Source != "insufficient" && !preEligible {
			sampled, err := s.Metrics.QueryNetProbeSeries(querySrcID, targetID, protocol, family, routeMode, fromMs, toMs, maxPoints)
			if err != nil {
				return nil, err
			}
			return buildFastNetworkSeriesMeta(sampled, preBase), nil
		}
	}
	full, err := s.Metrics.QueryNetProbeSeriesFull(querySrcID, targetID, protocol, family, routeMode, fromMs, toMs)
	if err != nil {
		return nil, err
	}
	return s.buildNetworkSeriesMetaFromFull(querySrcID, targetID, protocol, family, routeMode, toMs, maxPoints, nowMs, probeSettings, tgtHint, hostHint, preChecked, preBase, preEligible, full), nil
}

func buildFastNetworkSeriesMeta(sampled []model.NetProbeSample, preBase linkBaseline) *model.NetSeriesMetaDTO {
	meta := &model.NetSeriesMetaDTO{
		Samples: []model.NetProbeSample{},
	}
	for i := range sampled {
		sampled[i].RawSamplesBlob = nil
	}
	if sampled != nil {
		meta.Samples = sampled
	}
	if preBase.Source != "" {
		meta.BaselineSource = preBase.Source
	}
	if preBase.P50Ms > 0 {
		meta.BaselineP50Ms = round2(preBase.P50Ms)
		meta.BaselineMADMs = round2(preBase.MADMs)
		meta.BaselineJitterMs = round2(preBase.JitterMs)
		meta.BaselineLossPct = round2(preBase.LossPct)
	}
	return meta
}

func (s *Service) buildNetworkSeriesMetaFromFull(
	querySrcID, targetID, protocol, family, routeMode string,
	toMs int64,
	maxPoints int,
	nowMs int64,
	probeSettings model.NetworkProbeSettings,
	tgtHint *model.NetProbeTarget,
	hostHint *model.Host,
	preChecked bool,
	preBase linkBaseline,
	preEligible bool,
	full []model.NetProbeSample,
) *model.NetSeriesMetaDTO {
	meta := &model.NetSeriesMetaDTO{
		Samples:   []model.NetProbeSample{},
		Incidents: []model.NetIncidentSpanDTO{},
	}
	effTarget := targetID
	effProto := protocol
	effFam := family
	effRoute := routeMode
	effRelay := ""
	singleTarget := effTarget != ""
	if len(full) > 0 {
		first := full[0]
		if effTarget == "" {
			effTarget = first.TargetID
			singleTarget = true
			for i := 1; i < len(full); i++ {
				if full[i].TargetID != effTarget {
					singleTarget = false
					break
				}
			}
		}
		if singleTarget {
			if effProto == "" {
				effProto = string(first.Protocol)
			}
			if effFam == "" {
				effFam = first.Family
			}
			if effRoute == "" {
				effRoute = string(first.RouteMode)
			}
			effRelay = first.RelayHostID
		}
	}

	if singleTarget && effTarget != "" && !strings.HasPrefix(effTarget, "diag_") {
		var base linkBaseline
		if preChecked && effTarget == targetID && effRelay == "" && preBase.Source != "insufficient" {
			base = preBase
		} else {
			base, _ = s.lookupHostBaseline(querySrcID, effTarget, effProto, effFam, effRoute, effRelay, nowMs)
		}
		if base.Source == "insufficient" && len(full) > 0 {
			if fb := ComputeLinkBaseline(buildRollup5mFromSamples(full), nowMs); fb.Source != "insufficient" || (fb.ChronicUnreachable && !base.ChronicUnreachable) {
				base = fb
			}
		}
		if base.Source != "" {
			meta.BaselineSource = base.Source
		}
		if base.P50Ms > 0 {
			meta.BaselineP50Ms = round2(base.P50Ms)
			meta.BaselineMADMs = round2(base.MADMs)
			meta.BaselineJitterMs = round2(base.JitterMs)
			meta.BaselineLossPct = round2(base.LossPct)
		}
		eligible := preEligible
		if !preChecked || effTarget != targetID || (family == "" && effFam != "") {
			eligible = s.isSeriesLinkAlertEligibleWithHints(querySrcID, effTarget, effFam, probeSettings, tgtHint, hostHint)
		}
		if eligible {
			allowOngoing := toMs >= nowMs-10*60*1000
			meta.Incidents = DetectNetIncidentsWithSensitivity(full, base, allowOngoing, probeSettings.AnomalySensitivity)
		} else {
			meta.Incidents = nil
		}
	}

	sampled := storage.DownsampleNetSamples(full, maxPoints)
	for i := range sampled {
		sampled[i].RawSamplesBlob = nil
	}
	if sampled != nil {
		meta.Samples = sampled
	}
	return meta
}
