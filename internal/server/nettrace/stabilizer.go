package nettrace

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"hostmoon/pkg/model"
)

const (
	// MaxConsecutiveHold 为缺跳保态的连续上限：连续 3 次沿用前序状态后，第 4 次仍缺失关键 ASN 则放行切换。
	MaxConsecutiveHold = 3
	// MaxConsecutiveHopOrderHold 为多路径同 ASN 集合顺位波动的连续保态上限：防主路权重永久偏移。
	MaxConsecutiveHopOrderHold = 5
	// stabilizeHistoryFetchLimit 每次追踪对比读取的最近历史记录条数（含失败记录过滤余量）。
	stabilizeHistoryFetchLimit = 10
	// stabilizeMaxBaseRecords 构造基准集合时最多回溯的真实非保态同段记录数。
	stabilizeMaxBaseRecords = 5
	// stabilizeRTTMinTolMs RTT 一致性绝对容忍下限（ms）。
	stabilizeRTTMinTolMs = 35.0
	// stabilizeRTTRelTol RTT 一致性相对容忍比例（±45%）。
	stabilizeRTTRelTol = 0.45

	stabilizeNoteMarkerGap      = "（部分跳点无回复，沿用前序状态"
	stabilizeNoteMarkerBlank    = "（多数跳点无回复，沿用前序状态"
	stabilizeNoteMarkerHopOrder = "（多路径同 ASN 集合顺位波动，沿用前序状态"
)

// chinaCoreBackboneASNs 定义中国四网核心跨境/骨干 ASN（全部作为关键路由证据，不可被省网叶规则排除）。
var chinaCoreBackboneASNs = map[string]struct{}{
	"23764": {}, // CTGNet (AS64079 规范映射至此)
	"4809":  {}, // CN2 (59.43)
	"4134":  {}, // ChinaNet / 163 (202.97)
	"10099": {}, // CUG / CUP
	"9929":  {}, // CUII / 9929
	"4837":  {}, // CHINA169 / 4837
	"58807": {}, // CMIN2
	"58453": {}, // CMI
	"9808":  {}, // CMNET
	"4538":  {}, // CERNET
	"23910": {}, // CERNET2
}

// cmProvincialASNs / cernetLeafASNs 与 ctProvincialASNs / cuProvincialASNs 共同组成国内省网/接入叶 ASN，
// 仅在排除无意义末端接入变化时使用，不覆盖核心骨干 ASN。
var cmProvincialASNs = map[string]struct{}{
	"24400": {}, "56040": {}, "56041": {}, "56046": {}, "56048": {},
}

var cernetLeafASNs = map[string]struct{}{
	"24348": {}, "24364": {}, "45576": {},
}

// StabilizeResult 描述单次路由分类保态评估结果。
type StabilizeResult struct {
	Held        bool
	Kind        string   // 缺跳、空路径或多路径顺位波动
	HoldStreak  int      // 若 Held=true，表示本次沿用后的连续保态次数（1..Max）
	MissingASNs []string // 缺失的关键 ASN（如 ["AS4809"]）
	Reason      string   // 便于日志与测试断言的简短原因
}

// canonicalTraceASN 规范化 ASN 并将同属一网的内网/别名 ASN 合并（AS64079 -> AS23764）。
func canonicalTraceASN(raw string) string {
	asn := normalizeASN(raw)
	if asn == "64079" {
		return "23764"
	}
	return asn
}

func inferHopCanonicalASN(h model.TraceHop) string {
	if asn := canonicalTraceASN(h.ASN); asn != "" {
		return asn
	}
	ip := strings.TrimSpace(h.IP)
	if ip == "" || isPrivateOrSpecialIP(ip) {
		return ""
	}
	switch {
	case ipInCIDR(ip, cidrCTGNetV6):
		return "23764"
	case ipInCIDR(ip, cidrCN2):
		return "4809"
	case ipInCIDR(ip, cidr163):
		return "4134"
	case ipInCIDR(ip, cidr9929A) || ipInCIDR(ip, cidr9929B) || ipInCIDR(ip, cidr9929C):
		return "9929"
	case ipInCIDR(ip, cidr4837):
		return "4837"
	case ipInCIDR(ip, cidrCMI):
		return "58453"
	case ipInCIDR(ip, cidrCMNET1) || ipInCIDR(ip, cidrCMNET2):
		return "9808"
	case ipInCIDR(ip, cidrCER2v6):
		return "23910"
	case ipInCIDR(ip, cidrCERNET) || ipInCIDR(ip, cidrCERNET6):
		return "4538"
	default:
		return ""
	}
}

func isKeyRouteASN(asn string) bool {
	if asn == "" {
		return false
	}
	if _, ok := chinaCoreBackboneASNs[asn]; ok {
		return true
	}
	_, isT1 := tier1ASNs[asn]
	return isT1
}

func isIXPRouteASN(asn string) bool {
	_, ok := ixpASNs[asn]
	return ok
}

func isDomesticProvincialASN(asn string) bool {
	if _, ok := ctProvincialASNs[asn]; ok {
		return true
	}
	if _, ok := cuProvincialASNs[asn]; ok {
		return true
	}
	if _, ok := cmProvincialASNs[asn]; ok {
		return true
	}
	_, ok := cernetLeafASNs[asn]
	return ok
}

type traceHopFeatures struct {
	maxTTL        int
	hasTimeout    bool
	timeoutTTLs   map[int]bool
	repliedTTLs   map[int]bool
	allASNs       map[string]bool
	nonLeafASNs   map[string]bool
	keyASNs       map[string]bool
	asnTTLs       map[string][]int
	asnMaxTTL     map[string]int
	asnBestRTTMs  map[string]float64
	originASN     string
	terminalASN   string
	publicHopTTLs int
}

func extractTraceHopFeatures(hops []model.TraceHop) traceHopFeatures {
	f := traceHopFeatures{
		timeoutTTLs:  make(map[int]bool),
		repliedTTLs:  make(map[int]bool),
		allASNs:      make(map[string]bool),
		nonLeafASNs:  make(map[string]bool),
		keyASNs:      make(map[string]bool),
		asnTTLs:      make(map[string][]int),
		asnMaxTTL:    make(map[string]int),
		asnBestRTTMs: make(map[string]float64),
	}
	pubTTLs := make(map[int]bool)
	firstCNTTL := -1
	lastPubTTL := -1
	lastPubASN := ""

	for _, h := range hops {
		if h.TTL > f.maxTTL {
			f.maxTTL = h.TTL
		}
		if h.Timeout {
			f.hasTimeout = true
			if h.TTL > 0 {
				f.timeoutTTLs[h.TTL] = true
			}
			continue
		}
		if h.TTL > 0 {
			f.repliedTTLs[h.TTL] = true
		}
		if isPrivateOrSpecialIP(h.IP) {
			continue
		}
		if h.TTL > 0 {
			pubTTLs[h.TTL] = true
		}
		asn := inferHopCanonicalASN(h)
		if asn == "" {
			continue
		}
		if _, isCN := chinaCoreBackboneASNs[asn]; (isCN || isDomesticProvincialASN(asn)) && firstCNTTL < 0 {
			firstCNTTL = h.TTL
		}
		if h.TTL >= lastPubTTL {
			lastPubTTL = h.TTL
			lastPubASN = asn
		}
		f.allASNs[asn] = true
		if h.TTL > 0 {
			ttls := f.asnTTLs[asn]
			if !slices.Contains(ttls, h.TTL) {
				f.asnTTLs[asn] = append(ttls, h.TTL)
			}
			if h.TTL > f.asnMaxTTL[asn] {
				f.asnMaxTTL[asn] = h.TTL
			}
		}
		if h.RTTMs > 0 {
			if prev, ok := f.asnBestRTTMs[asn]; !ok || h.RTTMs < prev {
				f.asnBestRTTMs[asn] = h.RTTMs
			}
		}
		if isKeyRouteASN(asn) {
			f.keyASNs[asn] = true
		}
	}
	f.publicHopTTLs = len(pubTTLs)

	// 识别源机房 originASN（与 classifier.go 保持一致：进入国内前的首个非骨干/非 Tier-1/非 IXP 公网 ASN）
	for _, h := range hops {
		if h.Timeout || isPrivateOrSpecialIP(h.IP) {
			continue
		}
		if firstCNTTL >= 0 && h.TTL >= firstCNTTL {
			break
		}
		asn := inferHopCanonicalASN(h)
		if asn == "" {
			continue
		}
		if !isKeyRouteASN(asn) && !isIXPRouteASN(asn) && !isDomesticProvincialASN(asn) {
			f.originASN = asn
		}
		break
	}

	// 末端目标叶 ASN（仅排除非核心骨干/非 Tier-1/非 IXP 的终点本地 ASN，如目标 IDC/接入 ASN）
	if lastPubASN != "" && !isKeyRouteASN(lastPubASN) && !isIXPRouteASN(lastPubASN) {
		f.terminalASN = lastPubASN
	}

	for asn := range f.allASNs {
		if isKeyRouteASN(asn) || isIXPRouteASN(asn) {
			f.nonLeafASNs[asn] = true
			continue
		}
		if asn == f.originASN || asn == f.terminalASN || isDomesticProvincialASN(asn) {
			continue
		}
		// 其余第三方过境 ASN（如 AS8888 / transitASNs / 区域中转商）全部保留，防新增绕路过境被掩盖
		f.nonLeafASNs[asn] = true
	}
	return f
}

// isTraceComparable 检查两条追踪记录是否指向同一端点、同一协议且解析 IP 可比。
func isTraceComparable(prev, curr model.NetTraceRecord) bool {
	if !prev.Success {
		return false
	}
	if prev.TargetAddr != curr.TargetAddr || prev.Protocol != curr.Protocol ||
		(prev.TargetPort != 0 && curr.TargetPort != 0 && prev.TargetPort != curr.TargetPort) {
		return false
	}
	if prev.ResolvedIP != "" && curr.ResolvedIP != "" && prev.ResolvedIP != curr.ResolvedIP {
		return false
	}
	return true
}

// stripStabilizeNote 移除 RouteDetail 尾部已有的保态括号说明，防止连续多次保态重复叠加。
func stripStabilizeNote(detail string) string {
	s := strings.TrimSpace(detail)
	for _, marker := range []string{stabilizeNoteMarkerGap, stabilizeNoteMarkerBlank, stabilizeNoteMarkerHopOrder} {
		if idx := strings.Index(s, marker); idx >= 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	return s
}

func stabilizedRecordKind(r model.NetTraceRecord) string {
	detail := strings.TrimSpace(r.RouteDetail)
	if strings.Contains(detail, stabilizeNoteMarkerHopOrder) {
		return "hop_reorder"
	}
	if strings.Contains(detail, stabilizeNoteMarkerBlank) {
		return "blank_trace"
	}
	if strings.Contains(detail, stabilizeNoteMarkerGap) {
		return "missing_hop"
	}
	if len(r.Hops) == 0 || strings.TrimSpace(r.RouteLabel) == "" {
		return ""
	}
	// 零 schema 改动兜底：使用只读副本重算原始分类，若与持久化 RouteLabel 不一致则视为历史保态记录
	hopsCopy := slices.Clone(r.Hops)
	rawCls := ClassifyRoute(hopsCopy, r.ISP)
	if rawCls.RouteLabel != "" && !strings.EqualFold(strings.TrimSpace(rawCls.RouteLabel), strings.TrimSpace(r.RouteLabel)) {
		return "missing_hop"
	}
	return ""
}

func medianPositiveFloat64(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, 0, len(vals))
	for _, v := range vals {
		if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
			cp = append(cp, v)
		}
	}
	if len(cp) == 0 {
		return 0
	}
	sort.Float64s(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2.0
}

func rttWithinTolerance(baseRTT, currRTT float64) bool {
	if baseRTT <= 0 || currRTT <= 0 {
		return true
	}
	tol := math.Max(stabilizeRTTMinTolMs, baseRTT*stabilizeRTTRelTol)
	return math.Abs(currRTT-baseRTT) <= tol
}

func checkRTTConsistency(realBase []model.NetTraceRecord, latestBaseFeat, currFeat traceHopFeatures, currFinalRTT float64) bool {
	baseFinals := make([]float64, 0, len(realBase))
	for _, r := range realBase {
		if r.FinalRTTMs > 0 {
			baseFinals = append(baseFinals, r.FinalRTTMs)
		}
	}
	if medBase := medianPositiveFloat64(baseFinals); medBase > 0 && currFinalRTT > 0 {
		return rttWithinTolerance(medBase, currFinalRTT)
	}
	// 无末端 FinalRTTMs 时回退到 TTL 最大的共同锚点 ASN 对比 RTT
	bestTTL := -1
	bestASN := ""
	for asn, bRTT := range latestBaseFeat.asnBestRTTMs {
		if bRTT <= 0 {
			continue
		}
		if cRTT, ok := currFeat.asnBestRTTMs[asn]; !ok || cRTT <= 0 {
			continue
		}
		ttl := latestBaseFeat.asnMaxTTL[asn]
		if ttl > bestTTL || (ttl == bestTTL && asn < bestASN) {
			bestTTL = ttl
			bestASN = asn
		}
	}
	if bestASN != "" {
		return rttWithinTolerance(latestBaseFeat.asnBestRTTMs[bestASN], currFeat.asnBestRTTMs[bestASN])
	}
	return true
}

func hasGapAroundHistoricalTTLs(histTTLs []int, curr traceHopFeatures) bool {
	if len(histTTLs) == 0 {
		return false
	}
	for _, ttl := range histTTLs {
		if ttl <= 0 {
			continue
		}
		// 追踪在历史出现 TTL 之前已截断终止
		if curr.maxTTL > 0 && ttl > curr.maxTTL {
			return true
		}
		lo := ttl - 1
		if lo < 1 {
			lo = 1
		}
		hi := ttl + 1
		for t := lo; t <= hi; t++ {
			if curr.maxTTL > 0 && t > curr.maxTTL {
				return true
			}
			if curr.timeoutTTLs[t] || !curr.repliedTTLs[t] {
				return true
			}
		}
	}
	return false
}

// StabilizeRouteClassification 执行通用 5 条「部分跳无回复 / 多路径同集合顺位抖动」保态评估。
//
// 输入：
//   - curr：本次刚完成 ClassifyRoute 的成功追踪记录（原地仅更新展示/归类字段，绝不篡改 curr.Hops 与 curr.ASNPath）；
//   - recentSuccessDesc：同一 (source_host_id, iata, isp, family) 按时间倒序排列的最近成功历史记录（[0] 为上一条 prev）。
//
// 5 条通用保态标准：
//  1. 无新增过境/骨干 ASN（非对称红线）：排除 originASN / 省网叶 ASN / 末端目标叶 ASN 后，任何新骨干/Tier-1/IXP/第三方过境商出现即拒绝保态；
//  2. 保留证据充分：至少共享 >=2 个规范 ASN 或 >=1 个关键骨干/Tier-1 ASN（全超时/直连未知另行受上限保护）；
//  3. 缺失关键 ASN 位置存在 `*` 超时缺口或 TTL 截断：每个缺失关键 ASN 的历史 TTL±1 窗口必须存在超时或截断；
//  4. 延迟特征一致：|curr - base| <= max(35ms, base * 45%)（无末端 RTT 时回退对比最深共同锚点跳 RTT）；
//  5. 多路径同集合顺位抖动保护：无新增且无缺失关键 ASN、至少 2 个关键 ASN 且满足 RTT 一致时保态（上限 5 次）。
//
// 缺跳保态连续上限 MaxConsecutiveHold = 3，避免永久性静默切换被无限遮蔽。
func StabilizeRouteClassification(curr *model.NetTraceRecord, recentSuccessDesc []model.NetTraceRecord) StabilizeResult {
	if curr == nil || !curr.Success || len(recentSuccessDesc) == 0 {
		return StabilizeResult{}
	}
	prev := recentSuccessDesc[0]
	prevLabel := strings.TrimSpace(prev.RouteLabel)
	currLabel := strings.TrimSpace(curr.RouteLabel)
	if prevLabel == "" || prevLabel == "直连/未知" || currLabel == "" {
		return StabilizeResult{}
	}
	if strings.EqualFold(prevLabel, currLabel) {
		return StabilizeResult{}
	}
	if !isTraceComparable(prev, *curr) {
		return StabilizeResult{}
	}

	// 1. 从最近历史中收集与 prev 同段（同 RouteLabel 且可比）的最多 5 条真实非保态记录，并统计连续保态次数
	var realBase []model.NetTraceRecord
	gapHoldStreak := 0
	pathOrderHoldStreak := 0
	countingStreak := true
	for _, r := range recentSuccessDesc {
		if !isTraceComparable(r, *curr) {
			break
		}
		if !strings.EqualFold(strings.TrimSpace(r.RouteLabel), prevLabel) {
			break
		}
		hk := stabilizedRecordKind(r)
		if hk != "" {
			if countingStreak {
				if hk == "hop_reorder" {
					pathOrderHoldStreak++
				} else {
					gapHoldStreak++
				}
			}
			continue
		}
		countingStreak = false
		realBase = append(realBase, r)
		if len(realBase) >= stabilizeMaxBaseRecords {
			break
		}
	}
	if len(realBase) == 0 {
		return StabilizeResult{Reason: "no_real_baseline"}
	}

	currFeat := extractTraceHopFeatures(curr.Hops)
	latestBaseFeat := extractTraceHopFeatures(realBase[0].Hops)

	// 聚合最多 5 条真实基准记录的非叶 ASN 与全部规范 ASN 并集
	baseNonLeaf := make(map[string]bool)
	baseAll := make(map[string]bool)
	for _, br := range realBase {
		bf := extractTraceHopFeatures(br.Hops)
		for asn := range bf.nonLeafASNs {
			baseNonLeaf[asn] = true
		}
		for asn := range bf.allASNs {
			baseAll[asn] = true
		}
	}

	// 特例：本次因大面积 `*` 超时或中途截断退化为「直连/未知」且未出现任何非叶 ASN
	if currLabel == "直连/未知" && len(currFeat.nonLeafASNs) == 0 && (currFeat.hasTimeout || currFeat.maxTTL < latestBaseFeat.maxTTL) {
		if gapHoldStreak >= MaxConsecutiveHold {
			return StabilizeResult{Reason: "hold_limit_reached"}
		}
		if !checkRTTConsistency(realBase, latestBaseFeat, currFeat, curr.FinalRTTMs) {
			return StabilizeResult{Reason: "rtt_diverged"}
		}
		streak := gapHoldStreak + 1
		applyHeldState(curr, prev, fmt.Sprintf("%s，%d/%d）", stabilizeNoteMarkerBlank, streak, MaxConsecutiveHold))
		return StabilizeResult{
			Held:       true,
			Kind:       "blank_trace",
			HoldStreak: streak,
			Reason:     "blank_trace_held",
		}
	}

	// 标准 1（非对称红线）：不得出现任何基准未观测到的新增过境/骨干/IXP ASN
	for asn := range currFeat.nonLeafASNs {
		if !baseNonLeaf[asn] {
			return StabilizeResult{Reason: "new_asn_AS" + asn}
		}
	}

	// 标准 2：保留证据充分（共享 >=2 个规范 ASN 或 >=1 个关键骨干/Tier-1 ASN）
	sharedAll := 0
	sharedKey := 0
	for asn := range currFeat.allASNs {
		if baseAll[asn] {
			sharedAll++
			if isKeyRouteASN(asn) {
				sharedKey++
			}
		}
	}
	if sharedKey < 1 && sharedAll < 2 {
		return StabilizeResult{Reason: "insufficient_shared_evidence"}
	}

	// 计算相对最近真实基准缺失的关键 ASN
	var missingKeys []string
	for asn := range latestBaseFeat.keyASNs {
		if !currFeat.keyASNs[asn] {
			missingKeys = append(missingKeys, asn)
		}
	}
	sort.Strings(missingKeys)

	// 标准 4：RTT 特征一致
	if !checkRTTConsistency(realBase, latestBaseFeat, currFeat, curr.FinalRTTMs) {
		return StabilizeResult{Reason: "rtt_diverged"}
	}

	// 标准 5：多路径同 ASN 集合顺位抖动（无新增且无缺失关键 ASN，且至少 2 个关键 ASN）
	if len(missingKeys) == 0 {
		if len(currFeat.keyASNs) < 2 {
			return StabilizeResult{Reason: "no_missing_key_single_asn"}
		}
		kind, reason, limitReason := "hop_reorder", "path_order_same_set_reorder", "path_order_hold_limit_reached"
		if pathOrderHoldStreak >= MaxConsecutiveHopOrderHold {
			return StabilizeResult{Reason: limitReason}
		}
		streak := pathOrderHoldStreak + 1
		applyHeldState(curr, prev, fmt.Sprintf("%s，%d/%d）", stabilizeNoteMarkerHopOrder, streak, MaxConsecutiveHopOrderHold))
		return StabilizeResult{
			Held:       true,
			Kind:       kind,
			HoldStreak: streak,
			Reason:     reason,
		}
	}

	// A 类缺跳保态：检查连续保态上限
	if gapHoldStreak >= MaxConsecutiveHold {
		return StabilizeResult{Reason: "hold_limit_reached"}
	}

	// 标准 3：每个缺失的关键 ASN 在其历史出现 TTL±1 处必须存在 `*` 超时缺口或 TTL 截断
	missingDisplay := make([]string, 0, len(missingKeys))
	for _, asn := range missingKeys {
		if !hasGapAroundHistoricalTTLs(latestBaseFeat.asnTTLs[asn], currFeat) {
			return StabilizeResult{Reason: "no_timeout_gap_for_AS" + asn}
		}
		missingDisplay = append(missingDisplay, "AS"+asn)
	}

	streak := gapHoldStreak + 1
	note := fmt.Sprintf("%s · 缺 %s，%d/%d）", stabilizeNoteMarkerGap, strings.Join(missingDisplay, "/"), streak, MaxConsecutiveHold)
	applyHeldState(curr, prev, note)
	return StabilizeResult{
		Held:        true,
		Kind:        "missing_hop",
		HoldStreak:  streak,
		MissingASNs: missingDisplay,
		Reason:      "missing_hop_with_timeout_gap",
	}
}

func applyHeldState(curr *model.NetTraceRecord, prev model.NetTraceRecord, note string) {
	// 严禁篡改 curr.Hops 与 curr.ASNPath，100% 保留本次真实采集证据
	curr.RouteLabel = prev.RouteLabel
	curr.RouteTier = prev.RouteTier
	curr.RoutePath = prev.RoutePath
	curr.RouteSignature = prev.RouteSignature
	curr.ChangedFrom = ""
	baseDetail := stripStabilizeNote(prev.RouteDetail)
	if baseDetail == "" {
		baseDetail = prev.RouteLabel
	}
	curr.RouteDetail = baseDetail + note
}

func extractSignatureTokens(label, sig string) []string {
	norm := normalizeRouteSignature(label, sig)
	bar := strings.IndexByte(norm, '|')
	if bar < 0 || bar+1 >= len(norm) {
		return nil
	}
	parts := strings.Split(norm[bar+1:], ">")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		tok := strings.ToUpper(strings.TrimSpace(p))
		if tok == "" {
			continue
		}
		if _, ok := seen[tok]; ok {
			continue
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	return out
}

func isTokenSubset(sub, sup []string) bool {
	if len(sub) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(sup))
	for _, s := range sup {
		set[s] = struct{}{}
	}
	for _, s := range sub {
		if _, ok := set[s]; !ok {
			return false
		}
	}
	return true
}

// isMinorSignatureGap 判断主标签相同（prevLabel == currLabel）但 RouteSignature 不同的两条记录，
// 是否仅因部分跳点偶发超时/恢复造成子集差异（如 `CUP-9929|10099>9929` <-> `CUP-9929|10099>9929>4837`）。
func isMinorSignatureGap(prev, curr model.NetTraceRecord) bool {
	if !strings.EqualFold(strings.TrimSpace(prev.RouteLabel), strings.TrimSpace(curr.RouteLabel)) {
		return false
	}
	if prev.FinalRTTMs > 0 && curr.FinalRTTMs > 0 && !rttWithinTolerance(prev.FinalRTTMs, curr.FinalRTTMs) {
		return false
	}
	pToks := extractSignatureTokens(prev.RouteLabel, prev.RouteSignature)
	cToks := extractSignatureTokens(curr.RouteLabel, curr.RouteSignature)
	if len(pToks) == 0 || len(cToks) == 0 {
		return true
	}
	return isTokenSubset(pToks, cToks) || isTokenSubset(cToks, pToks)
}
