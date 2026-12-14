package alerting

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

const netHealthRefPrefix = "net_health:"

var netHealthSuggestedTools = []string{"network_overview", "network_series", "network_diagnose_now"}

// NetHealthStateLevel 将链路健康状态映射为 net_health_degraded 规则的统一整数档位：
// unknown / healthy / recovering = 0, elevated = 1, degraded = 2, lossy = 3, critical = 4, outage = 5。
func NetHealthStateLevel(s model.LinkHealthState) int {
	switch s {
	case model.LinkHealthElevated:
		return 1
	case model.LinkHealthDegraded:
		return 2
	case model.LinkHealthLossy:
		return 3
	case model.LinkHealthCritical:
		return 4
	case model.LinkHealthOutage:
		return 5
	default:
		return 0
	}
}

// EffectiveNetHealthForSeconds 根据全局网络降级研判灵敏度计算生效的持续确认时长（秒）。
// 仅当规则启用了防抖（ruleForSec > 0）时抬升下限：high=原值(默认120s)、medium=至少240s、low=至少360s；
// 若规则显式设为 0（即时触发），保持 0 不强行改写。
func EffectiveNetHealthForSeconds(ruleForSec int, sens model.AnomalySensitivity) int {
	if ruleForSec <= 0 {
		return 0
	}
	switch model.NormalizeAnomalySensitivity(sens) {
	case model.AnomalySensitivityHigh:
		return ruleForSec
	case model.AnomalySensitivityLow:
		if ruleForSec < 360 {
			return 360
		}
		return ruleForSec
	default:
		if ruleForSec < 240 {
			return 240
		}
		return ruleForSec
	}
}

// NetHealthMinLevel 解析规则 Threshold 对应的最低触发健康等级档位（<=0 默认 2=degraded，>5 钳制为 5=outage）。
func NetHealthMinLevel(threshold float64) int {
	lvl := int(math.Round(threshold))
	if lvl <= 0 {
		return 2
	}
	if lvl > 5 {
		return 5
	}
	return lvl
}

// NetHealthRuleProtocols 返回一条 net_health_degraded 规则需要评估的规范化协议列表（默认 ["tcp"]）。
func NetHealthRuleProtocols(r model.AlertRule) []string {
	if r.NetScope == nil || len(r.NetScope.Protocols) == 0 {
		return []string{"tcp"}
	}
	seen := make(map[string]struct{}, len(r.NetScope.Protocols))
	out := make([]string, 0, len(r.NetScope.Protocols))
	for _, raw := range r.NetScope.Protocols {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	if len(out) == 0 {
		return []string{"tcp"}
	}
	return out
}

func netHealthStateLabel(s model.LinkHealthState) string {
	switch s {
	case model.LinkHealthOutage:
		return "网络中断"
	case model.LinkHealthCritical:
		return "网络降级中"
	case model.LinkHealthDegraded:
		return "网络降级中"
	case model.LinkHealthLossy:
		return "持续丢包"
	case model.LinkHealthElevated:
		return "延迟升高"
	case model.LinkHealthRecovering:
		return "恢复观察中"
	case model.LinkHealthHealthy:
		return "运行正常"
	default:
		return "状态未知"
	}
}

func netHealthLevelLabel(level int) string {
	switch level {
	case 1:
		return "延迟升高 (elevated)"
	case 2:
		return "网络降级 (degraded)"
	case 3:
		return "持续丢包 (lossy)"
	case 4:
		return "严重降级 (critical)"
	case 5:
		return "网络中断 (outage)"
	default:
		return "网络降级 (degraded)"
	}
}

func normalizeNetHealthFamily(fam string) string {
	f := strings.ToLower(strings.TrimSpace(fam))
	if f == "" {
		return "ipv4"
	}
	return f
}

func resolveNetHealthGroupProtocol(evalProto string, groupProto model.ProbeProtocol) (string, bool) {
	gp := strings.ToLower(strings.TrimSpace(string(groupProto)))
	if evalProto != "" {
		if gp != "" && gp != evalProto {
			return "", false
		}
		return evalProto, true
	}
	if gp == "" {
		return "all", true
	}
	return gp, true
}

func netHealthTargetRef(g model.NetHealthGroupDTO, proto string) string {
	scope := strings.ToLower(strings.TrimSpace(g.Scope))
	if scope == "" {
		scope = "target"
	}
	key := strings.TrimSpace(g.Key)
	if key == "" {
		key = strings.TrimSpace(g.Label)
	}
	if key == "" {
		key = "unknown"
	}
	key = strings.ReplaceAll(key, "|", "_")
	fam := normalizeNetHealthFamily(g.Family)
	p := strings.ToLower(strings.TrimSpace(proto))
	if p == "" {
		p = "all"
	}
	return fmt.Sprintf("%s%s:%s:%s:%s", netHealthRefPrefix, scope, key, fam, p)
}

func slicesIntersectFold(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, x := range a {
		if strings.TrimSpace(x) != "" && containsFold(b, x) {
			return true
		}
	}
	return false
}

func inferNetHealthGroupCategories(g model.NetHealthGroupDTO) []string {
	scope := strings.ToLower(strings.TrimSpace(g.Scope))
	switch scope {
	case "route", "isp":
		return []string{"china_isp"}
	case "region":
		return []string{"global"}
	case "source":
		var cats []string
		if len(g.ISPs) > 0 {
			cats = append(cats, "china_isp")
		}
		hasNonChinaCity := false
		for _, c := range g.Cities {
			uc := strings.ToUpper(strings.TrimSpace(c))
			if uc == "" {
				continue
			}
			if _, ok := geo.ChinaProbeCityByIATA(uc); !ok && uc != "PKX" && uc != "PVG" && uc != "TFU" {
				hasNonChinaCity = true
				break
			}
		}
		if len(g.ISPs) == 0 || hasNonChinaCity {
			cats = append(cats, "global")
		}
		return cats
	default:
		if len(g.ISPs) > 0 {
			return []string{"china_isp"}
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(g.Key)), "mesh-") {
			return []string{"mesh"}
		}
		return []string{"global"}
	}
}

func (e *Engine) ruleMatchesNetHealthGroup(
	r model.AlertRule,
	hostID string,
	g model.NetHealthGroupDTO,
	proto string,
	targetMapPtr *map[string]model.NetProbeTarget,
) bool {
	ns := r.NetScope
	if ns == nil {
		return true
	}
	if len(ns.Families) > 0 && !containsFold(ns.Families, normalizeNetHealthFamily(g.Family)) {
		return false
	}
	if len(ns.Protocols) > 0 {
		if proto == "all" {
			gp := strings.ToLower(strings.TrimSpace(string(g.Protocol)))
			if gp != "" && !containsFold(ns.Protocols, gp) {
				return false
			}
		} else if !containsFold(ns.Protocols, proto) {
			return false
		}
	}
	if len(ns.ISPs) > 0 && !slicesIntersectFold(g.ISPs, ns.ISPs) {
		return false
	}
	if len(ns.IATAs) > 0 && !slicesIntersectFold(g.Cities, ns.IATAs) {
		return false
	}
	if len(ns.TargetIDs) > 0 && !slicesIntersectFold(g.Members, ns.TargetIDs) {
		return false
	}

	needMeta := len(ns.Categories) > 0 || len(ns.TargetHostIDs) > 0
	var targetMap map[string]model.NetProbeTarget
	if needMeta && targetMapPtr != nil {
		if *targetMapPtr == nil && e != nil && e.meta != nil && hostID != "" {
			*targetMapPtr = e.loadTargetMetaCached(hostID)
		}
		targetMap = *targetMapPtr
	}

	if len(ns.TargetHostIDs) > 0 {
		matched := false
		for _, mid := range g.Members {
			if t, ok := targetMap[mid]; ok && t.TargetHostID != "" && containsFold(ns.TargetHostIDs, t.TargetHostID) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}

	if len(ns.Categories) > 0 {
		foundMeta := false
		matchedMeta := false
		for _, mid := range g.Members {
			if t, ok := targetMap[mid]; ok {
				cat := strings.ToLower(strings.TrimSpace(t.Category))
				if cat != "" {
					foundMeta = true
					if containsFold(ns.Categories, cat) {
						matchedMeta = true
						break
					}
				}
			}
		}
		if foundMeta {
			if !matchedMeta {
				return false
			}
		} else if !slicesIntersectFold(inferNetHealthGroupCategories(g), ns.Categories) {
			return false
		}
	}
	return true
}

func formatNetHealthDisplayLabel(g model.NetHealthGroupDTO, proto string) string {
	lbl := strings.TrimSpace(g.Label)
	if lbl == "" {
		lbl = strings.TrimSpace(g.Key)
	}
	if lbl == "" {
		lbl = "网络链路"
	}
	var badges []string
	fam := normalizeNetHealthFamily(g.Family)
	upperLbl := strings.ToUpper(lbl)
	if fam == "ipv6" && !strings.Contains(upperLbl, "IPV6") {
		badges = append(badges, "IPv6")
	}
	p := strings.ToLower(strings.TrimSpace(proto))
	if p != "" && p != "tcp" && p != "all" && !strings.Contains(upperLbl, strings.ToUpper(p)) {
		badges = append(badges, strings.ToUpper(p))
	}
	if len(badges) > 0 {
		return fmt.Sprintf("%s (%s)", lbl, strings.Join(badges, "/"))
	}
	return lbl
}

func ruleDisplayLocation(r model.AlertRule) *time.Location {
	tzName := "Asia/Shanghai"
	if r.QuietHours != nil && strings.TrimSpace(r.QuietHours.Timezone) != "" {
		tzName = strings.TrimSpace(r.QuietHours.Timezone)
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

func formatNetHealthMs(ms float64) string {
	if ms > 0 && ms < 10 {
		return fmt.Sprintf("%.1fms", ms)
	}
	return fmt.Sprintf("%.0fms", ms)
}

func buildNetHealthMetricDetails(g model.NetHealthGroupDTO, loc *time.Location) []string {
	details := make([]string, 0, 5)
	if len(g.ISPs) > 0 && g.MemberTotal > 0 {
		details = append(details, fmt.Sprintf("%s %d/%d", strings.Join(g.ISPs, "/"), g.AffectedCount, g.MemberTotal))
	} else if len(g.ISPs) > 0 {
		details = append(details, strings.Join(g.ISPs, "/"))
	} else if g.MemberTotal > 1 {
		details = append(details, fmt.Sprintf("受影响 %d/%d", g.AffectedCount, g.MemberTotal))
	} else if len(g.Cities) > 0 {
		details = append(details, strings.Join(g.Cities, "/"))
	}

	if g.LiveP50Ms > 0 && g.BaselineP50Ms > 0 {
		details = append(details, fmt.Sprintf("RTT %s / 基线 %s", formatNetHealthMs(g.LiveP50Ms), formatNetHealthMs(g.BaselineP50Ms)))
	} else if g.LiveP50Ms > 0 {
		details = append(details, fmt.Sprintf("RTT %s", formatNetHealthMs(g.LiveP50Ms)))
	} else if g.State == model.LinkHealthOutage && g.BaselineP50Ms > 0 {
		details = append(details, fmt.Sprintf("RTT 超时 / 基线 %s", formatNetHealthMs(g.BaselineP50Ms)))
	} else if g.State == model.LinkHealthOutage {
		details = append(details, "RTT 超时")
	}

	details = append(details, fmt.Sprintf("PLR %.1f%%", math.Max(0, g.LossPct)))

	if g.LiveP50Ms > 0 && g.JitterMs >= 0 {
		details = append(details, fmt.Sprintf("抖动 ±%s", formatNetHealthMs(g.JitterMs)))
	}

	if g.StartedAtMs != nil && *g.StartedAtMs > 0 && loc != nil {
		started := time.UnixMilli(*g.StartedAtMs).In(loc)
		details = append(details, "始于 "+started.Format("15:04"))
	}
	return details
}

func formatNetHealthSummary(r model.AlertRule, hostName string, g model.NetHealthGroupDTO, proto string) string {
	dispLabel := formatNetHealthDisplayLabel(g, proto)
	details := buildNetHealthMetricDetails(g, ruleDisplayLocation(r))
	base := fmt.Sprintf("%s · %s %s", hostName, dispLabel, netHealthStateLabel(g.State))
	if len(details) > 0 {
		base += "（" + strings.Join(details, "，") + "）"
	}
	if tpl := strings.TrimSpace(r.SummaryTpl); tpl != "" {
		base += "\n" + tpl
	}
	return base
}

func formatNetHealthPreviewSummary(hostName string, g model.NetHealthGroupDTO, proto string, minLevel int) string {
	dispLabel := formatNetHealthDisplayLabel(g, proto)
	details := buildNetHealthMetricDetails(g, time.FixedZone("CST", 8*3600))
	details = append(details, fmt.Sprintf("阈值 ≥ %s", netHealthLevelLabel(minLevel)))
	return fmt.Sprintf("%s · %s %s（%s）", hostName, dispLabel, netHealthStateLabel(g.State), strings.Join(details, "，"))
}

func buildNetHealthContext(
	r model.AlertRule,
	host model.Host,
	g model.NetHealthGroupDTO,
	proto string,
	level int,
	minLevel int,
	premiumThreeISPOnly bool,
) map[string]any {
	ctx := map[string]any{
		"rule_kind":                      string(r.Kind),
		"host_id":                        host.ID,
		"host_name":                      host.Name,
		"scope":                          strings.ToLower(strings.TrimSpace(g.Scope)),
		"key":                            strings.TrimSpace(g.Key),
		"label":                          strings.TrimSpace(g.Label),
		"health_state":                   string(g.State),
		"state_level":                    level,
		"min_level":                      minLevel,
		"route_tier":                     strings.TrimSpace(g.RouteTier),
		"family":                         normalizeNetHealthFamily(g.Family),
		"protocol":                       proto,
		"isps":                           g.ISPs,
		"cities":                         g.Cities,
		"affected_count":                 g.AffectedCount,
		"member_total":                   g.MemberTotal,
		"members":                        g.Members,
		"live_p50_ms":                    g.LiveP50Ms,
		"baseline_p50_ms":                g.BaselineP50Ms,
		"ratio":                          g.Ratio,
		"jitter_ms":                      g.JitterMs,
		"loss_pct":                       g.LossPct,
		"anomaly_premium_three_isp_only": premiumThreeISPOnly,
	}
	if g.StartedAtMs != nil {
		ctx["started_at_ms"] = *g.StartedAtMs
	}
	if g.RecoveredAtMs != nil {
		ctx["recovered_at_ms"] = *g.RecoveredAtMs
	}
	return ctx
}

func parseNetHealthLabelFromIncident(existing *model.AlertIncident, targetRef string) string {
	if existing != nil && strings.TrimSpace(existing.ContextJSON) != "" {
		var m struct {
			Label    string `json:"label"`
			Key      string `json:"key"`
			Family   string `json:"family"`
			Protocol string `json:"protocol"`
		}
		if json.Unmarshal([]byte(existing.ContextJSON), &m) == nil {
			lbl := strings.TrimSpace(m.Label)
			if lbl == "" {
				lbl = strings.TrimSpace(m.Key)
			}
			if lbl != "" {
				return formatNetHealthDisplayLabel(model.NetHealthGroupDTO{
					Label:  lbl,
					Key:    m.Key,
					Family: m.Family,
				}, m.Protocol)
			}
		}
	}
	if strings.HasPrefix(targetRef, netHealthRefPrefix) {
		body := strings.TrimPrefix(targetRef, netHealthRefPrefix)
		// 格式: <scope>:<key>:<family>:<protocol>（key 可能包含冒号，反向定位末两段）
		firstColon := strings.IndexByte(body, ':')
		lastColon := strings.LastIndexByte(body, ':')
		if firstColon >= 0 && lastColon > firstColon {
			proto := body[lastColon+1:]
			rest := body[firstColon+1 : lastColon]
			famColon := strings.LastIndexByte(rest, ':')
			if famColon > 0 {
				key := rest[:famColon]
				fam := rest[famColon+1:]
				return formatNetHealthDisplayLabel(model.NetHealthGroupDTO{
					Label:  key,
					Key:    key,
					Family: fam,
				}, proto)
			}
		}
	}
	return targetRef
}

func formatNetHealthRecoverySummary(hostName, targetRef string, existing *model.AlertIncident, curGroup *model.NetHealthGroupDTO, proto string) string {
	if curGroup != nil {
		dispLabel := formatNetHealthDisplayLabel(*curGroup, proto)
		var metrics []string
		if curGroup.LiveP50Ms > 0 && curGroup.BaselineP50Ms > 0 {
			metrics = append(metrics, fmt.Sprintf("RTT %s / 基线 %s", formatNetHealthMs(curGroup.LiveP50Ms), formatNetHealthMs(curGroup.BaselineP50Ms)))
		} else if curGroup.LiveP50Ms > 0 {
			metrics = append(metrics, fmt.Sprintf("RTT %s", formatNetHealthMs(curGroup.LiveP50Ms)))
		}
		metrics = append(metrics, fmt.Sprintf("PLR %.1f%%", math.Max(0, curGroup.LossPct)))
		if curGroup.State == model.LinkHealthRecovering {
			return fmt.Sprintf("%s · %s 恢复观察中（%s）", hostName, dispLabel, strings.Join(metrics, "，"))
		}
		return fmt.Sprintf("%s · %s 低于告警档位（%s，%s）", hostName, dispLabel, netHealthStateLabel(curGroup.State), strings.Join(metrics, "，"))
	}
	dispLabel := parseNetHealthLabelFromIncident(existing, targetRef)
	return fmt.Sprintf("%s · %s 链路恢复正常", hostName, dispLabel)
}

// SetNetHealthPreviewFn 注册网络健康分组只读预览回调（线程安全，供 PreviewRule 复用 GetNetworkOverview 缓存）。
func (e *Engine) SetNetHealthPreviewFn(fn func(hostID, protocol string) ([]model.NetHealthGroupDTO, bool, error)) {
	if e == nil {
		return
	}
	e.previewMu.Lock()
	e.netHealthPreviewFn = fn
	e.previewMu.Unlock()
}

func (e *Engine) getNetHealthPreviewFn() func(hostID, protocol string) ([]model.NetHealthGroupDTO, bool, error) {
	if e == nil {
		return nil
	}
	e.previewMu.RLock()
	fn := e.netHealthPreviewFn
	e.previewMu.RUnlock()
	return fn
}

// ClearNetHealthPending 清理所有残留的 net_health: 内存防抖 pending 状态（当无启用规则时调用）。
func (e *Engine) ClearNetHealthPending() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for k := range e.pendingAt {
		if strings.Contains(k, "|"+netHealthRefPrefix) {
			delete(e.pendingAt, k)
		}
	}
}

// ClearDisabledNetHealthPending 清理已禁用/已删除规则残留的 net_health: 内存防抖 pending 状态。
func (e *Engine) ClearDisabledNetHealthPending(enabledRuleIDs map[string]struct{}) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for k := range e.pendingAt {
		if !strings.Contains(k, "|"+netHealthRefPrefix) {
			continue
		}
		sep := strings.IndexByte(k, '|')
		if sep <= 0 {
			continue
		}
		if _, ok := enabledRuleIDs[k[:sep]]; !ok {
			delete(e.pendingAt, k)
		}
	}
}

// EvaluateNetHealthGroups 评估单主机在指定协议下的网络健康共因聚合分组（复用 evaluateCondition -> CommitAlertEvent 原子链路）。
func (e *Engine) EvaluateNetHealthGroups(host model.Host, protocol string, groups []model.NetHealthGroupDTO, premiumThreeISPOnly bool) {
	if e == nil || e.meta == nil {
		return
	}
	if host.Status == model.HostStatusMaintenance || host.Status == model.HostStatusRetired {
		return
	}
	rules, err := e.meta.ListAlertRules()
	if err != nil {
		return
	}
	sensitivity := model.AnomalySensitivityMedium
	if probeCfg, perr := e.meta.GetNetworkProbeSettings(); perr == nil {
		sensitivity = model.NormalizeAnomalySensitivity(probeCfg.AnomalySensitivity)
	}
	evalProto := strings.ToLower(strings.TrimSpace(protocol))
	var targetMap map[string]model.NetProbeTarget

	for _, r := range rules {
		if !r.Enabled || r.Kind != model.AlertNetHealthDegraded || !ruleMatchesHost(r, host) {
			continue
		}
		if evalProto != "" && r.NetScope != nil && len(r.NetScope.Protocols) > 0 && !containsFold(r.NetScope.Protocols, evalProto) {
			continue
		}
		minLevel := NetHealthMinLevel(r.Threshold)

		type bestBreach struct {
			group model.NetHealthGroupDTO
			proto string
			level int
			ref   string
		}
		breaches := make(map[string]bestBreach)
		nonBreachByKey := make(map[string]struct {
			group model.NetHealthGroupDTO
			proto string
		})

		for _, g := range groups {
			gProto, ok := resolveNetHealthGroupProtocol(evalProto, g.Protocol)
			if !ok {
				continue
			}
			if !e.ruleMatchesNetHealthGroup(r, host.ID, g, gProto, &targetMap) {
				continue
			}
			targetRef := netHealthTargetRef(g, gProto)
			key := incKey(r.ID, host.ID, targetRef)
			level := NetHealthStateLevel(g.State)
			if level >= minLevel {
				if prev, exists := breaches[key]; !exists || level > prev.level || (level == prev.level && g.AffectedCount > prev.group.AffectedCount) {
					breaches[key] = bestBreach{group: g, proto: gProto, level: level, ref: targetRef}
				}
			} else {
				if prev, exists := nonBreachByKey[key]; !exists || model.LinkHealthSeverity(g.State) > model.LinkHealthSeverity(prev.group.State) {
					nonBreachByKey[key] = struct {
						group model.NetHealthGroupDTO
						proto string
					}{group: g, proto: gProto}
				}
			}
		}

		// 1. 先按 targetRef 确定性顺序评估本轮所有 breach 分组
		breachKeys := make([]string, 0, len(breaches))
		for k := range breaches {
			breachKeys = append(breachKeys, k)
		}
		sort.Strings(breachKeys)
		effRule := r
		effRule.ForSeconds = EffectiveNetHealthForSeconds(r.ForSeconds, sensitivity)
		for _, k := range breachKeys {
			b := breaches[k]
			summary := formatNetHealthSummary(effRule, host.Name, b.group, b.proto)
			ctxObj := buildNetHealthContext(effRule, host, b.group, b.proto, b.level, minLevel, premiumThreeISPOnly)
			ctxObj["anomaly_sensitivity"] = string(sensitivity)
			ctxObj["effective_for_seconds"] = effRule.ForSeconds
			e.evaluateCondition(effRule, host.ID, host.Name, b.ref, true, float64(b.level), summary, ctxObj, netHealthSuggestedTools)
		}

		// 2. 精准消警：仅清理同 (rule.ID, host.ID) 且匹配本轮 protocol 后缀的 net_health: 残留 active/pending 条目，
		//    避免评估 tcp 时误消 icmp 的活跃告警事件，也避免同 key 同时存在 active 与 recovering 时误消。
		keyPrefix := r.ID + "|" + host.ID + "|" + netHealthRefPrefix
		keyHeader := r.ID + "|" + host.ID + "|"
		protoSuffix := ""
		if evalProto != "" {
			protoSuffix = ":" + evalProto
		}
		type staleEntry struct {
			key       string
			targetRef string
			existing  *model.AlertIncident
		}
		staleMap := make(map[string]staleEntry)
		e.mu.Lock()
		for k, inc := range e.activeKey {
			if !strings.HasPrefix(k, keyPrefix) {
				continue
			}
			if protoSuffix != "" && !strings.HasSuffix(k, protoSuffix) {
				continue
			}
			if _, ok := breaches[k]; ok {
				continue
			}
			cp := cloneIncidentValue(inc)
			staleMap[k] = staleEntry{
				key:       k,
				targetRef: strings.TrimPrefix(k, keyHeader),
				existing:  &cp,
			}
		}
		for k := range e.pendingAt {
			if !strings.HasPrefix(k, keyPrefix) {
				continue
			}
			if protoSuffix != "" && !strings.HasSuffix(k, protoSuffix) {
				continue
			}
			if _, ok := breaches[k]; ok {
				continue
			}
			if _, exists := staleMap[k]; !exists {
				staleMap[k] = staleEntry{
					key:       k,
					targetRef: strings.TrimPrefix(k, keyHeader),
				}
			}
		}
		e.mu.Unlock()

		staleKeys := make([]string, 0, len(staleMap))
		for k := range staleMap {
			staleKeys = append(staleKeys, k)
		}
		sort.Strings(staleKeys)
		for _, k := range staleKeys {
			st := staleMap[k]
			var curGrp *model.NetHealthGroupDTO
			recProto := evalProto
			recVal := 0.0
			var recCtx map[string]any
			if nb, ok := nonBreachByKey[k]; ok {
				gCopy := nb.group
				curGrp = &gCopy
				recProto = nb.proto
				recLvl := NetHealthStateLevel(gCopy.State)
				recVal = float64(recLvl)
				recCtx = buildNetHealthContext(r, host, gCopy, nb.proto, recLvl, minLevel, premiumThreeISPOnly)
				recCtx["anomaly_sensitivity"] = string(sensitivity)
			} else {
				recCtx = map[string]any{
					"rule_kind":                      string(r.Kind),
					"host_id":                        host.ID,
					"host_name":                      host.Name,
					"target_ref":                     st.targetRef,
					"protocol":                       recProto,
					"health_state":                   string(model.LinkHealthHealthy),
					"state_level":                    0,
					"min_level":                      minLevel,
					"anomaly_premium_three_isp_only": premiumThreeISPOnly,
					"anomaly_sensitivity":            string(sensitivity),
				}
			}
			recSummary := formatNetHealthRecoverySummary(host.Name, st.targetRef, st.existing, curGrp, recProto)
			e.evaluateCondition(r, host.ID, host.Name, st.targetRef, false, recVal, recSummary, recCtx, netHealthSuggestedTools)
		}
	}
}
