package domain

import (
	"container/list"
	"encoding/json"
	"sync"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// networkOverviewTargetScope 控制网络总览聚合的目标裁剪范围，避免骨干拓扑与纯四网游客投影扫描无关目标。
type networkOverviewTargetScope uint8

const (
	netScopeAll networkOverviewTargetScope = iota
	netScopePeerOnly
	netScopeChinaOnly
)

// networkOverviewOpts 控制 getNetworkOverviewInternalWithOpts 的内部裁剪选项。
// 零值对应完整网络总览语义；任一非默认选项均会编码进缓存键以隔离完整视图缓存。
type networkOverviewOpts struct {
	targetScope      networkOverviewTargetScope
	skipMirrors      bool
	skipHealthGroups bool
}

func (o networkOverviewOpts) isDefault() bool {
	return o.targetScope == netScopeAll && !o.skipMirrors && !o.skipHealthGroups
}

// linkKey 为链路复合聚合键的值类型表示，替代热路径上的高频字符串拼接分配。
type linkKey struct {
	targetID    string
	proto       model.ProbeProtocol
	family      string
	routeMode   model.ProbeRouteMode
	relayHostID string
}

// peerProtoFamKey 为节点间无向去重方向索引键的值类型表示。
type peerProtoFamKey struct {
	hostID string
	proto  model.ProbeProtocol
	family string
}

func makeLinkKey(targetID string, proto model.ProbeProtocol, family string, routeMode model.ProbeRouteMode, relayHostID string) linkKey {
	return linkKey{
		targetID:    targetID,
		proto:       proto,
		family:      family,
		routeMode:   routeMode,
		relayHostID: relayHostID,
	}
}

func normFamilyOrV4(fam string) string {
	if fam == "" {
		return "ipv4"
	}
	return fam
}

const (
	netSeriesCacheMaxEntries = 512
	netSeriesCacheTTL        = 15 * time.Second
	netSeriesCacheMaxSpanMs  = 30 * 24 * 3600 * 1000
	maxDiagLatencyCacheSize  = 4096
)

type netSeriesCacheEntry struct {
	key      string
	val      any
	cachedAt time.Time
}

// netSeriesTTLCache 为 15s 对齐时间窗网络时序查询提供有界 LRU + TTL 内存缓存与 singleflight 去重。
// 调用方必须在缓存键中包含权限域前缀（"adm|" / "pub|"）与对应写代次，严禁跨权限共享未脱敏对象。
type netSeriesTTLCache struct {
	mu    sync.Mutex
	items map[string]*list.Element
	order *list.List
	sf    keyedSingleflight[any]
}

func (c *netSeriesTTLCache) Get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		return nil, false
	}
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	ent := el.Value.(*netSeriesCacheEntry)
	if time.Since(ent.cachedAt) >= netSeriesCacheTTL {
		c.order.Remove(el)
		delete(c.items, key)
		return nil, false
	}
	c.order.MoveToFront(el)
	return ent.val, true
}

func (c *netSeriesTTLCache) Set(key string, val any) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[string]*list.Element, 64)
		c.order = list.New()
	}
	if el, ok := c.items[key]; ok {
		ent := el.Value.(*netSeriesCacheEntry)
		ent.val = val
		ent.cachedAt = now
		c.order.MoveToFront(el)
		return
	}
	for c.order.Len() >= netSeriesCacheMaxEntries {
		back := c.order.Back()
		if back == nil {
			break
		}
		c.order.Remove(back)
		delete(c.items, back.Value.(*netSeriesCacheEntry).key)
	}
	el := c.order.PushFront(&netSeriesCacheEntry{
		key:      key,
		val:      val,
		cachedAt: now,
	})
	c.items[key] = el
}

func (c *netSeriesTTLCache) Do(key string, fn func() (any, error)) (any, error) {
	if val, ok := c.Get(key); ok {
		return val, nil
	}
	return c.sf.Do(key, func() (any, error) {
		if val, ok := c.Get(key); ok {
			return val, nil
		}
		val, err := fn()
		if err != nil {
			return nil, err
		}
		c.Set(key, val)
		return val, nil
	})
}

func isAlignedSeriesWindow15s(fromMs, toMs int64) bool {
	if fromMs <= 0 || toMs <= fromMs {
		return false
	}
	span := toMs - fromMs
	if span > netSeriesCacheMaxSpanMs {
		return false
	}
	return fromMs%netOverviewAlignMs == 0 && toMs%netOverviewAlignMs == 0
}

// aggRowToNetProbeSample 将流式轻量聚合行转换为样本结构，供游客批量时序合批扫描与降采样复用。
func aggRowToNetProbeSample(sourceHostID string, row storage.NetProbeAggRow) model.NetProbeSample {
	timeout := 0
	lossPct := 0.0
	if row.StatusCode != "icmp_unavailable" && row.SentCount > 0 {
		if row.SentCount > row.SuccessCount {
			timeout = row.SentCount - row.SuccessCount
		}
		lossPct = float64(timeout) * 100.0 / float64(row.SentCount)
	}
	hist := row.HistBuckets
	if len(hist) == 0 && row.HistJSON != "" {
		_ = json.Unmarshal([]byte(row.HistJSON), &hist)
	}
	return model.NetProbeSample{
		TimestampMs:    row.TimestampMs,
		SourceID:       sourceHostID,
		TargetID:       row.TargetID,
		TargetHost:     row.TargetHost,
		TargetName:     row.TargetName,
		Protocol:       row.Protocol,
		Family:         row.Family,
		RouteMode:      row.RouteMode,
		RelayHostID:    row.RelayHostID,
		SentCount:      row.SentCount,
		SuccessCount:   row.SuccessCount,
		TimeoutCount:   timeout,
		LossPct:        lossPct,
		StatusCode:     row.StatusCode,
		MinMs:          row.MinMs,
		MeanMs:         row.MeanMs,
		MaxMs:          row.MaxMs,
		P95Ms:          row.P95Ms,
		StdDevMs:       row.StdDevMs,
		RawSamplesBlob: row.RawBlob,
		HistBuckets:    hist,
	}
}

// hydratePublicSeriesSamples 在降采样完成后按需解码 RawSamplesBlob 并补齐 P50Ms，避免对被丢弃点做无用解码。
func hydratePublicSeriesSamples(samples []model.NetProbeSample) {
	for i := range samples {
		sm := &samples[i]
		if len(sm.RawSamplesMs) == 0 && len(sm.RawSamplesBlob) > 0 {
			if dec := model.DecodeRawSamplesMs(sm.RawSamplesBlob); len(dec) > 0 {
				sm.RawSamplesMs = dec
			}
		}
		sm.RawSamplesBlob = nil
		if sm.P50Ms <= 0 && sm.SuccessCount > 0 {
			if len(sm.RawSamplesMs) > 0 {
				sm.P50Ms = model.ExactPercentile(sm.RawSamplesMs, 0.50)
			} else if len(sm.HistBuckets) > 0 {
				sm.P50Ms = model.QuantileFromHistClamped(sm.HistBuckets, 0.50, sm.MinMs, sm.MaxMs)
			}
			if sm.P50Ms <= 0 {
				sm.P50Ms = sm.MeanMs
			}
		}
	}
}
