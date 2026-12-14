package nettrace

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

type irrCandidate struct {
	ASN       string
	PrefixLen int
	Source    string // APNIC, RIPE, ARIN, LACNIC, AFRINIC, RADB, CYMRU, ...
}

type asnCacheEntry struct {
	cands     []irrCandidate
	expiresAt time.Time
}

// ASNEnricher 为 NextTrace 缺失 ASN 的公网路由跳补全真实 BGP / RIR IRR 起源 ASN。
// 优先查询实时 BGP (Team Cymru DNS)，未进全局路由表的运营商骨干互联段再查询静态核心段与 RIPEstat IRR。
type ASNEnricher struct {
	lookupTXT func(ctx context.Context, name string) ([]string, error)
	fetchIRR  func(ctx context.Context, ip string) ([]irrCandidate, error)
	httpCli   *http.Client

	mu    sync.RWMutex
	cache map[string]asnCacheEntry
}

// NewASNEnricher 创建默认带 24h 缓存与并发控制的 ASN 补全器。
func NewASNEnricher() *ASNEnricher {
	cli := &http.Client{
		Timeout: 3500 * time.Millisecond,
	}
	e := &ASNEnricher{
		lookupTXT: net.DefaultResolver.LookupTXT,
		httpCli:   cli,
		cache:     make(map[string]asnCacheEntry),
	}
	e.fetchIRR = e.defaultFetchRIPEstatIRR
	return e
}

var (
	cidrCGNAT       = mustCIDR("100.64.0.0/10")
	cidrBenchmark   = mustCIDR("198.18.0.0/15")
	cidrTestNet1    = mustCIDR("192.0.2.0/24")
	cidrTestNet2    = mustCIDR("198.51.100.0/24")
	cidrTestNet3    = mustCIDR("203.0.113.0/24")
	cidrIPv6Doc     = mustCIDR("2001:db8::/32")
	cidrCTGNetV6    = mustCIDR("2400:9380::/32")
	cidrUnicom9929D = mustCIDR("210.14.160.0/20")
)

var knownCoreBackboneASNs = map[string]struct{}{
	"23764": {}, "4809": {}, "4134": {},
	"9929": {}, "10099": {}, "4837": {},
	"58807": {}, "58453": {}, "9808": {},
	"4538": {}, "23910": {},
}

var authoritativeRIRs = map[string]struct{}{
	"APNIC":   {},
	"RIPE":    {},
	"ARIN":    {},
	"LACNIC":  {},
	"AFRINIC": {},
	"CYMRU":   {},
}

func isPublicUnicastIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if cidrCGNAT.Contains(ip) || cidrBenchmark.Contains(ip) || cidrTestNet1.Contains(ip) || cidrTestNet2.Contains(ip) || cidrTestNet3.Contains(ip) || cidrIPv6Doc.Contains(ip) {
		return false
	}
	return true
}

func shouldSkipASNLookup(hop model.TraceHop, ip net.IP) bool {
	if !isPublicUnicastIP(ip) {
		return true
	}
	orgUp := strings.ToUpper(strings.TrimSpace(hop.Org))
	ispUp := strings.ToUpper(strings.TrimSpace(hop.ISP))
	// 跳过私有地址及云厂商内网私用 11.0.0.0/8 (NextTrace 常标注为 DOD)
	if orgUp == "DOD" || strings.Contains(orgUp, "RFC1918") || strings.Contains(orgUp, "RFC6598") || strings.Contains(orgUp, "LAN") || strings.Contains(ispUp, "RFC1918") {
		return true
	}
	return false
}

// staticUnannouncedBackboneASN 仅用于未向全球公网 BGP 广播、且 IRR 存在旧租户噪音的中国核心骨干接口段。
func staticUnannouncedBackboneASN(ip net.IP, hop model.TraceHop) string {
	if ip == nil {
		return ""
	}
	metaLow := strings.ToLower(hop.Org + " " + hop.ISP + " " + hop.Hostname)
	switch {
	case cidrCN2.Contains(ip):
		return "4809"
	case cidr163.Contains(ip):
		return "4134"
	case cidr4837.Contains(ip):
		return "4837"
	case cidr9929A.Contains(ip) || cidr9929B.Contains(ip):
		return "9929"
	case cidr9929C.Contains(ip) && (strings.Contains(metaLow, "cuii") || strings.Contains(metaLow, "cnc-backbone") || strings.Contains(metaLow, "unicom") || strings.Contains(metaLow, "联通")):
		return "9929"
	case cidrUnicom9929D.Contains(ip) && (strings.Contains(metaLow, "cnc-backbone") || strings.Contains(metaLow, "unicom") || strings.Contains(metaLow, "联通")):
		return "9929"
	case cidrCTGNetV6.Contains(ip):
		return "23764"
	default:
		return ""
	}
}

// EnrichHops 并发补全路由各跳中缺失的公网 ASN，供前端展示与线路归类使用。
func (e *ASNEnricher) EnrichHops(ctx context.Context, hops []model.TraceHop) {
	if e == nil || len(hops) == 0 {
		return
	}

	// 先收集 NextTrace 已经给出的路径上下文 ASN，便于多候选 IRR 归属精确消歧
	pathASNs := make(map[string]struct{})
	type pendingJob struct {
		ipStr string
		ip    net.IP
		hop   model.TraceHop
	}
	needMap := make(map[string]pendingJob)

	for i := range hops {
		h := &hops[i]
		if h.Timeout {
			continue
		}
		norm := normalizeASN(h.ASN)
		h.ASN = norm
		if norm != "" {
			pathASNs[norm] = struct{}{}
			continue
		}
		ipStr := strings.TrimSpace(h.IP)
		if ipStr == "" {
			continue
		}
		ip := net.ParseIP(ipStr)
		if shouldSkipASNLookup(*h, ip) {
			continue
		}
		if _, exists := needMap[ipStr]; !exists {
			needMap[ipStr] = pendingJob{ipStr: ipStr, ip: ip, hop: *h}
		}
	}
	if len(needMap) == 0 {
		return
	}

	enrichCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	candResults := make(map[string][]irrCandidate, len(needMap))
	var resMu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)

	for _, job := range needMap {
		wg.Add(1)
		sem <- struct{}{}
		go func(j pendingJob) {
			defer wg.Done()
			defer func() { <-sem }()
			cands := e.lookupCandidates(enrichCtx, j.ipStr, j.ip, j.hop)
			if len(cands) > 0 {
				resMu.Lock()
				candResults[j.ipStr] = cands
				resMu.Unlock()
			}
		}(job)
	}
	wg.Wait()

	// 先将单候选结果并入路径上下文，再对多候选（如 xTom 同网段多 ASN）做上下文消歧
	for _, cands := range candResults {
		if len(cands) == 1 && cands[0].ASN != "" {
			pathASNs[cands[0].ASN] = struct{}{}
		}
	}

	for i := range hops {
		h := &hops[i]
		if h.Timeout || h.ASN != "" {
			continue
		}
		ipStr := strings.TrimSpace(h.IP)
		cands := candResults[ipStr]
		if len(cands) == 0 {
			continue
		}
		if best := selectBestCandidate(cands, pathASNs); best != "" {
			h.ASN = best
		}
	}
}

func (e *ASNEnricher) lookupCandidates(ctx context.Context, ipStr string, ip net.IP, hop model.TraceHop) []irrCandidate {
	// 1. 优先命中进程缓存
	if cands, ok := e.getCache(ipStr); ok {
		return cands
	}

	// 2. 查询 Team Cymru 实时 BGP 路由表 DNS（最权威、毫秒级）
	if e.lookupTXT != nil {
		qCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
		cands := e.queryCymruDNS(qCtx, ip)
		cancel()
		if len(cands) > 0 {
			e.setCache(ipStr, cands, 24*time.Hour)
			return cands
		}
	}

	// 3. 未在全局 BGP 表宣告的中国专属骨干互联段精确映射
	if asn := staticUnannouncedBackboneASN(ip, hop); asn != "" {
		cands := []irrCandidate{{ASN: asn, PrefixLen: 128, Source: "STATIC"}}
		e.setCache(ipStr, cands, 24*time.Hour)
		return cands
	}

	// 4. 查询 RIPEstat Whois / IRR（覆盖所有未广播但已在 RIR/IRR 注册的运营商接口 IP，如 183.91.36.30 / 203.144.99.18）
	if e.fetchIRR != nil {
		qCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		cands, err := e.fetchIRR(qCtx, ipStr)
		cancel()
		if err == nil && len(cands) > 0 {
			e.setCache(ipStr, cands, 24*time.Hour)
			return cands
		}
		if err == nil {
			// 明确无记录时短缓存 15 分钟
			e.setCache(ipStr, nil, 15*time.Minute)
		}
	}
	return nil
}

func (e *ASNEnricher) getCache(ipStr string) ([]irrCandidate, bool) {
	e.mu.RLock()
	ent, ok := e.cache[ipStr]
	e.mu.RUnlock()
	if !ok || time.Now().After(ent.expiresAt) {
		return nil, false
	}
	return ent.cands, true
}

func (e *ASNEnricher) setCache(ipStr string, cands []irrCandidate, ttl time.Duration) {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.cache) >= 20000 {
		for k, v := range e.cache {
			if now.After(v.expiresAt) {
				delete(e.cache, k)
			}
		}
		if len(e.cache) >= 20000 {
			// 仍满则清理约一半，避免无限增长
			n := 0
			for k := range e.cache {
				delete(e.cache, k)
				n++
				if n >= 10000 {
					break
				}
			}
		}
	}
	e.cache[ipStr] = asnCacheEntry{
		cands:     cands,
		expiresAt: now.Add(ttl),
	}
}

func cymruQueryName(ip net.IP) string {
	if ip == nil {
		return ""
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d.%d.%d.origin.asn.cymru.com", v4[3], v4[2], v4[1], v4[0])
	}
	v6 := ip.To16()
	if v6 == nil {
		return ""
	}
	const hexDigits = "0123456789abcdef"
	var b strings.Builder
	b.Grow(64 + len(".origin6.asn.cymru.com"))
	for i := len(v6) - 1; i >= 0; i-- {
		lo := v6[i] & 0x0f
		hi := (v6[i] >> 4) & 0x0f
		b.WriteByte(hexDigits[lo])
		b.WriteByte('.')
		b.WriteByte(hexDigits[hi])
		if i > 0 {
			b.WriteByte('.')
		}
	}
	b.WriteString(".origin6.asn.cymru.com")
	return b.String()
}

func (e *ASNEnricher) queryCymruDNS(ctx context.Context, ip net.IP) []irrCandidate {
	q := cymruQueryName(ip)
	if q == "" {
		return nil
	}
	txts, err := e.lookupTXT(ctx, q)
	if err != nil || len(txts) == 0 {
		return nil
	}
	var out []irrCandidate
	for _, txt := range txts {
		// 格式如: "23764 | 5.154.154.0/24 | GB | ripencc | 2012-07-19"
		parts := strings.Split(txt, "|")
		if len(parts) < 2 {
			continue
		}
		pfxLen := parseCIDRPrefixLen(strings.TrimSpace(parts[1]))
		for _, tok := range strings.Fields(parts[0]) {
			if asn := normalizeASN(tok); asn != "" {
				out = append(out, irrCandidate{
					ASN:       asn,
					PrefixLen: pfxLen,
					Source:    "CYMRU",
				})
			}
		}
	}
	return out
}

type ripeWhoisResp struct {
	Data struct {
		Records [][]struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"records"`
		IRRRecords [][]struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"irr_records"`
	} `json:"data"`
}

func (e *ASNEnricher) defaultFetchRIPEstatIRR(ctx context.Context, ipStr string) ([]irrCandidate, error) {
	u := "https://stat.ripe.net/data/whois/data.json?resource=" + url.QueryEscape(ipStr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "HostMoon-NetTrace/1.0")
	resp, err := e.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ripestat status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	return parseRIPEstatWhoisJSON(body)
}

func parseRIPEstatWhoisJSON(raw []byte) ([]irrCandidate, error) {
	var parsed ripeWhoisResp
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	var out []irrCandidate
	for _, grp := range parsed.Data.IRRRecords {
		var route, origin, source string
		for _, kv := range grp {
			switch strings.ToLower(strings.TrimSpace(kv.Key)) {
			case "route", "route6":
				if route == "" {
					route = strings.TrimSpace(kv.Value)
				}
			case "origin":
				if origin == "" {
					origin = normalizeASN(kv.Value)
				}
			case "source":
				if source == "" {
					source = strings.ToUpper(strings.TrimSpace(kv.Value))
				}
			}
		}
		if origin != "" {
			out = append(out, irrCandidate{
				ASN:       origin,
				PrefixLen: parseCIDRPrefixLen(route),
				Source:    source,
			})
		}
	}
	if len(out) == 0 {
		// 极少数对象直接在 records 中给出 origin
		for _, grp := range parsed.Data.Records {
			var route, origin, source string
			for _, kv := range grp {
				switch strings.ToLower(strings.TrimSpace(kv.Key)) {
				case "route", "route6", "cidr":
					if route == "" {
						route = strings.TrimSpace(kv.Value)
					}
				case "origin", "originas":
					if origin == "" {
						origin = normalizeASN(kv.Value)
					}
				case "source":
					if source == "" {
						source = strings.ToUpper(strings.TrimSpace(kv.Value))
					}
				}
			}
			if origin != "" {
				out = append(out, irrCandidate{
					ASN:       origin,
					PrefixLen: parseCIDRPrefixLen(route),
					Source:    source,
				})
			}
		}
	}
	return out, nil
}

func parseCIDRPrefixLen(cidr string) int {
	cidr = strings.TrimSpace(cidr)
	idx := strings.LastIndexByte(cidr, '/')
	if idx < 0 || idx+1 >= len(cidr) {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(cidr[idx+1:]))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// selectBestCandidate 基于最长前缀匹配 + 同路径上下文 + 权威 RIR + 核心骨干优先，从候选中选出最准确的唯一 ASN。
func selectBestCandidate(cands []irrCandidate, pathASNs map[string]struct{}) string {
	if len(cands) == 0 {
		return ""
	}
	maxPfx := -1
	for _, c := range cands {
		if c.ASN == "" {
			continue
		}
		if c.PrefixLen > maxPfx {
			maxPfx = c.PrefixLen
		}
	}
	if maxPfx < 0 {
		return ""
	}

	type scored struct {
		asn       string
		inPath    bool
		authRIR   bool
		knownCore bool
		count     int
	}
	byASN := make(map[string]*scored)
	for _, c := range cands {
		if c.ASN == "" || c.PrefixLen != maxPfx {
			continue
		}
		sc, ok := byASN[c.ASN]
		if !ok {
			_, inPath := pathASNs[c.ASN]
			_, knownCore := knownCoreBackboneASNs[c.ASN]
			if !knownCore {
				_, knownCore = tier1ASNs[c.ASN]
			}
			sc = &scored{
				asn:       c.ASN,
				inPath:    inPath,
				knownCore: knownCore,
			}
			byASN[c.ASN] = sc
		}
		if _, ok := authoritativeRIRs[strings.ToUpper(c.Source)]; ok {
			sc.authRIR = true
		}
		sc.count++
	}
	if len(byASN) == 0 {
		return ""
	}

	list := make([]*scored, 0, len(byASN))
	for _, sc := range byASN {
		list = append(list, sc)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.inPath != b.inPath {
			return a.inPath
		}
		if a.authRIR != b.authRIR {
			return a.authRIR
		}
		if a.knownCore != b.knownCore {
			return a.knownCore
		}
		if a.count != b.count {
			return a.count > b.count
		}
		return a.asn < b.asn
	})
	return list[0].asn
}
