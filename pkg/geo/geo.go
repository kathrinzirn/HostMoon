package geo

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"strings"
)

// Region 定义全球四大区域与本地网络划分。
type Region string

const (
	RegionAPAC Region = "APAC"
	RegionNA   Region = "NA"
	RegionEU   Region = "EU"
	RegionCN   Region = "CN"
	RegionHOME Region = "HOME"
)

// Location 描述机房/城市的地理坐标与地区归属。
type Location struct {
	IATA        string  `json:"iata"`
	City        string  `json:"city"`
	CountryCode string  `json:"country_code"`
	Flag        string  `json:"flag"`
	Region      Region  `json:"region"`
	Lat         float64 `json:"lat"`
	Lon         float64 `json:"lon"`
}

// Catalog 内置主流云机房 IATA 三字码坐标库，供前端地理飞线图与地区看板自动落点。
var Catalog = map[string]Location{
	// 国内城市和四网探测共用 china_cities.json。
	// 亚太 APAC
	"HKG": {IATA: "HKG", City: "Hong Kong", CountryCode: "HK", Flag: "🇭🇰", Region: RegionAPAC, Lat: 22.3193, Lon: 114.1694},
	"MFM": {IATA: "MFM", City: "Macau", CountryCode: "MO", Flag: "🇲🇴", Region: RegionAPAC, Lat: 22.1987, Lon: 113.5439},
	"TPE": {IATA: "TPE", City: "Taipei", CountryCode: "TW", Flag: "🇹🇼", Region: RegionAPAC, Lat: 25.0330, Lon: 121.5654},
	"NRT": {IATA: "NRT", City: "Tokyo", CountryCode: "JP", Flag: "🇯🇵", Region: RegionAPAC, Lat: 35.6762, Lon: 139.6503},
	"HND": {IATA: "HND", City: "Tokyo", CountryCode: "JP", Flag: "🇯🇵", Region: RegionAPAC, Lat: 35.6762, Lon: 139.6503},
	"KIX": {IATA: "KIX", City: "Osaka", CountryCode: "JP", Flag: "🇯🇵", Region: RegionAPAC, Lat: 34.6937, Lon: 135.5023},
	"ICN": {IATA: "ICN", City: "Seoul", CountryCode: "KR", Flag: "🇰🇷", Region: RegionAPAC, Lat: 37.5665, Lon: 126.9780},
	"SIN": {IATA: "SIN", City: "Singapore", CountryCode: "SG", Flag: "🇸🇬", Region: RegionAPAC, Lat: 1.3521, Lon: 103.8198},
	"SYD": {IATA: "SYD", City: "Sydney", CountryCode: "AU", Flag: "🇦🇺", Region: RegionAPAC, Lat: -33.8688, Lon: 151.2093},
	"MEL": {IATA: "MEL", City: "Melbourne", CountryCode: "AU", Flag: "🇦🇺", Region: RegionAPAC, Lat: -37.8136, Lon: 144.9631},
	"AKL": {IATA: "AKL", City: "Auckland", CountryCode: "NZ", Flag: "🇳🇿", Region: RegionAPAC, Lat: -36.8485, Lon: 174.7633},
	"KUL": {IATA: "KUL", City: "Kuala Lumpur", CountryCode: "MY", Flag: "🇲🇾", Region: RegionAPAC, Lat: 3.1390, Lon: 101.6869},
	"BKK": {IATA: "BKK", City: "Bangkok", CountryCode: "TH", Flag: "🇹🇭", Region: RegionAPAC, Lat: 13.7563, Lon: 100.5018},
	"MNL": {IATA: "MNL", City: "Manila", CountryCode: "PH", Flag: "🇵🇭", Region: RegionAPAC, Lat: 14.5995, Lon: 120.9842},
	"SGN": {IATA: "SGN", City: "Ho Chi Minh City", CountryCode: "VN", Flag: "🇻🇳", Region: RegionAPAC, Lat: 10.8231, Lon: 106.6297},
	"CGK": {IATA: "CGK", City: "Jakarta", CountryCode: "ID", Flag: "🇮🇩", Region: RegionAPAC, Lat: -6.2088, Lon: 106.8456},
	"BOM": {IATA: "BOM", City: "Mumbai", CountryCode: "IN", Flag: "🇮🇳", Region: RegionAPAC, Lat: 19.0760, Lon: 72.8777},
	"DEL": {IATA: "DEL", City: "New Delhi", CountryCode: "IN", Flag: "🇮🇳", Region: RegionAPAC, Lat: 28.6139, Lon: 77.2090},
	"DXB": {IATA: "DXB", City: "Dubai", CountryCode: "AE", Flag: "🇦🇪", Region: RegionAPAC, Lat: 25.2048, Lon: 55.2708},
	// 北美与拉美 NA
	"SJC": {IATA: "SJC", City: "San Jose", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 37.3382, Lon: -121.8863},
	"SFO": {IATA: "SFO", City: "San Francisco", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 37.7749, Lon: -122.4194},
	"LAX": {IATA: "LAX", City: "Los Angeles", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 34.0522, Lon: -118.2437},
	"SEA": {IATA: "SEA", City: "Seattle", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 47.6062, Lon: -122.3321},
	"PAE": {IATA: "PAE", City: "Everett / Seattle", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 47.9063, Lon: -122.2816},
	"PDX": {IATA: "PDX", City: "Portland", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 45.5152, Lon: -122.6784},
	"PHX": {IATA: "PHX", City: "Phoenix", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 33.4484, Lon: -112.0740},
	"LAS": {IATA: "LAS", City: "Las Vegas", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 36.1699, Lon: -115.1398},
	"DEN": {IATA: "DEN", City: "Denver", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 39.7392, Lon: -104.9903},
	"DFW": {IATA: "DFW", City: "Dallas", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 32.7767, Lon: -96.7970},
	"ORD": {IATA: "ORD", City: "Chicago", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 41.8781, Lon: -87.6298},
	"ATL": {IATA: "ATL", City: "Atlanta", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 33.7490, Lon: -84.3880},
	"IAD": {IATA: "IAD", City: "Ashburn", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 39.0438, Lon: -77.4874},
	"JFK": {IATA: "JFK", City: "New York", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 40.7128, Lon: -74.0060},
	"BOS": {IATA: "BOS", City: "Boston", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 42.3601, Lon: -71.0589},
	"MIA": {IATA: "MIA", City: "Miami", CountryCode: "US", Flag: "🇺🇸", Region: RegionNA, Lat: 25.7617, Lon: -80.1918},
	"YVR": {IATA: "YVR", City: "Vancouver", CountryCode: "CA", Flag: "🇨🇦", Region: RegionNA, Lat: 49.2827, Lon: -123.1207},
	"YYZ": {IATA: "YYZ", City: "Toronto", CountryCode: "CA", Flag: "🇨🇦", Region: RegionNA, Lat: 43.6532, Lon: -79.3832},
	"MEX": {IATA: "MEX", City: "Mexico City", CountryCode: "MX", Flag: "🇲🇽", Region: RegionNA, Lat: 19.4326, Lon: -99.1332},
	"GRU": {IATA: "GRU", City: "Sao Paulo", CountryCode: "BR", Flag: "🇧🇷", Region: RegionNA, Lat: -23.5505, Lon: -46.6333},
	"SCL": {IATA: "SCL", City: "Santiago", CountryCode: "CL", Flag: "🇨🇱", Region: RegionNA, Lat: -33.4489, Lon: -70.6693},
	// 欧洲与周边 EU
	"FRA": {IATA: "FRA", City: "Frankfurt", CountryCode: "DE", Flag: "🇩🇪", Region: RegionEU, Lat: 50.1109, Lon: 8.6821},
	"MUC": {IATA: "MUC", City: "Munich", CountryCode: "DE", Flag: "🇩🇪", Region: RegionEU, Lat: 48.1351, Lon: 11.5820},
	"DUS": {IATA: "DUS", City: "Dusseldorf", CountryCode: "DE", Flag: "🇩🇪", Region: RegionEU, Lat: 51.2277, Lon: 6.7735},
	"AMS": {IATA: "AMS", City: "Amsterdam", CountryCode: "NL", Flag: "🇳🇱", Region: RegionEU, Lat: 52.3676, Lon: 4.9041},
	"LHR": {IATA: "LHR", City: "London", CountryCode: "GB", Flag: "🇬🇧", Region: RegionEU, Lat: 51.5074, Lon: -0.1278},
	"DUB": {IATA: "DUB", City: "Dublin", CountryCode: "IE", Flag: "🇮🇪", Region: RegionEU, Lat: 53.3498, Lon: -6.2603},
	"CDG": {IATA: "CDG", City: "Paris", CountryCode: "FR", Flag: "🇫🇷", Region: RegionEU, Lat: 48.8566, Lon: 2.3522},
	"BRU": {IATA: "BRU", City: "Brussels", CountryCode: "BE", Flag: "🇧🇪", Region: RegionEU, Lat: 50.8503, Lon: 4.3517},
	"ZRH": {IATA: "ZRH", City: "Zurich", CountryCode: "CH", Flag: "🇨🇭", Region: RegionEU, Lat: 47.3769, Lon: 8.5417},
	"VIE": {IATA: "VIE", City: "Vienna", CountryCode: "AT", Flag: "🇦🇹", Region: RegionEU, Lat: 48.2082, Lon: 16.3738},
	"PRG": {IATA: "PRG", City: "Prague", CountryCode: "CZ", Flag: "🇨🇿", Region: RegionEU, Lat: 50.0755, Lon: 14.4378},
	"MAD": {IATA: "MAD", City: "Madrid", CountryCode: "ES", Flag: "🇪🇸", Region: RegionEU, Lat: 40.4168, Lon: -3.7038},
	"LIS": {IATA: "LIS", City: "Lisbon", CountryCode: "PT", Flag: "🇵🇹", Region: RegionEU, Lat: 38.7223, Lon: -9.1393},
	"MXP": {IATA: "MXP", City: "Milan", CountryCode: "IT", Flag: "🇮🇹", Region: RegionEU, Lat: 45.4642, Lon: 9.1900},
	"ARN": {IATA: "ARN", City: "Stockholm", CountryCode: "SE", Flag: "🇸🇪", Region: RegionEU, Lat: 59.3293, Lon: 18.0686},
	"CPH": {IATA: "CPH", City: "Copenhagen", CountryCode: "DK", Flag: "🇩🇰", Region: RegionEU, Lat: 55.6761, Lon: 12.5683},
	"OSL": {IATA: "OSL", City: "Oslo", CountryCode: "NO", Flag: "🇳🇴", Region: RegionEU, Lat: 59.9139, Lon: 10.7522},
	"HEL": {IATA: "HEL", City: "Helsinki", CountryCode: "FI", Flag: "🇫🇮", Region: RegionEU, Lat: 60.1699, Lon: 24.9384},
	"WAW": {IATA: "WAW", City: "Warsaw", CountryCode: "PL", Flag: "🇵🇱", Region: RegionEU, Lat: 52.2297, Lon: 21.0122},
	"SOF": {IATA: "SOF", City: "Sofia", CountryCode: "BG", Flag: "🇧🇬", Region: RegionEU, Lat: 42.6977, Lon: 23.3219},
	"IST": {IATA: "IST", City: "Istanbul", CountryCode: "TR", Flag: "🇹🇷", Region: RegionEU, Lat: 41.0082, Lon: 28.9784},
	"JNB": {IATA: "JNB", City: "Johannesburg", CountryCode: "ZA", Flag: "🇿🇦", Region: RegionEU, Lat: -26.2041, Lon: 28.0473},
}

var iataPattern = regexp.MustCompile(`\b([A-Z]{3})\b`)

// Lookup 根据三字码查找坐标信息。
func Lookup(iata string) (Location, bool) {
	loc, ok := Catalog[strings.ToUpper(strings.TrimSpace(iata))]
	return loc, ok
}

// InferFromName 尝试从节点名称（如 "🇯🇵 xTom >> NRT"）中自动推断 IATA 位置。
func InferFromName(name string) (Location, bool) {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "[home]") {
		loc := Catalog["PEK"]
		loc.Region = RegionHOME
		return loc, true
	}
	matches := iataPattern.FindAllString(strings.ToUpper(name), -1)
	for _, m := range matches {
		if loc, ok := Catalog[m]; ok {
			return loc, true
		}
	}
	return Location{}, false
}

// HaversineKM 计算两组经纬度坐标间的球面大圆距离（单位：千米）。
func HaversineKM(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadiusKM = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180.0
	dLon := (lon2 - lon1) * math.Pi / 180.0
	rLat1 := lat1 * math.Pi / 180.0
	rLat2 := lat2 * math.Pi / 180.0
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(rLat1)*math.Cos(rLat2)*math.Sin(dLon/2)*math.Sin(dLon/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(math.Max(0, 1-a)))
	return earthRadiusKM * c
}

func isValidGeoCoord(lat, lon float64) bool {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		return false
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return false
	}
	return lat != 0 || lon != 0
}

// ComputePathDistanceKM 沿脱敏途经点折线 [src, wp_1, ..., wp_k, dst] 累计球面大圆距离，
// 忽略 (0,0)、非法坐标与 <1km 的重复点；无有效途经点时退化为起终点直连距离。
func ComputePathDistanceKM(srcLat, srcLon, dstLat, dstLon float64, waypoints []TraceWaypoint) (pathKM, directKM float64, ok bool) {
	if !isValidGeoCoord(srcLat, srcLon) || !isValidGeoCoord(dstLat, dstLon) {
		return 0, 0, false
	}
	directKM = HaversineKM(srcLat, srcLon, dstLat, dstLon)
	if len(waypoints) == 0 {
		return directKM, directKM, true
	}
	prevLat, prevLon := srcLat, srcLon
	total := 0.0
	for _, wp := range waypoints {
		if !isValidGeoCoord(wp.Lat, wp.Lon) {
			continue
		}
		seg := HaversineKM(prevLat, prevLon, wp.Lat, wp.Lon)
		if seg < 1.0 {
			continue
		}
		total += seg
		prevLat, prevLon = wp.Lat, wp.Lon
	}
	lastSeg := HaversineKM(prevLat, prevLon, dstLat, dstLon)
	if lastSeg >= 1.0 {
		total += lastSeg
	}
	if total < directKM {
		total = directKM
	}
	return total, directKM, true
}

// preferIATABefore 用于同坐标/同距离机房的确定性排序（如东京优先 NRT 而非 HND）。
func preferIATABefore(a, b string) bool {
	if a == b {
		return false
	}
	if a == "NRT" && b == "HND" {
		return true
	}
	if a == "HND" && b == "NRT" {
		return false
	}
	if a == "SEA" && b == "PAE" {
		return true
	}
	if a == "PAE" && b == "SEA" {
		return false
	}
	return a < b
}

// NearestByCoord 根据 GeoIP 坐标、国家码与城市名匹配最近的机房 IATA 信息。
// 若同国家码下存在合理距离内的机房，优先同国匹配以避免跨国界错配（如深圳 CN 与香港 HK）。
func NearestByCoord(lat, lon float64, countryCode, city string) (Location, float64, bool) {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		return Location{}, 0, false
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return Location{}, 0, false
	}
	cc := strings.ToUpper(strings.TrimSpace(countryCode))
	cityNorm := strings.ToLower(strings.TrimSpace(city))

	// 1. 优先尝试同国家码（或未提供国家码时）城市名精确命中
	if cityNorm != "" {
		var cityMatch *Location
		for _, loc := range Catalog {
			if cc != "" && !strings.EqualFold(loc.CountryCode, cc) {
				continue
			}
			for _, part := range strings.Split(loc.City, "/") {
				if strings.ToLower(strings.TrimSpace(part)) == cityNorm {
					c := loc
					if cityMatch == nil || preferIATABefore(c.IATA, cityMatch.IATA) {
						cityMatch = &c
					}
				}
			}
		}
		if cityMatch != nil {
			dist := 0.0
			if lat != 0 || lon != 0 {
				dist = HaversineKM(lat, lon, cityMatch.Lat, cityMatch.Lon)
			}
			return *cityMatch, dist, true
		}
	}

	if lat == 0 && lon == 0 {
		return Location{}, 0, false
	}

	var bestAll Location
	bestAllDist := math.MaxFloat64
	hasAll := false

	var bestCountry Location
	bestCountryDist := math.MaxFloat64
	hasCountry := false

	for _, loc := range Catalog {
		d := HaversineKM(lat, lon, loc.Lat, loc.Lon)
		if !hasAll || d < bestAllDist-0.01 || (math.Abs(d-bestAllDist) <= 0.01 && preferIATABefore(loc.IATA, bestAll.IATA)) {
			bestAll = loc
			bestAllDist = d
			hasAll = true
		}
		if cc != "" && strings.EqualFold(loc.CountryCode, cc) {
			if !hasCountry || d < bestCountryDist-0.01 || (math.Abs(d-bestCountryDist) <= 0.01 && preferIATABefore(loc.IATA, bestCountry.IATA)) {
				bestCountry = loc
				bestCountryDist = d
				hasCountry = true
			}
		}
	}

	if hasCountry && (bestCountryDist <= 600 || (bestCountryDist <= 1500 && bestCountryDist <= bestAllDist*1.45)) {
		return bestCountry, bestCountryDist, true
	}
	if hasAll {
		return bestAll, bestAllDist, true
	}
	return Location{}, 0, false
}

var (
	asnPrefixPattern  = regexp.MustCompile(`(?i)^\s*AS\d+\s*[-:|]?\s*`)
	corpSuffixPattern = regexp.MustCompile(`(?i)(?:,\s*|\s+)(?:co\.?,?\s*ltd\.?|pte\.?,?\s*ltd\.?|pty\.?\s*ltd\.?|inc\.?|incorporated|llc|l\.l\.c\.?|ltd\.?|limited|corp\.?|corporation|gmbh|ag|s\.a\.?|s\.r\.l\.?|b\.v\.?|n\.v\.?|k\.k\.?|plc|sarl|s\.a\.r\.l\.?|holdings?)\.?\s*$`)
	multiSpacePattern = regexp.MustCompile(`\s+`)
)

// knownVendorRules 将常见云商 / 机房 / 运营商 ASN 组织名规范化为简洁易读的厂商名。
var knownVendorRules = []struct {
	needle string
	label  string
}{
	{"oracle", "Oracle"},
	{"alibaba", "Alibaba Cloud"},
	{"aliyun", "Alibaba Cloud"},
	{"alicloud", "Alibaba Cloud"},
	{"tencent", "Tencent Cloud"},
	{"amazon", "AWS"},
	{"google cloud", "Google Cloud"},
	{"google", "Google Cloud"},
	{"microsoft", "Azure"},
	{"cloudflare", "Cloudflare"},
	{"digitalocean", "DigitalOcean"},
	{"vultr", "Vultr"},
	{"constant company", "Vultr"},
	{"choopa", "Vultr"},
	{"linode", "Akamai / Linode"},
	{"akamai", "Akamai"},
	{"hetzner", "Hetzner"},
	{"ovh", "OVHcloud"},
	{"xtom", "xTom"},
	{"bandwagon", "BandwagonHost"},
	{"it7 networks", "BandwagonHost"},
	{"dmit", "DMIT"},
	{"misaka", "Misaka"},
	{"akile", "Akile"},
	{"greencloud", "GreenCloud"},
	{"racknerd", "RackNerd"},
	{"contabo", "Contabo"},
	{"netcup", "netcup"},
	{"scaleway", "Scaleway"},
	{"online s.a.s", "Scaleway"},
	{"buyvm", "BuyVM"},
	{"frantech", "BuyVM"},
	{"spartan host", "Spartan Host"},
	{"clawcloud", "ClawCloud"},
	{"huawei", "Huawei Cloud"},
	{"china telecom", "China Telecom"},
	{"chinanet", "China Telecom"},
	{"chinatelecom", "China Telecom"},
	{"china unicom", "China Unicom"},
	{"china169", "China Unicom"},
	{"china mobile", "China Mobile"},
	{"cernet", "CERNET"},
	{"hkbn", "HKBN"},
	{"pccw", "PCCW"},
	{"hkt", "HKT"},
	{"cogent", "Cogent"},
	{"hurricane electric", "Hurricane Electric"},
	{"leaseweb", "Leaseweb"},
	{"pavlov media", "Pavlov Media"},
}

// NormalizeVendorName 清洗 ASN 组织名（去除前导 AS 号与冗长公司后缀，并规范化常见云商名称）。
func NormalizeVendorName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = asnPrefixPattern.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	for _, rule := range knownVendorRules {
		if strings.Contains(lower, rule.needle) {
			return rule.label
		}
	}
	for i := 0; i < 4; i++ {
		next := strings.TrimSpace(corpSuffixPattern.ReplaceAllString(s, ""))
		next = strings.TrimRight(next, ",.;- ")
		if next == s || next == "" {
			break
		}
		s = next
	}
	s = multiSpacePattern.ReplaceAllString(strings.TrimSpace(s), " ")
	runes := []rune(s)
	if len(runes) > 64 {
		s = strings.TrimSpace(string(runes[:64]))
	}
	return s
}

// CountryFlag 将 2 位 ISO 国家码转换为国旗 Emoji（非法时返回空串）。
func CountryFlag(countryCode string) string {
	cc := strings.ToUpper(strings.TrimSpace(countryCode))
	if len(cc) != 2 || cc[0] < 'A' || cc[0] > 'Z' || cc[1] < 'A' || cc[1] > 'Z' {
		return ""
	}
	r1 := rune(0x1F1E6) + rune(cc[0]-'A')
	r2 := rune(0x1F1E6) + rune(cc[1]-'A')
	return string([]rune{r1, r2})
}

// ChinaISPTarget 定义中国四网（电信/联通/移动/教育网）延迟探测模板目标。
type ChinaISPTarget struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	City    string `json:"city"`
	IATA    string `json:"iata"`
	ISP     string `json:"isp"`
	ASN     string `json:"asn"`
	Family  string `json:"family"` // ipv4 | ipv6
	Address string `json:"address"`
	TCPPort int    `json:"tcp_port"` // TCP 探测端口（1–65535）
}

var probeHostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeProbeAddress 接受单个域名或同协议族的 IP 地址，拒绝 URL、端口和无效地址。
func NormalizeProbeAddress(address, family string) (string, error) {
	addr := strings.ToLower(strings.TrimSpace(address))
	if ip, err := netip.ParseAddr(addr); err == nil {
		if ip.Zone() != "" || ip.Is4In6() || ip.Is4() != (family == "ipv4") {
			return "", errors.New("请填写与协议族一致的 IP 地址")
		}
		return ip.String(), nil
	}
	addr = strings.TrimSuffix(addr, ".")
	// 禁止把拼错的 IPv4 地址当作域名。
	if len(addr) > 253 || strings.Trim(addr[strings.LastIndexByte(addr, '.')+1:], "0123456789") == "" {
		return "", errors.New("请填写有效域名或 IP 地址")
	}
	for _, label := range strings.Split(addr, ".") {
		if !probeHostLabel.MatchString(label) {
			return "", errors.New("请填写有效域名或 IP 地址")
		}
	}
	return addr, nil
}

// ChinaProbeASN 返回四网运营商的 ASN 数字部分。
func ChinaProbeASN(isp string) string {
	switch isp {
	case "电信":
		return "4134"
	case "联通":
		return "4837"
	case "移动":
		return "9808"
	case "教育网":
		return "4538"
	default:
		return ""
	}
}

// NormalizeChinaISPTargets 校验部分或完整模板。仅采信五个用户输入字段，名称、ASN 和 ID 由槽位决定。
func NormalizeChinaISPTargets(in []ChinaISPTarget) ([]ChinaISPTarget, error) {
	if limit := len(ChinaProbeCities) * 8; len(in) > limit {
		return nil, fmt.Errorf("四网模板最多支持 %d 个目标", limit)
	}
	out := make([]ChinaISPTarget, 0, len(in))
	slots := make(map[string]bool, len(in))
	addresses := make(map[string]bool, len(in))
	for i, t := range in {
		t.IATA = strings.ToUpper(strings.TrimSpace(t.IATA))
		t.ISP = strings.TrimSpace(t.ISP)
		t.Family = strings.ToLower(strings.TrimSpace(t.Family))
		city, ok := ChinaProbeCityByIATA(t.IATA)
		t.City = city.Name
		asn := ChinaProbeASN(t.ISP)
		if !ok || asn == "" || (t.Family != "ipv4" && t.Family != "ipv6") {
			return nil, fmt.Errorf("四网模板第 %d 项的城市、运营商或协议族无效", i+1)
		}
		if t.TCPPort < 1 || t.TCPPort > 65535 {
			return nil, fmt.Errorf("四网模板第 %d 项的 TCP 端口须为 1–65535", i+1)
		}
		addr, err := NormalizeProbeAddress(t.Address, t.Family)
		if err != nil {
			return nil, fmt.Errorf("四网模板第 %d 项：%w", i+1, err)
		}
		if !strings.ContainsAny(addr, ".:") {
			return nil, fmt.Errorf("四网模板第 %d 项须填写完整域名或 IP 地址", i+1)
		}
		t.Address = addr
		t.ID = t.Family + "-" + strings.ToLower(t.IATA) + "-" + asn
		t.Name = t.City + t.ISP + " (" + strings.ToUpper(t.Family) + ")"
		t.ASN = "AS" + asn
		if slots[t.ID] {
			return nil, fmt.Errorf("四网模板第 %d 项与已有目标的城市、运营商和协议族重复", i+1)
		}
		key := t.Family + "|" + t.Address
		if addresses[key] {
			return nil, fmt.Errorf("四网模板第 %d 项与同协议族的已有地址重复", i+1)
		}
		slots[t.ID], addresses[key] = true, true
		out = append(out, t)
	}
	return out, nil
}
