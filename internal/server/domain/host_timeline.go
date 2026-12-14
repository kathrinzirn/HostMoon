package domain

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"strings"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

type HostTimeline struct {
	FromMs int64                   `json:"from_ms"`
	ToMs   int64                   `json:"to_ms"`
	Events []storage.TimelineEvent `json:"events"`
	More   bool                    `json:"has_more"`
	Next   string                  `json:"next_cursor,omitempty"`
}

type HostMetricsOptions struct {
	IncludeSummary  bool   `json:"include_summary"`
	IncludeTimeline bool   `json:"include_timeline"`
	TimelineLimit   *int   `json:"timeline_limit"`
	TimelineCursor  string `json:"timeline_cursor"`
}

// HostMetrics 默认返回兼容数组。时间线在显式请求时复用同一窗口的抽样前统计。
func (s *Service) HostMetrics(ctx context.Context, caller Caller, id string, from, to int64, maxPoints int, opt HostMetricsOptions) (any, error) {
	if err := model.SafeHostID(id); err != nil {
		return nil, err
	}
	if err := s.Authorize(caller, model.ScopeReadOnly, id); err != nil {
		return nil, err
	}
	limit := 60
	if opt.TimelineLimit != nil {
		limit = *opt.TimelineLimit
		if limit < 1 || limit > 200 {
			return nil, errors.New("timeline_limit 必须为 1 到 200")
		}
	}
	var beforeMs int64
	var beforeKey string
	if opt.TimelineCursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(opt.TimelineCursor)
		ts, key, ok := strings.Cut(string(raw), "\n")
		ms, parseErr := strconv.ParseInt(ts, 10, 64)
		if err != nil || parseErr != nil || ms < from || ms > to || !ok || key == "" {
			return nil, errors.New("时间线游标无效，请使用上一页返回的时间窗")
		}
		beforeMs, beforeKey = ms, key
		opt.IncludeTimeline = true
	}
	window, err := s.Metrics.QueryHostWindow(id, from, to, maxPoints)
	if err != nil {
		return nil, err
	}
	if !opt.IncludeTimeline {
		if opt.IncludeSummary {
			return window, nil
		}
		return window.Series, nil
	}
	allowed, err := s.scopedHostIDs(caller)
	if err != nil {
		return nil, err
	}
	includeCases := false
	events, err := s.Meta.TimelineEvents(ctx, id, from, to, beforeMs, beforeKey, limit+1, allowed, includeCases)
	if err != nil {
		return nil, err
	}
	// 将同一采样时刻或聚合桶的多个峰值合并。旧聚合没有峰值时刻，不伪造具体发生时间。
	peaks := make(map[int64]map[string]float64)
	for key, ts := range window.Summary.PeakBucket {
		if ts < from || ts > to || window.Summary.Peak[key] <= 0 {
			continue
		}
		if peaks[ts] == nil {
			peaks[ts] = make(map[string]float64)
		}
		peaks[ts][key] = window.Summary.Peak[key]
	}
	for ts, values := range peaks {
		ev := storage.TimelineEvent{TimestampMs: ts, Kind: "metric_peak", Ref: strconv.FormatInt(ts, 10), Title: "窗口峰值", Status: window.Summary.Resolution, Peaks: values}
		if window.Summary.Partial {
			ev.Title = "可见最高值"
		}
		if beforeMs == 0 || ts < beforeMs || ts == beforeMs && ev.Key() < beforeKey {
			events = append(events, ev)
		}
	}
	slices.SortFunc(events, func(a, b storage.TimelineEvent) int {
		if a.TimestampMs != b.TimestampMs {
			return cmp.Compare(b.TimestampMs, a.TimestampMs)
		}
		return cmp.Compare(b.Key(), a.Key())
	})
	page := HostTimeline{FromMs: from, ToMs: to, Events: events}
	if len(events) > limit {
		page.More = true
		page.Events = events[:limit]
		last := page.Events[len(page.Events)-1]
		page.Next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.TimestampMs, 10) + "\n" + last.Key()))
	}
	return struct {
		storage.HostSeries
		Timeline HostTimeline `json:"timeline"`
	}{window, page}, nil
}
