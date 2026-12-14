package geo

import (
	"math"
	"sort"
	"strings"
)

// RawTraceHop 为供 pkg/geo 提取地理途经点使用的轻量输入结构（不依赖 pkg/model，避免循环引用）。
type RawTraceHop struct {
	TTL            int
	ASN            string
	Location       string
	RTTMs          float64
	Timeout        bool
	Tag            string
	ManualOverride bool    // 管理员按 IP 人工标定过位置：地球途经点与入境口岸完全以此为准
	OverrideIATA   string  // 人工标定 IATA 机场代码（大写）
	OverrideLabel  string  // 人工标定文字说明
	OverrideLat    float64 // 人工标定纬度（0 表示按 OverrideIATA 自动查表）
	OverrideLon    float64 // 人工标定经度（0 表示按 OverrideIATA 自动查表）
}

// TraceIATACatalogItem 为前端人工标定位置下拉/自动补全提供的标准 IATA 机场坐标项。
type TraceIATACatalogItem struct {
	Code  string  `json:"code"`
	Label string  `json:"label"`
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
}

// TraceWaypoint 描述经过去噪与物理光速校验后的脱敏途经城市节点（严禁含 IP 或主机名）。
type TraceWaypoint struct {
	Label string  `json:"label"`
	Code  string  `json:"code,omitempty"`
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
	RTTMs float64 `json:"rtt_ms,omitempty"`
	Tag   string  `json:"tag,omitempty"`
	ASN   string  `json:"asn,omitempty"`
}

type cityCoordEntry struct {
	label    string
	code     string
	lat      float64
	lon      float64
	keywords []string // 越具体越靠前匹配
}

// ignoredLocationFragments 过滤明显无效、泛化或已知被用于内网/骨干错标的 NextTrace location 文本。
var ignoredLocationFragments = []string{
	"国防部网络信息中心",
	"dod network",
	"瓦努阿图",
	"vanuatu",
	"局域网",
	"保留地址",
	"本机",
	"私有",
	"lan",
	"private",
	"anycast",
	"rfc1918",
	"shared address",
	"iana",
	"unknown",
	"未知",
}

// traceCityEntries 覆盖中国大陆骨干城、港澳台、亚太、欧洲、北美、拉美与中东非主流 POP 城市中英文地名。
var traceCityEntries = []cityCoordEntry{
	// 中国大陆（具体城市优先于省级兜底）
	{label: "北京", code: "PEK", lat: 39.9042, lon: 116.4074, keywords: []string{"清华园", "北京", "beijing"}},
	{label: "上海", code: "SHA", lat: 31.2304, lon: 121.4737, keywords: []string{"上海", "shanghai"}},
	{label: "广州", code: "CAN", lat: 23.1291, lon: 113.2644, keywords: []string{"广州", "guangzhou"}},
	{label: "深圳", code: "SZX", lat: 22.5431, lon: 114.0579, keywords: []string{"深圳", "shenzhen"}},
	{label: "东莞", code: "DGM", lat: 23.0207, lon: 113.7518, keywords: []string{"东莞", "dongguan"}},
	{label: "佛山", code: "FUO", lat: 23.0215, lon: 113.1214, keywords: []string{"佛山", "foshan"}},
	{label: "珠海", code: "ZUH", lat: 22.2707, lon: 113.5767, keywords: []string{"珠海", "zhuhai"}},
	{label: "杭州", code: "HGH", lat: 30.2741, lon: 120.1551, keywords: []string{"杭州", "hangzhou"}},
	{label: "宁波", code: "NGB", lat: 29.8683, lon: 121.5440, keywords: []string{"宁波", "ningbo"}},
	{label: "南京", code: "NKG", lat: 32.0603, lon: 118.7969, keywords: []string{"南京", "nanjing"}},
	{label: "苏州", code: "SZV", lat: 31.2989, lon: 120.5853, keywords: []string{"苏州", "suzhou"}},
	{label: "无锡", code: "WUX", lat: 31.4912, lon: 120.3119, keywords: []string{"无锡", "wuxi"}},
	{label: "泰州", code: "YTY", lat: 32.4558, lon: 119.9231, keywords: []string{"泰州", "taizhou"}},
	{label: "郑州", code: "CGO", lat: 34.7466, lon: 113.6253, keywords: []string{"郑州", "zhengzhou"}},
	{label: "西安", code: "XIY", lat: 34.3416, lon: 108.9398, keywords: []string{"西安", "xi'an", "xian", "陕西"}},
	{label: "济南", code: "TNA", lat: 36.6512, lon: 117.1201, keywords: []string{"济南", "jinan", "山东"}},
	{label: "青岛", code: "TAO", lat: 36.0671, lon: 120.3826, keywords: []string{"青岛", "qingdao"}},
	{label: "武汉", code: "WUH", lat: 30.5928, lon: 114.3055, keywords: []string{"武汉", "wuhan", "湖北"}},
	{label: "成都", code: "CTU", lat: 30.5728, lon: 104.0668, keywords: []string{"成都", "chengdu", "四川"}},
	{label: "重庆", code: "CKG", lat: 29.5630, lon: 106.5516, keywords: []string{"重庆", "chongqing"}},
	{label: "天津", code: "TSN", lat: 39.3434, lon: 117.3616, keywords: []string{"天津", "tianjin"}},
	{label: "厦门", code: "XMN", lat: 24.4798, lon: 118.0894, keywords: []string{"厦门", "xiamen"}},
	{label: "福州", code: "FOC", lat: 26.0745, lon: 119.2965, keywords: []string{"福州", "fuzhou", "福建"}},
	{label: "长沙", code: "CSX", lat: 28.2282, lon: 112.9388, keywords: []string{"长沙", "changsha", "湖南"}},
	{label: "合肥", code: "HFE", lat: 31.8206, lon: 117.2272, keywords: []string{"合肥", "hefei", "安徽"}},
	{label: "沈阳", code: "SHE", lat: 41.8057, lon: 123.4315, keywords: []string{"沈阳", "shenyang", "辽宁"}},
	{label: "大连", code: "DLC", lat: 38.9140, lon: 121.6147, keywords: []string{"大连", "dalian"}},
	{label: "哈尔滨", code: "HRB", lat: 45.8038, lon: 126.5349, keywords: []string{"哈尔滨", "harbin"}},
	{label: "昆明", code: "KMG", lat: 24.8801, lon: 102.8329, keywords: []string{"昆明", "kunming", "云南"}},
	{label: "南宁", code: "NNG", lat: 22.8170, lon: 108.3665, keywords: []string{"南宁", "nanning", "广西"}},
	{label: "贵阳", code: "KWE", lat: 26.6470, lon: 106.6302, keywords: []string{"贵阳", "guiyang", "贵州"}},
	{label: "海口", code: "HAK", lat: 20.0440, lon: 110.1999, keywords: []string{"海口", "三亚", "海南", "haikou", "hainan"}},
	{label: "乌鲁木齐", code: "URC", lat: 43.8256, lon: 87.6168, keywords: []string{"乌鲁木齐", "新疆", "urumqi"}},
	{label: "兰州", code: "LHW", lat: 36.0611, lon: 103.8343, keywords: []string{"兰州", "lanzhou", "甘肃"}},
	{label: "呼和浩特", code: "HET", lat: 40.8424, lon: 111.7492, keywords: []string{"呼和浩特", "内蒙古"}},
	{label: "拉萨", code: "LXA", lat: 29.6525, lon: 91.1721, keywords: []string{"拉萨", "西藏", "lhasa"}},
	{label: "石家庄", code: "SJW", lat: 38.0428, lon: 114.5149, keywords: []string{"石家庄", "河北"}},
	{label: "太原", code: "TYN", lat: 37.8706, lon: 112.5489, keywords: []string{"太原", "山西"}},
	{label: "南昌", code: "KHN", lat: 28.6829, lon: 115.8582, keywords: []string{"南昌", "江西"}},

	// 港澳台 & 亚太
	{label: "香港", code: "HKG", lat: 22.3193, lon: 114.1694, keywords: []string{"香港", "hong kong", "hongkong"}},
	{label: "澳门", code: "MFM", lat: 22.1987, lon: 113.5439, keywords: []string{"澳门", "macau", "macao"}},
	{label: "台北", code: "TPE", lat: 25.0330, lon: 121.5654, keywords: []string{"台北", "新北", "台湾", "taipei"}},
	{label: "高雄", code: "KHH", lat: 22.6273, lon: 120.3014, keywords: []string{"高雄", "kaohsiung"}},
	{label: "东京", code: "NRT", lat: 35.6762, lon: 139.6503, keywords: []string{"东京", "千叶", "横滨", "横浜", "埼玉", "tokyo", "chiba"}},
	{label: "大阪", code: "KIX", lat: 34.6937, lon: 135.5023, keywords: []string{"大阪", "osaka"}},
	{label: "名古屋", code: "NGO", lat: 35.1815, lon: 136.9066, keywords: []string{"名古屋", "丰桥", "爱知", "nagoya", "toyohashi"}},
	{label: "福冈", code: "FUK", lat: 33.5902, lon: 130.4017, keywords: []string{"福冈", "fukuoka"}},
	{label: "首尔", code: "ICN", lat: 37.5665, lon: 126.9780, keywords: []string{"首尔", "仁川", "seoul"}},
	{label: "釜山", code: "PUS", lat: 35.1796, lon: 129.0756, keywords: []string{"釜山", "busan"}},
	{label: "新加坡", code: "SIN", lat: 1.3521, lon: 103.8198, keywords: []string{"新加坡", "singapore"}},
	{label: "吉隆坡", code: "KUL", lat: 3.1390, lon: 101.6869, keywords: []string{"吉隆坡", "kuala lumpur", "cyberjaya"}},
	{label: "曼谷", code: "BKK", lat: 13.7563, lon: 100.5018, keywords: []string{"曼谷", "bangkok"}},
	{label: "马尼拉", code: "MNL", lat: 14.5995, lon: 120.9842, keywords: []string{"马尼拉", "manila"}},
	{label: "胡志明", code: "SGN", lat: 10.8231, lon: 106.6297, keywords: []string{"胡志明", "ho chi minh"}},
	{label: "河内", code: "HAN", lat: 21.0285, lon: 105.8542, keywords: []string{"河内", "hanoi"}},
	{label: "雅加达", code: "CGK", lat: -6.2088, lon: 106.8456, keywords: []string{"雅加达", "jakarta"}},
	{label: "孟买", code: "BOM", lat: 19.0760, lon: 72.8777, keywords: []string{"孟买", "mumbai"}},
	{label: "新德里", code: "DEL", lat: 28.6139, lon: 77.2090, keywords: []string{"新德里", "德里", "delhi"}},
	{label: "悉尼", code: "SYD", lat: -33.8688, lon: 151.2093, keywords: []string{"悉尼", "sydney"}},
	{label: "墨尔本", code: "MEL", lat: -37.8136, lon: 144.9631, keywords: []string{"墨尔本", "melbourne"}},
	{label: "奥克兰", code: "AKL", lat: -36.8485, lon: 174.7633, keywords: []string{"奥克兰", "auckland"}},
	{label: "迪拜", code: "DXB", lat: 25.2048, lon: 55.2708, keywords: []string{"迪拜", "富查伊拉", "dubai", "fujairah"}},

	// 欧洲 & 周边
	{label: "法兰克福", code: "FRA", lat: 50.1109, lon: 8.6821, keywords: []string{"法兰克福", "frankfurt"}},
	{label: "杜塞尔多夫", code: "DUS", lat: 51.2277, lon: 6.7735, keywords: []string{"杜塞尔多夫", "dusseldorf", "düsseldorf"}},
	{label: "慕尼黑", code: "MUC", lat: 48.1351, lon: 11.5820, keywords: []string{"慕尼黑", "munich"}},
	{label: "柏林", code: "BER", lat: 52.5200, lon: 13.4050, keywords: []string{"柏林", "berlin"}},
	{label: "汉堡", code: "HAM", lat: 53.5511, lon: 9.9937, keywords: []string{"汉堡", "hamburg"}},
	{label: "阿姆斯特丹", code: "AMS", lat: 52.3676, lon: 4.9041, keywords: []string{"阿姆斯特丹", "amsterdam"}},
	{label: "伦敦", code: "LHR", lat: 51.5074, lon: -0.1278, keywords: []string{"伦敦", "london"}},
	{label: "都柏林", code: "DUB", lat: 53.3498, lon: -6.2603, keywords: []string{"都柏林", "dublin"}},
	{label: "巴黎", code: "CDG", lat: 48.8566, lon: 2.3522, keywords: []string{"巴黎", "paris"}},
	{label: "马赛", code: "MRS", lat: 43.2965, lon: 5.3698, keywords: []string{"马赛", "marseille"}},
	{label: "布鲁塞尔", code: "BRU", lat: 50.8503, lon: 4.3517, keywords: []string{"布鲁塞尔", "brussels"}},
	{label: "苏黎世", code: "ZRH", lat: 47.3769, lon: 8.5417, keywords: []string{"苏黎世", "zurich", "zürich"}},
	{label: "维也纳", code: "VIE", lat: 48.2082, lon: 16.3738, keywords: []string{"维也纳", "vienna"}},
	{label: "布拉格", code: "PRG", lat: 50.0755, lon: 14.4378, keywords: []string{"布拉格", "prague"}},
	{label: "马德里", code: "MAD", lat: 40.4168, lon: -3.7038, keywords: []string{"马德里", "madrid"}},
	{label: "里斯本", code: "LIS", lat: 38.7223, lon: -9.1393, keywords: []string{"里斯本", "lisbon"}},
	{label: "米兰", code: "MXP", lat: 45.4642, lon: 9.1900, keywords: []string{"米兰", "milan"}},
	{label: "斯德哥尔摩", code: "ARN", lat: 59.3293, lon: 18.0686, keywords: []string{"斯德哥尔摩", "stockholm"}},
	{label: "哥本哈根", code: "CPH", lat: 55.6761, lon: 12.5683, keywords: []string{"哥本哈根", "copenhagen"}},
	{label: "奥斯陆", code: "OSL", lat: 59.9139, lon: 10.7522, keywords: []string{"奥斯陆", "oslo"}},
	{label: "赫尔辛基", code: "HEL", lat: 60.1699, lon: 24.9384, keywords: []string{"赫尔辛基", "helsinki"}},
	{label: "华沙", code: "WAW", lat: 52.2297, lon: 21.0122, keywords: []string{"华沙", "warsaw"}},
	{label: "索非亚", code: "SOF", lat: 42.6977, lon: 23.3219, keywords: []string{"索非亚", "sofia"}},
	{label: "伊斯坦布尔", code: "IST", lat: 41.0082, lon: 28.9784, keywords: []string{"伊斯坦布尔", "istanbul"}},
	{label: "莫斯科", code: "SVO", lat: 55.7558, lon: 37.6173, keywords: []string{"莫斯科", "moscow"}},
	{label: "约翰内斯堡", code: "JNB", lat: -26.2041, lon: 28.0473, keywords: []string{"约翰内斯堡", "johannesburg"}},

	// 北美 & 拉美
	{label: "圣何塞", code: "SJC", lat: 37.3382, lon: -121.8863, keywords: []string{"圣何塞", "帕洛阿托", "弗里蒙特", "圣克拉拉", "san jose", "palo alto", "fremont", "santa clara"}},
	{label: "旧金山", code: "SFO", lat: 37.7749, lon: -122.4194, keywords: []string{"旧金山", "三藩", "san francisco"}},
	{label: "洛杉矶", code: "LAX", lat: 34.0522, lon: -118.2437, keywords: []string{"洛杉矶", "los angeles"}},
	{label: "西雅图", code: "SEA", lat: 47.6062, lon: -122.3321, keywords: []string{"西雅图", "埃弗里特", "seattle", "everett"}},
	{label: "波特兰", code: "PDX", lat: 45.5152, lon: -122.6784, keywords: []string{"波特兰", "portland"}},
	{label: "菲尼克斯", code: "PHX", lat: 33.4484, lon: -112.0740, keywords: []string{"菲尼克斯", "凤凰城", "phoenix"}},
	{label: "拉斯维加斯", code: "LAS", lat: 36.1699, lon: -115.1398, keywords: []string{"拉斯维加斯", "las vegas"}},
	{label: "丹佛", code: "DEN", lat: 39.7392, lon: -104.9903, keywords: []string{"丹佛", "denver"}},
	{label: "达拉斯", code: "DFW", lat: 32.7767, lon: -96.7970, keywords: []string{"达拉斯", "dallas"}},
	{label: "休斯顿", code: "IAH", lat: 29.7604, lon: -95.3698, keywords: []string{"休斯顿", "houston"}},
	{label: "芝加哥", code: "ORD", lat: 41.8781, lon: -87.6298, keywords: []string{"芝加哥", "chicago"}},
	{label: "亚特兰大", code: "ATL", lat: 33.7490, lon: -84.3880, keywords: []string{"亚特兰大", "atlanta"}},
	{label: "阿什本", code: "IAD", lat: 39.0438, lon: -77.4874, keywords: []string{"阿什本", "华盛顿", "ashburn", "washington"}},
	{label: "纽约", code: "JFK", lat: 40.7128, lon: -74.0060, keywords: []string{"纽约", "纽瓦克", "new york", "newark"}},
	{label: "波士顿", code: "BOS", lat: 42.3601, lon: -71.0589, keywords: []string{"波士顿", "boston"}},
	{label: "迈阿密", code: "MIA", lat: 25.7617, lon: -80.1918, keywords: []string{"迈阿密", "miami"}},
	{label: "温哥华", code: "YVR", lat: 49.2827, lon: -123.1207, keywords: []string{"温哥华", "vancouver"}},
	{label: "多伦多", code: "YYZ", lat: 43.6532, lon: -79.3832, keywords: []string{"多伦多", "toronto"}},
	{label: "蒙特利尔", code: "YUL", lat: 45.5017, lon: -73.5673, keywords: []string{"蒙特利尔", "montreal", "montréal"}},
	{label: "圣保罗", code: "GRU", lat: -23.5505, lon: -46.6333, keywords: []string{"圣保罗", "sao paulo", "são paulo"}},
}

// LookupIATACoord 统一从全球路由 POP 城市表与主机机房 Catalog 中按 IATA 三字码解析标准坐标。
func LookupIATACoord(iata string) (label, code string, lat, lon float64, ok bool) {
	up := strings.ToUpper(strings.TrimSpace(iata))
	if up == "" {
		return "", "", 0, 0, false
	}
	for _, ent := range traceCityEntries {
		if strings.EqualFold(ent.code, up) {
			return ent.label, ent.code, ent.lat, ent.lon, true
		}
	}
	if loc, found := Lookup(up); found {
		lbl := loc.City
		if lbl == "" {
			lbl = loc.IATA
		}
		return lbl, loc.IATA, loc.Lat, loc.Lon, true
	}
	return "", "", 0, 0, false
}

// ListTraceIATACatalog 返回去重排序后的全部内置 IATA 城市坐标目录（供前端人工标定位置自动补全）。
func ListTraceIATACatalog() []TraceIATACatalogItem {
	seen := make(map[string]TraceIATACatalogItem, len(traceCityEntries)+len(Catalog))
	for _, ent := range traceCityEntries {
		up := strings.ToUpper(ent.code)
		if _, exists := seen[up]; !exists {
			seen[up] = TraceIATACatalogItem{Code: up, Label: ent.label, Lat: ent.lat, Lon: ent.lon}
		}
	}
	for code, loc := range Catalog {
		up := strings.ToUpper(code)
		if _, exists := seen[up]; !exists {
			lbl := loc.City
			if lbl == "" {
				lbl = up
			}
			seen[up] = TraceIATACatalogItem{Code: up, Label: lbl, Lat: loc.Lat, Lon: loc.Lon}
		}
	}
	out := make([]TraceIATACatalogItem, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Code < out[j].Code
	})
	return out
}

// ResolveTraceLocation 将 NextTrace 单跳 location 文本解析为具体城市坐标（忽略纯国家名与已知脏值）。
func ResolveTraceLocation(raw string) (label, code string, lat, lon float64, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", 0, 0, false
	}
	lower := strings.ToLower(s)
	for _, bad := range ignoredLocationFragments {
		if strings.Contains(lower, bad) {
			return "", "", 0, 0, false
		}
	}
	for _, ent := range traceCityEntries {
		for _, kw := range ent.keywords {
			if strings.Contains(lower, kw) {
				return ent.label, ent.code, ent.lat, ent.lon, true
			}
		}
	}
	return "", "", 0, 0, false
}

func formatASN(asn string) string {
	s := strings.TrimSpace(asn)
	if s == "" {
		return ""
	}
	up := strings.ToUpper(s)
	if strings.HasPrefix(up, "AS") {
		return up
	}
	return "AS" + s
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	return math.Round(v*10) / 10
}

func resolveManualTraceHop(h RawTraceHop) (label, code string, lat, lon float64, ok bool) {
	if !h.ManualOverride || strings.TrimSpace(h.OverrideIATA) == "" {
		return "", "", 0, 0, false
	}
	code = strings.ToUpper(strings.TrimSpace(h.OverrideIATA))
	lat, lon = h.OverrideLat, h.OverrideLon
	label = strings.TrimSpace(h.OverrideLabel)
	if (lat == 0 && lon == 0) || label == "" {
		if cLabel, cCode, cLat, cLon, found := LookupIATACoord(code); found {
			code = cCode
			if lat == 0 && lon == 0 {
				lat, lon = cLat, cLon
			}
			if label == "" {
				label = cLabel
			}
		}
	}
	if lat == 0 && lon == 0 {
		return "", "", 0, 0, false
	}
	if label == "" {
		label = code
	}
	return label, code, lat, lon, true
}

type tracePoint struct {
	lat, lon float64
}

func (p tracePoint) distance(q tracePoint) float64 {
	return HaversineKM(p.lat, p.lon, q.lat, q.lon)
}

type traceRoute struct {
	src, dst       tracePoint
	hasSrc, hasDst bool
	dstCode        string
	directKM       float64
}

func newTraceRoute(lat, lon float64, dstIATA string) traceRoute {
	dst, found := Lookup(dstIATA)
	r := traceRoute{
		src:     tracePoint{lat, lon},
		dst:     tracePoint{dst.Lat, dst.Lon},
		hasSrc:  (lat != 0 || lon != 0) && !math.IsNaN(lat) && !math.IsNaN(lon),
		hasDst:  found,
		dstCode: dst.IATA,
	}
	if r.hasSrc && r.hasDst {
		r.directKM = r.src.distance(r.dst)
	}
	return r
}

// 同 TTL 投票、相邻城市合并和绕路判断都保留原始 RTT 与有效 RTT 的区别。
type traceCandidate struct {
	tracePoint
	label, code         string
	tag, asn            string
	rtt, effRTT, maxEff float64
	ttlCount            int
	manual              bool
}

func (r *traceRoute) atDestination(c traceCandidate) bool {
	// 管理员标定了与终点不同的城市时，不能因距离近而吞掉标定。
	return r.hasDst && (strings.EqualFold(c.code, r.dstCode) || !c.manual && c.distance(r.dst) < 95)
}

// ExtractTraceWaypoints 按 TTL 还原可信的中间城市，输出不含起终点或原始地址。
// 同一 TTL 的多条路径先按城市校验时延、投票，再依次检查整条路径的绕路和回弹。
func ExtractTraceWaypoints(srcLat, srcLon float64, dstIATA string, hops []RawTraceHop) []TraceWaypoint {
	if len(hops) == 0 {
		return nil
	}
	route := newTraceRoute(srcLat, srcLon, dstIATA)
	groups := route.groupHops(hops)
	groups, lastRTT := route.filterByRTT(groups)
	if len(groups) == 0 {
		return nil
	}
	path, dstRTT := route.selectPath(groups, lastRTT)
	path = route.removeDetours(path, dstRTT)
	return traceWaypoints(removeBounces(path))
}

func traceWaypoints(path []traceCandidate) []TraceWaypoint {
	if len(path) == 0 {
		return nil
	}
	// 最多展示 8 个核心途经点，保留线路顺序。
	out := make([]TraceWaypoint, min(len(path), 8))
	for i, c := range path[:len(out)] {
		out[i] = TraceWaypoint{Label: c.label, Code: c.code, Lat: c.lat, Lon: c.lon, RTTMs: round1(c.rtt), Tag: c.tag, ASN: formatASN(c.asn)}
	}
	return out
}
