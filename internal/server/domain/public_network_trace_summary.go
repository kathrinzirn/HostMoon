package domain

import (
	"crypto/sha256"
	"slices"
	"strings"
	"time"

	"hostmoon/internal/server/nettrace"
	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

// 仅缓存目标指纹，避免把真实地址带入公开摘要。记录与当前 TCP 目标一致时才使用。
func publicChinaTraceFingerprint(id, addr string) [32]byte {
	return sha256.Sum256([]byte(id + "\x00" + strings.TrimSpace(addr)))
}

type publicChinaTraceSummary struct {
	target                    [32]byte
	port                      int
	label, path, detail, tier string
	waypoints                 []geo.TraceWaypoint
}

func (s publicChinaTraceSummary) matches(pair publicChinaTraceTarget, collected time.Time) bool {
	t := pair.tcp
	if s.port != 0 && s.port != t.TargetPort {
		return false
	}
	if s.target == publicChinaTraceFingerprint(t.ID, t.TargetAddr) {
		return true
	}
	return s.port == 0 && pair.legacyID != "" && !collected.Before(t.StoredUpdate) &&
		s.target == publicChinaTraceFingerprint(pair.legacyID, t.TargetAddr)
}

func publicTraceASToken(name string) bool {
	return strings.HasPrefix(name, "AS") && len(name) > 2 && name == "AS"+publicTraceASN(name)
}

func publicTraceRouteLabel(label string) bool {
	switch label {
	case "CN2 GT", "CN2 GIA", "CMIN2", "CUP-9929", "CMI", "4837", "163", "CMNET", "CERNET", "CERNET2", "直连/未知":
		return true
	}
	carrier, backbone, compound := strings.Cut(label, "-")
	if !compound {
		return nettrace.IsTier1Name(carrier)
	}
	switch backbone {
	case "4837", "163", "CMNET", "CERNET", "CERNET2":
		return carrier == "CTG" || carrier == "CUG" || nettrace.IsTier1Name(carrier)
	case "9929", "CMI":
		return carrier == "CTG" || nettrace.IsTier1Name(carrier)
	case "GIA", "CMIN2":
		return carrier == "CTG"
	}
	return carrier == "CTG" && (nettrace.IsTier1Name(backbone) || publicTraceASToken(backbone))
}

func publicHeldTracePath(tr model.NetTraceRecord) string {
	path := tr.RoutePath
	if path == "" {
		path = nettrace.BuildRoutePathFallback(tr.RouteSignature, tr.RouteLabel)
	}
	parts := strings.Split(path, " → ")
	for _, part := range parts {
		if !nettrace.IsRouteHopName(part) && !publicTraceASToken(part) && !publicTraceRouteLabel(part) {
			return tr.RouteLabel
		}
	}
	return strings.Join(parts, " → ")
}

func publicHeldTraceDetail(path, original string) string {
	// 只识别保态原因，旧库的说明、缺跳文本和错误信息均不直接回显。
	switch {
	case strings.Contains(original, "（多数跳点无回复，沿用前序状态"):
		return path + "（多数跳点无回复，沿用前序状态）"
	case strings.Contains(original, "（部分跳点无回复，沿用前序状态"):
		return path + "（部分跳点无回复，沿用前序状态）"
	case strings.Contains(original, "（多路径同 ASN 集合顺位波动，沿用前序状态"):
		return path + "（多路径同 ASN 集合顺位波动，沿用前序状态）"
	}
	return path
}

// 公开线路摘要不接受库中自由文本。分类器从跳点生成运营商名和数字 ASN，
// 路由稳态判定沿用的历史短标签只接受已知取值，避免把错误、主机名或地址当作线路名称。
func newPublicChinaTraceSummary(tr model.NetTraceRecord, waypoints []geo.TraceWaypoint) publicChinaTraceSummary {
	var out publicChinaTraceSummary
	if tr.Protocol != "tcp" || tr.TargetID == "" || tr.TargetAddr == "" {
		return out
	}
	out.target = publicChinaTraceFingerprint(tr.TargetID, tr.TargetAddr)
	out.port = tr.TargetPort
	if _, ok := routeTierOrder[tr.RouteTier]; ok {
		out.tier = tr.RouteTier
	}
	// Org、ISP 和 Hostname 仅供分类器识别 CTGNet、CUII 等特征。只输出其受控分类结果。
	hops := slices.Clone(tr.Hops)
	for i := range hops {
		hops[i].ASN = publicTraceASN(hops[i].ASN)
	}
	route := nettrace.ClassifyRoute(hops, tr.ISP)
	if route.RouteLabel == tr.RouteLabel {
		out.label, out.path, out.detail = route.RouteLabel, route.RoutePath, route.RouteDetail
	} else if publicTraceRouteLabel(tr.RouteLabel) {
		out.label = tr.RouteLabel
		out.path = publicHeldTracePath(tr)
		out.detail = publicHeldTraceDetail(out.path, tr.RouteDetail)
	}
	for _, w := range waypoints {
		// 人工标定允许手填位置名称，仅使用标准城市目录里的标签、坐标与代码。
		label, code, lat, lon, ok := geo.LookupIATACoord(w.Code)
		if !ok {
			continue
		}
		out.waypoints = append(out.waypoints, geo.TraceWaypoint{
			Label: label, Code: code, Lat: lat, Lon: lon, RTTMs: w.RTTMs, ASN: publicTraceASN(w.ASN),
		})
	}
	return out
}
