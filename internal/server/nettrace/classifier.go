package nettrace

import (
	"fmt"
	"net"
	"strings"

	"hostmoon/pkg/model"
)

// RouteClassification 描述基于 NextTrace 逐跳数据的线路归类与签名结果。
type RouteClassification struct {
	RouteLabel     string
	RoutePath      string
	RouteDetail    string
	RouteTier      string // premium | direct | transit | normal
	ASNPath        []string
	RouteSignature string
}

func normalizeASN(raw string) string {
	s := strings.TrimSpace(strings.ToUpper(raw))
	s = strings.TrimPrefix(s, "AS")
	s = strings.TrimSpace(s)
	if s == "" || s == "0" || s == "*" || s == "NONE" || s == "UNKNOWN" {
		return ""
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return s
}

// 国际 Tier-1 / 主要跨境转接商与大型 IXP 字典
var tier1ASNs = map[string]string{
	"6453":  "TATA",
	"2914":  "NTT",
	"1299":  "Arelion",
	"3356":  "Lumen",
	"174":   "Cogent",
	"3257":  "GTT",
	"6939":  "HE",
	"3491":  "PCCW",
	"6762":  "Sparkle",
	"6461":  "Zayo",
	"5511":  "Orange",
	"3320":  "DTAG",
	"1239":  "Sprint",
	"7018":  "AT&T",
	"701":   "Verizon",
	"2828":  "Verizon",
	"2497":  "IIJ",
	"17676": "SoftBank",
	"4725":  "SoftBank",
	"2516":  "KDDI",
	"4766":  "KT",
	"9002":  "RETN",
	"4637":  "Telstra",
	"7473":  "Singtel",
	"1273":  "Vodafone",
	"9498":  "Bharti",
	"34984": "Superonline",
}

var ixpASNs = map[string]string{
	"4635":  "HKIX",
	"9269":  "HKIX",
	"24115": "Equinix",
	"6695":  "DE-CIX",
	"1200":  "AMS-IX",
	"8714":  "LINX",
	"24203": "BBIX",
	"7521":  "JPNAP",
	"38001": "SGIX",
	"50629": "Any2IX",
}

// 常见区域/国际中转商字典（用于完整路由路径 RoutePath 展示可读名称，不改变小标签 Tier-1 归类规则）
var transitASNs = map[string]string{
	"12956":  "Telxius",
	"33891":  "Core-Backbone",
	"9304":   "HGC",
	"4760":   "HKT",
	"3462":   "HiNet",
	"4657":   "StarHub",
	"10026":  "Pacnet",
	"15412":  "Flag",
	"209":    "CenturyLink",
	"7922":   "Comcast",
	"13335":  "Cloudflare",
	"21859":  "Zenlayer",
	"137409": "GSL",
	"45102":  "Alibaba",
	"132203": "Tencent",
	"18106":  "ViewQwest",
	"4826":   "Vocus",
	"38040":  "TOT",
	"17660":  "AIMS",
	"9299":   "PLDT",
	"3786":   "LGU+",
	"9318":   "SKB",
	"4788":   "TMNet",
}

// 公开历史只使用分类器可生成的受控词汇。运营商名称直接取自分类字典，避免维护第二份名单。
func knownTraceNames(dicts ...map[string]string) map[string]bool {
	names := make(map[string]bool)
	for _, dict := range dicts {
		for _, name := range dict {
			names[name] = true
		}
	}
	return names
}

var (
	tier1Names = knownTraceNames(tier1ASNs)
	routeNames = knownTraceNames(tier1ASNs, ixpASNs, transitASNs)
)

func IsTier1Name(name string) bool    { return tier1Names[name] }
func IsRouteHopName(name string) bool { return routeNames[name] || isChinaBackboneTag(name) }

var (
	cidrCN2     = mustCIDR("59.43.0.0/16")
	cidr163     = mustCIDR("202.97.0.0/16")
	cidr4837    = mustCIDR("219.158.0.0/16")
	cidr9929A   = mustCIDR("218.105.0.0/16")
	cidr9929B   = mustCIDR("210.51.0.0/16")
	cidr9929C   = mustCIDR("210.78.0.0/16")
	cidrCMI     = mustCIDR("223.120.0.0/16")
	cidrCMNET1  = mustCIDR("221.183.0.0/16")
	cidrCMNET2  = mustCIDR("221.176.0.0/16")
	cidrCERNET  = mustCIDR("202.112.0.0/16")
	cidrCERNET6 = mustCIDR("2001:da8::/32")
	cidrCER2v6  = mustCIDR("2001:250::/32")
	cidrCTV6    = mustCIDR("240e::/16")
	cidrCUV6    = mustCIDR("2408::/16")
	cidrCMV6    = mustCIDR("2409::/16")
)

var ctProvincialASNs = map[string]struct{}{
	"4811": {}, "4812": {}, "4847": {}, "23724": {}, "58466": {}, "134763": {}, "137693": {},
}

var cuProvincialASNs = map[string]struct{}{
	"4808": {}, "17621": {}, "17622": {}, "17623": {}, "17816": {}, "136958": {},
}

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

func ipInCIDR(ipStr string, cidr *net.IPNet) bool {
	if ipStr == "" || cidr == nil {
		return false
	}
	ip := net.ParseIP(ipStr)
	return ip != nil && cidr.Contains(ip)
}

func isPrivateOrSpecialIP(ipStr string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return true
	}
	return false
}

func isChinaBackboneTag(tag string) bool {
	switch tag {
	case "CTG", "CN2", "163", "10099", "9929", "4837", "CMIN2", "CMI", "CMNET", "CERNET", "CERNET2":
		return true
	default:
		return false
	}
}

// ClassifyRoute 基于逐跳 ASN 与特征 IP 段标注中国四网线路与国际 Tier-1 组合，同时为每跳打上高亮 Tag。
func ClassifyRoute(hops []model.TraceHop, targetISP string) RouteClassification {
	var (
		hasCTG           bool
		hasCN2           bool
		has20297         bool
		has4134          bool
		hasCTProv        bool
		has10099         bool
		has9929          bool
		has4837          bool
		hasCUProv        bool
		hasCMIN2         bool
		hasCMI           bool
		hasCMNET         bool
		hasCERNET        bool
		hasCERNET2       bool
		firstCNIdx       = -1
		firstCTGIdx      = -1
		afterCTGTier1    string
		afterCTGOtherASN string
		asnPath          []string
		keySigTokens     []string
		tier1List        []string
	)

	addUnique := func(dst *[]string, val string) {
		if val == "" {
			return
		}
		if len(*dst) > 0 && (*dst)[len(*dst)-1] == val {
			return
		}
		*dst = append(*dst, val)
	}

	for i := range hops {
		h := &hops[i]
		if h.Timeout {
			continue
		}
		asn := normalizeASN(h.ASN)
		h.ASN = asn
		ip := strings.TrimSpace(h.IP)
		metaLow := strings.ToLower(h.Org + " " + h.ISP + " " + h.Hostname)
		tag := ""

		isCTGText := strings.Contains(metaLow, "ctgnet") ||
			strings.Contains(metaLow, "ctg-cn") ||
			strings.Contains(metaLow, "电信/ctg") ||
			strings.Contains(metaLow, "chinatelecomglobal")
		is9929Text := strings.Contains(metaLow, "cnc-backbone") ||
			strings.Contains(metaLow, "cuii") ||
			strings.Contains(metaLow, "as9929")

		switch {
		case asn == "23764" || asn == "64079" || ipInCIDR(ip, cidrCTGNetV6) || isCTGText:
			tag = "CTG"
			hasCTG = true
			if firstCTGIdx < 0 {
				firstCTGIdx = i
			}
		case asn == "4809" || ipInCIDR(ip, cidrCN2) || strings.Contains(metaLow, "/cn2"):
			tag = "CN2"
			hasCN2 = true
		case asn == "58807":
			tag = "CMIN2"
			hasCMIN2 = true
		case asn == "58453" || (asn == "" && ipInCIDR(ip, cidrCMI)):
			tag = "CMI"
			hasCMI = true
		case asn == "9929" || is9929Text || ipInCIDR(ip, cidr9929A) || ipInCIDR(ip, cidr9929B) || ipInCIDR(ip, cidr9929C):
			tag = "9929"
			has9929 = true
		case asn == "10099":
			tag = "10099"
			has10099 = true
		case asn == "4837" || ipInCIDR(ip, cidr4837):
			tag = "4837"
			has4837 = true
		case asn == "4134" || ipInCIDR(ip, cidr163):
			tag = "163"
			has4134 = true
			if ipInCIDR(ip, cidr163) {
				has20297 = true
			}
		case asn == "9808" || asn == "56040" || asn == "56041" || asn == "56046" || asn == "56048" || ipInCIDR(ip, cidrCMNET1) || ipInCIDR(ip, cidrCMNET2) || ipInCIDR(ip, cidrCMV6):
			tag = "CMNET"
			hasCMNET = true
		case asn == "23910" || ipInCIDR(ip, cidrCER2v6):
			tag = "CERNET2"
			hasCERNET2 = true
		case asn == "4538" || asn == "24348" || asn == "24364" || asn == "45576" || ipInCIDR(ip, cidrCERNET) || ipInCIDR(ip, cidrCERNET6):
			tag = "CERNET"
			hasCERNET = true
		default:
			if name, ok := tier1ASNs[asn]; ok {
				tag = name
			} else if name, ok := ixpASNs[asn]; ok {
				tag = name
			}
		}

		// 识别国内省网 ASN 与 IPv6 归属段（辅助识别 CTG 后端或纯国内直连，并标记已进入国内边界）
		isDomesticProv := false
		if _, ok := ctProvincialASNs[asn]; ok || ipInCIDR(ip, cidrCTV6) {
			hasCTProv = true
			isDomesticProv = true
		}
		if _, ok := cuProvincialASNs[asn]; ok || ipInCIDR(ip, cidrCUV6) {
			hasCUProv = true
			isDomesticProv = true
		}

		h.Tag = tag
		if asn != "" {
			addUnique(&asnPath, "AS"+asn)
		}
		if isChinaBackboneTag(tag) {
			if firstCNIdx < 0 {
				firstCNIdx = i
			}
			addUnique(&keySigTokens, tag)
		} else if isDomesticProv {
			if firstCNIdx < 0 {
				firstCNIdx = i
			}
		} else if name, ok := tier1ASNs[asn]; ok {
			// 记录进入中国骨干之前经过的国际 Tier-1
			if firstCNIdx < 0 {
				addUnique(&tier1List, name)
				addUnique(&keySigTokens, name)
			} else if firstCTGIdx >= 0 && afterCTGTier1 == "" {
				afterCTGTier1 = name
			}
		} else if firstCTGIdx >= 0 && asn != "" && asn != "23764" && asn != "64079" && afterCTGOtherASN == "" {
			afterCTGOtherASN = asn
		}
	}

	if asnPath == nil {
		asnPath = []string{}
	}

	// 若存在多个 Tier-1，取进入中国骨干前的最后一跳主要 Tier-1（最贴近跨境出口特征，如 TATA-4837）
	primaryTier1 := ""
	if len(tier1List) > 0 {
		primaryTier1 = tier1List[len(tier1List)-1]
	}

	// 辅助推断国内主骨干标签
	domesticBackbone := func() string {
		switch {
		case has9929:
			return "9929"
		case has4837:
			return "4837"
		case has4134:
			return "163"
		case hasCMNET:
			return "CMNET"
		case hasCERNET2:
			return "CERNET2"
		case hasCERNET:
			return "CERNET"
		case hasCTProv:
			return "163"
		case hasCUProv:
			return "4837"
		}
		switch strings.TrimSpace(targetISP) {
		case "电信":
			return "163"
		case "联通":
			return "4837"
		case "移动":
			return "CMNET"
		case "教育网":
			return "CERNET"
		}
		return ""
	}

	res := RouteClassification{
		ASNPath: asnPath,
	}

	switch {
	case hasCTG && hasCN2:
		res.RouteLabel = "CTG-GIA"
		res.RouteTier = "premium"
		res.RouteDetail = "CTGNet + CN2 GIA (AS23764 / 59.43)"

	case hasCTG:
		// 禁止出现孤立的 "CTG"，必须组合标注 CTG 后端接入的骨干或运营商
		switch {
		case has9929:
			res.RouteLabel = "CTG-9929"
			res.RouteTier = "premium"
			res.RouteDetail = "CTGNet → 联通 9929 (AS23764 → AS9929)"
		case hasCMIN2:
			res.RouteLabel = "CTG-CMIN2"
			res.RouteTier = "premium"
			res.RouteDetail = "CTGNet → 移动 CMIN2 (AS23764 → AS58807)"
		case has4134 || hasCTProv:
			res.RouteLabel = "CTG-163"
			res.RouteTier = "direct"
			res.RouteDetail = "CTGNet → 电信 163 (AS23764 → AS4134)"
		case hasCMI:
			res.RouteLabel = "CTG-CMI"
			res.RouteTier = "direct"
			res.RouteDetail = "CTGNet → 移动国际 CMI (AS23764 → AS58453)"
		case has4837 || hasCUProv:
			res.RouteLabel = "CTG-4837"
			res.RouteTier = "direct"
			res.RouteDetail = "CTGNet → 联通 4837 (AS23764 → AS4837)"
		case hasCMNET:
			res.RouteLabel = "CTG-CMNET"
			res.RouteTier = "direct"
			res.RouteDetail = "CTGNet → 移动骨干 CMNET (AS23764 → AS9808)"
		case hasCERNET2:
			res.RouteLabel = "CTG-CERNET2"
			res.RouteTier = "direct"
			res.RouteDetail = "CTGNet → 教育网 CERNET2 (AS23764 → AS23910)"
		case hasCERNET:
			res.RouteLabel = "CTG-CERNET"
			res.RouteTier = "direct"
			res.RouteDetail = "CTGNet → 教育网 CERNET (AS23764 → AS4538)"
		case afterCTGTier1 != "":
			res.RouteLabel = "CTG-" + afterCTGTier1
			res.RouteTier = "direct"
			res.RouteDetail = fmt.Sprintf("CTGNet → %s (AS23764)", afterCTGTier1)
		case afterCTGOtherASN != "":
			res.RouteLabel = "CTG-AS" + afterCTGOtherASN
			res.RouteTier = "direct"
			res.RouteDetail = fmt.Sprintf("CTGNet → AS%s (AS23764)", afterCTGOtherASN)
		default:
			bb := domesticBackbone()
			if bb == "" {
				bb = "163"
			}
			res.RouteLabel = "CTG-" + bb
			res.RouteTier = "direct"
			res.RouteDetail = fmt.Sprintf("CTGNet → %s (AS23764)", bb)
		}

	case hasCN2:
		if has20297 || primaryTier1 != "" {
			res.RouteLabel = "CN2 GT"
			res.RouteTier = "direct"
			if primaryTier1 != "" {
				res.RouteDetail = fmt.Sprintf("%s 接入 CN2 (AS4809/59.43)", primaryTier1)
			} else {
				res.RouteDetail = "电信 CN2 GT (202.97 + AS4809/59.43)"
			}
		} else {
			res.RouteLabel = "CN2 GIA"
			res.RouteTier = "premium"
			res.RouteDetail = "电信 CN2 GIA (AS4809 / 59.43)"
		}

	case hasCMIN2:
		res.RouteLabel = "CMIN2"
		res.RouteTier = "premium"
		res.RouteDetail = "中国移动精品网 CMIN2 (AS58807)"

	case has9929:
		res.RouteTier = "premium"
		if primaryTier1 != "" && !has10099 {
			res.RouteLabel = primaryTier1 + "-9929"
			res.RouteDetail = fmt.Sprintf("%s → 联通 9929", primaryTier1)
		} else {
			res.RouteLabel = "CUP-9929"
			res.RouteDetail = "中国联通精品网 CUP-9929 (AS10099 / AS9929)"
		}

	case has10099:
		res.RouteTier = "direct"
		if has4837 || hasCUProv || strings.TrimSpace(targetISP) == "联通" {
			res.RouteLabel = "CUG-4837"
			res.RouteDetail = "中国联通国际 CUG-4837 (AS10099 → AS4837)"
		} else if bb := domesticBackbone(); bb != "" && bb != "4837" {
			res.RouteLabel = "CUG-" + bb
			res.RouteDetail = fmt.Sprintf("联通国际 AS10099 → %s", bb)
		} else {
			res.RouteLabel = "CUG-4837"
			res.RouteDetail = "中国联通国际 CUG-4837 (AS10099 → AS4837)"
		}

	case hasCMI:
		if primaryTier1 != "" {
			res.RouteLabel = primaryTier1 + "-CMI"
			res.RouteTier = "transit"
			res.RouteDetail = fmt.Sprintf("%s 转接中国移动国际 CMI (AS58453)", primaryTier1)
		} else {
			res.RouteLabel = "CMI"
			res.RouteTier = "direct"
			res.RouteDetail = "中国移动国际直连 CMI (AS58453)"
		}

	case primaryTier1 != "":
		res.RouteTier = "transit"
		bb := domesticBackbone()
		if bb != "" {
			res.RouteLabel = primaryTier1 + "-" + bb
			res.RouteDetail = fmt.Sprintf("国际 Tier-1 (%s) 转接 %s", strings.Join(tier1List, " → "), bb)
		} else {
			res.RouteLabel = primaryTier1
			res.RouteDetail = fmt.Sprintf("国际 Tier-1 经由 %s", strings.Join(tier1List, " → "))
		}

	case has4837 || hasCUProv:
		res.RouteLabel = "4837"
		res.RouteTier = "direct"
		res.RouteDetail = "中国联通 169 骨干直连 (AS4837)"

	case has4134 || hasCTProv:
		res.RouteLabel = "163"
		res.RouteTier = "direct"
		res.RouteDetail = "中国电信 163 骨干直连 (AS4134)"

	case hasCMNET:
		res.RouteLabel = "CMNET"
		res.RouteTier = "direct"
		res.RouteDetail = "中国移动骨干直连 (AS9808)"

	case hasCERNET2:
		res.RouteLabel = "CERNET2"
		res.RouteTier = "direct"
		res.RouteDetail = "中国教育网纯 IPv6 骨干 CERNET2 (AS23910)"

	case hasCERNET:
		res.RouteLabel = "CERNET"
		res.RouteTier = "direct"
		res.RouteDetail = "中国教育和科研计算机网 CERNET (AS4538)"

	default:
		res.RouteLabel = "直连/未知"
		res.RouteTier = "normal"
		if len(asnPath) > 0 {
			res.RouteDetail = "路径 ASN: " + strings.Join(asnPath, " → ")
		} else {
			res.RouteDetail = "未识别出骨干 ASN（可能沿途屏蔽 ICMP/TTL）"
		}
	}

	if len(keySigTokens) > 0 {
		res.RouteSignature = res.RouteLabel + "|" + strings.Join(keySigTokens, ">")
	} else {
		res.RouteSignature = res.RouteLabel
	}

	// 计算完整路由路径 RoutePath：包含进入国内骨干之前的全部网络（排除本机所在自身云商/机房 ASN）+ 国内接入段
	limitIdx := len(hops)
	if firstCNIdx >= 0 {
		limitIdx = firstCNIdx
	}
	originASN := ""
	for i := 0; i < limitIdx; i++ {
		h := hops[i]
		if h.Timeout || isPrivateOrSpecialIP(h.IP) {
			continue
		}
		asn := normalizeASN(h.ASN)
		if asn == "" {
			continue
		}
		if !isChinaBackboneTag(h.Tag) {
			_, isT1 := tier1ASNs[asn]
			_, isIXP := ixpASNs[asn]
			if !isT1 && !isIXP {
				originASN = asn
			}
		}
		break
	}
	preDomestic := make([]string, 0, 4)
	for i := 0; i < limitIdx; i++ {
		h := hops[i]
		if h.Timeout || isPrivateOrSpecialIP(h.IP) {
			continue
		}
		asn := normalizeASN(h.ASN)
		if asn == "" || (originASN != "" && asn == originASN) {
			continue
		}
		var hopName string
		if name, ok := tier1ASNs[asn]; ok {
			hopName = name
		} else if name, ok := ixpASNs[asn]; ok {
			hopName = name
		} else if name, ok := transitASNs[asn]; ok {
			hopName = name
		} else {
			hopName = "AS" + asn
		}
		addUnique(&preDomestic, hopName)
	}

	domesticTail := res.RouteLabel
	if primaryTier1 != "" {
		if strings.EqualFold(res.RouteLabel, primaryTier1) {
			domesticTail = ""
		} else if strings.HasPrefix(res.RouteLabel, primaryTier1+"-") {
			domesticTail = strings.TrimPrefix(res.RouteLabel, primaryTier1+"-")
		}
	}
	if domesticTail == "直连/未知" && len(preDomestic) > 0 {
		domesticTail = ""
	}
	parts := make([]string, 0, len(preDomestic)+1)
	parts = append(parts, preDomestic...)
	if domesticTail != "" {
		if len(parts) == 0 || !strings.EqualFold(parts[len(parts)-1], domesticTail) {
			parts = append(parts, domesticTail)
		}
	}
	if len(parts) > 0 {
		res.RoutePath = strings.Join(parts, " → ")
	} else {
		res.RoutePath = res.RouteLabel
	}
	return res
}

// BuildRoutePathFallback 当老记录缺少持久化 route_path 时，基于 route_signature 与 route_label 生成完整可读路径。
func BuildRoutePathFallback(routeSignature, routeLabel string) string {
	lbl := strings.ReplaceAll(strings.TrimSpace(routeLabel), "Telia", "Arelion")
	sig := strings.ReplaceAll(strings.TrimSpace(routeSignature), "Telia", "Arelion")
	if idx := strings.IndexByte(sig, '|'); idx >= 0 && idx+1 < len(sig) {
		rawTokens := strings.Split(sig[idx+1:], ">")
		parts := make([]string, 0, len(rawTokens)+1)
		for _, tok := range rawTokens {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if len(parts) == 0 || !strings.EqualFold(parts[len(parts)-1], tok) {
				parts = append(parts, tok)
			}
		}
		if len(parts) > 0 {
			// 若最后一个 token 已经是国内骨干，直接连接；否则回退到 lbl
			return strings.Join(parts, " → ")
		}
	}
	return lbl
}
