package nettrace

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

const (
	DefaultNextTraceAPIV4BatchEndpoint = "https://api.nxtrace.org/v4/ipGeo/batch"
	geoV4BatchMaxIPs                   = 64
	geoV4CacheTTL                      = 24 * time.Hour
	geoV4CacheMaxEntries               = 8192
)

type geoV4Info struct {
	ASN      string
	Org      string
	ISP      string
	Location string
	Hostname string
}

type geoV4CacheEntry struct {
	info      geoV4Info
	expiresAt time.Time
}

// GeoV4Enricher 使用控制面加密保存的 NextTrace API v4 Token 批量查询公网跳归属信息（每批 <=64 去重 IP，24h 缓存），
// 并在缺省或降级时优雅保留原始跳点，交由后续 ASNEnricher 和路线分类继续工作。
type GeoV4Enricher struct {
	batchEndpoint string
	httpCli       *http.Client
	lookupAddr    func(ctx context.Context, addr string) ([]string, error)

	mu            sync.RWMutex
	cache         map[string]geoV4CacheEntry
	cooldownUntil time.Time
}

func NewGeoV4Enricher() *GeoV4Enricher {
	return &GeoV4Enricher{
		batchEndpoint: DefaultNextTraceAPIV4BatchEndpoint,
		httpCli: &http.Client{
			Timeout: 6 * time.Second,
			// 严禁跨站重定向，防止 X-NextTrace-Token 泄露
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		lookupAddr: net.DefaultResolver.LookupAddr,
		cache:      make(map[string]geoV4CacheEntry),
	}
}

// EnrichHops 批量调用 NextTrace API v4 富化公网跳地理位置/ISP/ASN，并对缺失主机名的跳做短预算并发 PTR 补全。
// 任何 API 失败、限流或未配置 Token 都绝不报错丢弃原始追踪跳点。
func (g *GeoV4Enricher) EnrichHops(ctx context.Context, token string, hops []model.TraceHop) {
	if g == nil || len(hops) == 0 {
		return
	}
	token = strings.TrimSpace(token)

	// 1. 收集唯一公网 IP，优先命中 24h 本地缓存
	now := time.Now()
	needFetch := make([]string, 0, len(hops))
	seen := make(map[string]struct{}, len(hops))

	g.mu.RLock()
	inCooldown := now.Before(g.cooldownUntil)
	for i := range hops {
		if hops[i].Timeout {
			continue
		}
		ipStr := strings.TrimSpace(hops[i].IP)
		if ipStr == "" {
			continue
		}
		ip := net.ParseIP(ipStr)
		if !isPublicUnicastIP(ip) {
			continue
		}
		if ce, ok := g.cache[ipStr]; ok && now.Before(ce.expiresAt) {
			applyGeoInfo(&hops[i], ce.info)
			continue
		}
		if token != "" && !inCooldown {
			if _, dup := seen[ipStr]; !dup {
				seen[ipStr] = struct{}{}
				needFetch = append(needFetch, ipStr)
			}
		}
	}
	g.mu.RUnlock()

	// 2. 分批请求 NextTrace API v4 /v4/ipGeo/batch（每批最多 64 个唯一公网 IP）
	if token != "" && !inCooldown && len(needFetch) > 0 {
		fetchCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		fetched := make(map[string]geoV4Info, len(needFetch))
		for start := 0; start < len(needFetch); start += geoV4BatchMaxIPs {
			if fetchCtx.Err() != nil {
				break
			}
			end := start + geoV4BatchMaxIPs
			if end > len(needFetch) {
				end = len(needFetch)
			}
			batchRes, stopAll := g.fetchBatch(fetchCtx, token, needFetch[start:end])
			for ipStr, info := range batchRes {
				fetched[ipStr] = info
			}
			if stopAll {
				break
			}
		}
		cancel()

		if len(fetched) > 0 {
			g.storeCache(fetched)
			for i := range hops {
				if hops[i].Timeout {
					continue
				}
				if info, ok := fetched[strings.TrimSpace(hops[i].IP)]; ok {
					applyGeoInfo(&hops[i], info)
				}
			}
		}
	}

	// 3. 对仍缺主机名的唯一公网跳做短预算并发 PTR 解析（不阻塞主流程）
	g.fillMissingPTR(ctx, hops)
}

func (g *GeoV4Enricher) fetchBatch(ctx context.Context, token string, ips []string) (map[string]geoV4Info, bool) {
	if len(ips) == 0 {
		return nil, false
	}
	bodyBytes, err := json.Marshal(map[string][]string{"ips": ips})
	if err != nil {
		return nil, false
	}
	endpoint := strings.TrimSpace(g.batchEndpoint)
	if endpoint == "" {
		endpoint = DefaultNextTraceAPIV4BatchEndpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-NextTrace-Token", token)
	req.Header.Set("User-Agent", "HostMoon-NetTrace/1.0")

	resp, err := g.httpCli.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		g.setCooldown(5 * time.Minute)
		return nil, true
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		cd := parseRetryAfter(resp.Header.Get("Retry-After"))
		g.setCooldown(cd)
		return nil, true
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, false
	}
	return parseGeoV4BatchResponse(raw), false
}

type geoV4DataPayload struct {
	ASNumber  any    `json:"asnumber"`
	Country   string `json:"country"`
	CountryEn string `json:"country_en"`
	Prov      string `json:"prov"`
	ProvEn    string `json:"prov_en"`
	City      string `json:"city"`
	CityEn    string `json:"city_en"`
	District  string `json:"district"`
	Owner     string `json:"owner"`
	ISP       string `json:"isp"`
	Domain    string `json:"domain"`
	Whois     string `json:"whois"`
}

func parseGeoV4BatchResponse(raw []byte) map[string]geoV4Info {
	var wrap struct {
		Results []struct {
			IP    string            `json:"ip"`
			OK    *bool             `json:"ok"`
			Data  *geoV4DataPayload `json:"data"`
			Error string            `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil
	}
	out := make(map[string]geoV4Info, len(wrap.Results))
	for _, item := range wrap.Results {
		ipStr := strings.TrimSpace(item.IP)
		if ipStr == "" || item.Data == nil {
			continue
		}
		if item.OK != nil && !*item.OK {
			continue
		}
		out[ipStr] = convertGeoV4Data(*item.Data)
	}
	return out
}

func convertGeoV4Data(d geoV4DataPayload) geoV4Info {
	var asnRaw string
	switch v := d.ASNumber.(type) {
	case string:
		asnRaw = v
	case float64:
		if v > 0 {
			asnRaw = strconv.FormatInt(int64(v), 10)
		}
	}
	parts := make([]string, 0, 3)
	for _, p := range []string{
		firstNonBlank(d.Country, d.CountryEn),
		firstNonBlank(d.Prov, d.ProvEn),
		firstNonBlank(d.City, d.CityEn),
	} {
		if p != "" && (len(parts) == 0 || parts[len(parts)-1] != p) {
			parts = append(parts, p)
		}
	}
	org := firstNonBlank(d.Owner, d.Whois)
	return geoV4Info{
		ASN:      normalizeASN(asnRaw),
		Org:      strings.TrimSpace(org),
		ISP:      strings.TrimSpace(d.ISP),
		Location: strings.Join(parts, " "),
		Hostname: strings.TrimSuffix(strings.TrimSpace(d.Domain), "."),
	}
}

func applyGeoInfo(h *model.TraceHop, info geoV4Info) {
	if h.ASN == "" && info.ASN != "" {
		h.ASN = info.ASN
	}
	if h.Org == "" && info.Org != "" {
		h.Org = info.Org
	}
	if h.ISP == "" && info.ISP != "" {
		h.ISP = info.ISP
	}
	if h.Location == "" && info.Location != "" {
		h.Location = info.Location
	}
	if h.Hostname == "" && info.Hostname != "" {
		h.Hostname = info.Hostname
	}
}

func (g *GeoV4Enricher) setCooldown(d time.Duration) {
	g.mu.Lock()
	g.cooldownUntil = time.Now().Add(d)
	g.mu.Unlock()
}

func (g *GeoV4Enricher) storeCache(entries map[string]geoV4Info) {
	now := time.Now()
	exp := now.Add(geoV4CacheTTL)
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.cache) >= geoV4CacheMaxEntries {
		for k, v := range g.cache {
			if now.After(v.expiresAt) {
				delete(g.cache, k)
			}
		}
		if len(g.cache) >= geoV4CacheMaxEntries {
			clear(g.cache)
		}
	}
	for ip, info := range entries {
		g.cache[ip] = geoV4CacheEntry{info: info, expiresAt: exp}
	}
}

func (g *GeoV4Enricher) fillMissingPTR(ctx context.Context, hops []model.TraceHop) {
	if g.lookupAddr == nil {
		return
	}
	need := make([]string, 0, len(hops))
	seen := make(map[string]struct{})
	for i := range hops {
		if hops[i].Timeout || hops[i].Hostname != "" {
			continue
		}
		ipStr := strings.TrimSpace(hops[i].IP)
		if ipStr == "" {
			continue
		}
		if !isPublicUnicastIP(net.ParseIP(ipStr)) {
			continue
		}
		if _, ok := seen[ipStr]; !ok {
			seen[ipStr] = struct{}{}
			need = append(need, ipStr)
		}
	}
	if len(need) == 0 {
		return
	}
	ptrCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	resolved := make(map[string]string, len(need))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, ipStr := range need {
		wg.Add(1)
		sem <- struct{}{}
		go func(ip string) {
			defer wg.Done()
			defer func() { <-sem }()
			names, err := g.lookupAddr(ptrCtx, ip)
			if err == nil && len(names) > 0 {
				host := strings.TrimSuffix(strings.TrimSpace(names[0]), ".")
				if host != "" {
					mu.Lock()
					resolved[ip] = host
					mu.Unlock()
				}
			}
		}(ipStr)
	}
	wg.Wait()

	for i := range hops {
		if hops[i].Hostname == "" {
			if h, ok := resolved[strings.TrimSpace(hops[i].IP)]; ok {
				hops[i].Hostname = h
			}
		}
	}
}

func parseRetryAfter(raw string) time.Duration {
	const (
		defaultCD = 60 * time.Second
		minCD     = 1 * time.Second
		maxCD     = 3600 * time.Second
	)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultCD
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if sec <= 0 {
			return minCD
		}
		if sec > 3600 {
			return maxCD
		}
		return time.Duration(sec) * time.Second
	}
	if ts, err := http.ParseTime(raw); err == nil {
		d := time.Until(ts)
		if d < minCD {
			return minCD
		}
		if d > maxCD {
			return maxCD
		}
		return d
	}
	return defaultCD
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
