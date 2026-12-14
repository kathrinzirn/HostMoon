package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

const (
	geoIPSingleProviderTimeout = 4 * time.Second
	geoIPTotalTimeout          = 10 * time.Second
	geoIPMaxBodyBytes          = 128 << 10
	geoIPFailureCooldown       = 10 * time.Minute
)

// GeoIPInfo 表示从 GeoIP / ASN 接口获取的精简地理与归属信息。
type GeoIPInfo struct {
	IP          string
	CountryCode string
	City        string
	Lat         float64
	Lon         float64
	ASN         int
	ASNOrg      string
	Provider    string
}

func (g *GeoIPInfo) hasCoord() bool {
	return g != nil && (g.Lat != 0 || g.Lon != 0)
}

func (g *GeoIPInfo) hasOrg() bool {
	return g != nil && strings.TrimSpace(g.ASNOrg) != ""
}

func (g *GeoIPInfo) mergeMissing(other *GeoIPInfo) {
	if g == nil || other == nil {
		return
	}
	if g.CountryCode == "" && other.CountryCode != "" {
		g.CountryCode = strings.ToUpper(strings.TrimSpace(other.CountryCode))
	}
	if g.City == "" && other.City != "" {
		g.City = strings.TrimSpace(other.City)
	}
	if !g.hasCoord() && other.hasCoord() {
		g.Lat = other.Lat
		g.Lon = other.Lon
	}
	if g.ASN == 0 && other.ASN > 0 {
		g.ASN = other.ASN
	}
	if !g.hasOrg() && other.hasOrg() {
		g.ASNOrg = strings.TrimSpace(other.ASNOrg)
	}
	if g.Provider == "" {
		g.Provider = other.Provider
	} else if other.Provider != "" && !strings.Contains(g.Provider, other.Provider) {
		g.Provider += "+" + other.Provider
	}
}

var geoIPHTTPClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       geoIPSingleProviderTimeout,
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 2500 * time.Millisecond}).DialContext,
		TLSHandshakeTimeout: 2500 * time.Millisecond,
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
	},
}

func fetchGeoIPJSON(ctx context.Context, client *http.Client, endpoint string, dst any) error {
	pCtx, cancel := context.WithTimeout(ctx, geoIPSingleProviderTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "HostMoon/1.4")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, geoIPMaxBodyBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, dst)
}

func queryIPSB(ctx context.Context, client *http.Client, ip string) (*GeoIPInfo, error) {
	var raw struct {
		CountryCode     string  `json:"country_code"`
		City            string  `json:"city"`
		Latitude        float64 `json:"latitude"`
		Longitude       float64 `json:"longitude"`
		ASN             int     `json:"asn"`
		ASNOrganization string  `json:"asn_organization"`
		Organization    string  `json:"organization"`
		ISP             string  `json:"isp"`
	}
	endpoint := "https://api.ip.sb/geoip/" + url.PathEscape(ip)
	if err := fetchGeoIPJSON(ctx, client, endpoint, &raw); err != nil {
		return nil, err
	}
	org := firstNonEmpty(raw.ASNOrganization, raw.Organization, raw.ISP)
	info := &GeoIPInfo{
		IP:          ip,
		CountryCode: strings.ToUpper(strings.TrimSpace(raw.CountryCode)),
		City:        strings.TrimSpace(raw.City),
		Lat:         raw.Latitude,
		Lon:         raw.Longitude,
		ASN:         raw.ASN,
		ASNOrg:      org,
		Provider:    "ip.sb",
	}
	if !info.hasCoord() && !info.hasOrg() && info.City == "" {
		return nil, errors.New("empty response from ip.sb")
	}
	return info, nil
}

func queryIPWhoIs(ctx context.Context, client *http.Client, ip string) (*GeoIPInfo, error) {
	var raw struct {
		Success     bool    `json:"success"`
		CountryCode string  `json:"country_code"`
		City        string  `json:"city"`
		Latitude    float64 `json:"latitude"`
		Longitude   float64 `json:"longitude"`
		Connection  struct {
			ASN int    `json:"asn"`
			Org string `json:"org"`
			ISP string `json:"isp"`
		} `json:"connection"`
	}
	endpoint := "https://ipwho.is/" + url.PathEscape(ip)
	if err := fetchGeoIPJSON(ctx, client, endpoint, &raw); err != nil {
		return nil, err
	}
	if !raw.Success {
		return nil, errors.New("ipwho.is returned success=false")
	}
	org := firstNonEmpty(raw.Connection.Org, raw.Connection.ISP)
	info := &GeoIPInfo{
		IP:          ip,
		CountryCode: strings.ToUpper(strings.TrimSpace(raw.CountryCode)),
		City:        strings.TrimSpace(raw.City),
		Lat:         raw.Latitude,
		Lon:         raw.Longitude,
		ASN:         raw.Connection.ASN,
		ASNOrg:      org,
		Provider:    "ipwho.is",
	}
	if !info.hasCoord() && !info.hasOrg() && info.City == "" {
		return nil, errors.New("empty response from ipwho.is")
	}
	return info, nil
}

func queryIPInfo(ctx context.Context, client *http.Client, ip string) (*GeoIPInfo, error) {
	var raw struct {
		Country string `json:"country"`
		City    string `json:"city"`
		Loc     string `json:"loc"`
		Org     string `json:"org"`
		Bogon   bool   `json:"bogon"`
	}
	endpoint := "https://ipinfo.io/" + url.PathEscape(ip) + "/json"
	if err := fetchGeoIPJSON(ctx, client, endpoint, &raw); err != nil {
		return nil, err
	}
	if raw.Bogon {
		return nil, errors.New("bogon ip")
	}
	var lat, lon float64
	if parts := strings.Split(strings.TrimSpace(raw.Loc), ","); len(parts) == 2 {
		lat, _ = strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		lon, _ = strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	}
	asn := 0
	if fields := strings.Fields(strings.TrimSpace(raw.Org)); len(fields) > 0 && strings.HasPrefix(strings.ToUpper(fields[0]), "AS") {
		if n, err := strconv.Atoi(fields[0][2:]); err == nil && n > 0 {
			asn = n
		}
	}
	info := &GeoIPInfo{
		IP:          ip,
		CountryCode: strings.ToUpper(strings.TrimSpace(raw.Country)),
		City:        strings.TrimSpace(raw.City),
		Lat:         lat,
		Lon:         lon,
		ASN:         asn,
		ASNOrg:      strings.TrimSpace(raw.Org),
		Provider:    "ipinfo.io",
	}
	if !info.hasCoord() && !info.hasOrg() && info.City == "" {
		return nil, errors.New("empty response from ipinfo.io")
	}
	return info, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

type geoProvider func(context.Context, *http.Client, string) (*GeoIPInfo, error)

var geoProviders = map[string]geoProvider{
	"ip.sb":     queryIPSB,
	"ipwho.is":  queryIPWhoIs,
	"ipinfo.io": queryIPInfo,
}

// ParseGeoIPProviders 只允许明示的服务商，空配置不会发送任何外部查询。
func ParseGeoIPProviders(value string) ([]string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "off" {
		return nil, nil
	}
	var names []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		if geoProviders[name] == nil {
			return nil, errors.New("geoip-providers 仅支持 off 或 ip.sb、ipwho.is、ipinfo.io 的逗号分隔列表")
		}
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	return names, nil
}

func (s *Service) lookupHostGeoIP(ctx context.Context, ip string) (*GeoIPInfo, error) {
	var merged *GeoIPInfo
	var lastErr error
	for _, name := range s.Cfg.GeoIPProviders {
		fn := geoProviders[name]
		if fn == nil {
			return nil, errors.New("invalid GeoIP provider")
		}
		if ctx.Err() != nil {
			break
		}
		res, err := fn(ctx, geoIPHTTPClient, ip)
		if err != nil {
			lastErr = err
			continue
		}
		if merged == nil {
			merged = res
		} else {
			merged.mergeMissing(res)
		}
		if merged.hasCoord() && merged.hasOrg() {
			return merged, nil
		}
	}
	if merged != nil {
		return merged, nil
	}
	if lastErr == nil {
		lastErr = errors.New("geoip lookup failed")
	}
	return nil, lastErr
}

func isPublicUnicastStr(raw string) (string, bool) {
	a, ok := parseAddrClean(raw)
	if !ok {
		return "", false
	}
	if isPublicIPv4(a) || isPublicIPv6(a) {
		return a.String(), true
	}
	return "", false
}

func (s *Service) pickHostGeoProbeIP(h model.Host, hintIP string) string {
	v4, v6 := s.ResolveHostPublicIPs(h)
	if v4 != "" {
		return v4
	}
	if ip, ok := isPublicUnicastStr(hintIP); ok {
		return ip
	}
	if v6 != "" {
		return v6
	}
	return ""
}

// TriggerAutoEnrichHostGeoVendor 异步检查主机是否缺少 IATA，并在不阻塞主流程的前提下自动补全地理位置信息。
func (s *Service) TriggerAutoEnrichHostGeoVendor(hostID, hintIP string) {
	if s == nil || s.Meta == nil || strings.TrimSpace(hostID) == "" || (len(s.Cfg.GeoIPProviders) == 0 && s.geoIPLookupFn == nil) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), geoIPTotalTimeout)
		defer cancel()
		_, _ = s.AutoEnrichHostGeoVendor(ctx, hostID, hintIP)
	}()
}

// AutoEnrichHostGeoVendor 根据主机公网 IP 自动通过 GeoIP 识别最近机房 IATA / 坐标。
// 严格仅填补空字段，绝不覆盖用户手动填写的值。
func (s *Service) AutoEnrichHostGeoVendor(ctx context.Context, hostID, hintIP string) (bool, error) {
	if s == nil || s.Meta == nil || strings.TrimSpace(hostID) == "" || (len(s.Cfg.GeoIPProviders) == 0 && s.geoIPLookupFn == nil) {
		return false, nil
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil || h == nil {
		return false, err
	}
	// 家庭内网节点（HOME）跳过公网自动改写，避免用家宽出口覆盖本地标记
	if strings.EqualFold(strings.TrimSpace(h.Region), string(geo.RegionHOME)) && strings.TrimSpace(h.IATA) != "" {
		return false, nil
	}
	if strings.TrimSpace(h.IATA) != "" {
		return false, nil
	}

	probeIP := s.pickHostGeoProbeIP(*h, hintIP)
	if probeIP == "" {
		// 仅私网 / 保留 IP 或尚无可用公网地址，跳过且不记冷却，待 Agent 上报公网 IP 后重试
		return false, nil
	}

	now := time.Now()
	s.geoEnrichMu.Lock()
	if s.geoEnrichInFlight == nil {
		s.geoEnrichInFlight = make(map[string]struct{})
	}
	if s.geoEnrichLastFail == nil {
		s.geoEnrichLastFail = make(map[string]time.Time)
	}
	if _, busy := s.geoEnrichInFlight[hostID]; busy {
		s.geoEnrichMu.Unlock()
		return false, nil
	}
	if lastFail, ok := s.geoEnrichLastFail[hostID]; ok && now.Sub(lastFail) < geoIPFailureCooldown {
		s.geoEnrichMu.Unlock()
		return false, nil
	}
	s.geoEnrichInFlight[hostID] = struct{}{}
	lookup := s.geoIPLookupFn
	s.geoEnrichMu.Unlock()

	defer func() {
		s.geoEnrichMu.Lock()
		delete(s.geoEnrichInFlight, hostID)
		s.geoEnrichMu.Unlock()
	}()

	if lookup == nil {
		lookup = s.lookupHostGeoIP
	}
	info, err := lookup(ctx, probeIP)
	if err != nil || info == nil {
		failAt := time.Now()
		s.geoEnrichMu.Lock()
		if _, exists := s.geoEnrichLastFail[hostID]; !exists && len(s.geoEnrichLastFail) >= maxGeoEnrichFailSize {
			for k, ts := range s.geoEnrichLastFail {
				if failAt.Sub(ts) >= geoIPFailureCooldown {
					delete(s.geoEnrichLastFail, k)
				}
			}
			for len(s.geoEnrichLastFail) >= maxGeoEnrichFailSize {
				var oldestK string
				var oldestT time.Time
				first := true
				for k, ts := range s.geoEnrichLastFail {
					if first || ts.Before(oldestT) {
						oldestK = k
						oldestT = ts
						first = false
					}
				}
				delete(s.geoEnrichLastFail, oldestK)
			}
		}
		s.geoEnrichLastFail[hostID] = failAt
		s.geoEnrichMu.Unlock()
		if err != nil {
			log.Printf("[geoip] auto-enrich skipped for host=%s", hostID)
		}
		return false, err
	}

	// 写库前重新读取最新主机记录，防止覆盖探测期间用户的并发手动编辑
	latest, err := s.Meta.GetHost(hostID)
	if err != nil || latest == nil {
		return false, err
	}

	changed := false
	if strings.TrimSpace(latest.IATA) == "" {
		if loc, _, ok := geo.NearestByCoord(info.Lat, info.Lon, info.CountryCode, info.City); ok {
			latest.IATA = loc.IATA
			if strings.TrimSpace(latest.Region) == "" {
				latest.Region = string(loc.Region)
			}
			if strings.TrimSpace(latest.CountryCode) == "" {
				latest.CountryCode = loc.CountryCode
			}
			if strings.TrimSpace(latest.GroupLabel) == "" {
				flag := loc.Flag
				if flag == "" {
					flag = geo.CountryFlag(latest.CountryCode)
				}
				if flag != "" && latest.CountryCode != "" {
					latest.GroupLabel = flag + " " + latest.CountryCode
				}
			}
			if latest.Lat == 0 && latest.Lon == 0 {
				latest.Lat = loc.Lat
				latest.Lon = loc.Lon
			}
			changed = true
		} else if info.hasCoord() || info.CountryCode != "" {
			if strings.TrimSpace(latest.CountryCode) == "" && info.CountryCode != "" {
				latest.CountryCode = strings.ToUpper(strings.TrimSpace(info.CountryCode))
				if strings.TrimSpace(latest.GroupLabel) == "" {
					if flag := geo.CountryFlag(latest.CountryCode); flag != "" {
						latest.GroupLabel = flag + " " + latest.CountryCode
					}
				}
				changed = true
			}
			if latest.Lat == 0 && latest.Lon == 0 && info.hasCoord() {
				latest.Lat = info.Lat
				latest.Lon = info.Lon
				changed = true
			}
		}
	}

	if !changed {
		return false, nil
	}
	if err := s.Meta.SaveHost(latest); err != nil {
		return false, err
	}
	s.InvalidatePublicCache()
	// hm:if network
	s.InvalidateHostTraceCache(latest.ID)
	// hm:end
	log.Printf("[geoip] auto-enriched host=%s iata=%s provider=%s",
		hostID, latest.IATA, info.Provider)
	return true, nil
}
