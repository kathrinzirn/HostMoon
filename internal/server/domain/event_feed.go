package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hostmoon/internal/server/alerting"
	"hostmoon/pkg/model"
)

type EventPage struct {
	Events []alerting.EventEnvelope `json:"events"`
	Count  int                      `json:"count"`
	LastID string                   `json:"last_event_id"`
	Next   string                   `json:"next_cursor"`
	Gap    bool                     `json:"cursor_expired,omitempty"`
	More   bool                     `json:"has_more"`
}

// EventFeed 的直播通道只做唤醒和临时进度传递。持久事件始终从同一有序日志读取，
// 不依赖消费者速度，也不依赖同时提交的 goroutine 的广播先后顺序。
type EventFeed struct {
	svc    *Service
	caller Caller
	wake   chan alerting.EventEnvelope
	seq    int64
	last   string
	gap    bool
}

func (s *Service) OpenEventFeed(ctx context.Context, c Caller, after string) (*EventFeed, error) {
	if err := s.Authorize(c, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	if s.Alerts == nil {
		return nil, errors.New("事件流不可用")
	}
	after = strings.TrimSpace(after)
	pos, _, gap, err := s.Meta.EventBounds(ctx, after)
	if err != nil {
		return nil, err
	}
	if gap {
		after = ""
	}
	ch, _ := s.Alerts.SubscribeSSE("")
	return &EventFeed{svc: s, caller: c, wake: ch, seq: pos, last: after, gap: gap}, nil
}

func (f *EventFeed) Close() { f.svc.Alerts.UnsubscribeSSE(f.wake) }

func (f *EventFeed) read(ctx context.Context, limit int) (EventPage, error) {
	page := EventPage{Events: []alerting.EventEnvelope{}, Gap: f.gap}
	_, head, _, err := f.svc.Meta.EventBounds(ctx, "")
	if err != nil {
		return page, err
	}
	if head < f.seq {
		page.Gap = true
		f.seq = 0
		f.last = ""
	}
	start := f.seq
	// 在固定上界内连续翻页，直到达到可见事件数量。不要因中间一页全不可见就停下。
	for f.seq < head && len(page.Events) < limit {
		rows, err := f.svc.Meta.EventBatch(ctx, f.seq, head, 200)
		if err != nil {
			return page, err
		}
		var allowed map[string]bool
		if f.caller.IsHostScoped() {
			allowed = make(map[string]bool)
		}
		for _, row := range rows {
			var ev alerting.EventEnvelope
			if err := json.Unmarshal(row.Data, &ev); err != nil {
				return page, err
			}
			ev.EventID = row.ID
			f.seq = row.Seq
			visible, known := allowed[ev.HostID]
			if !known || ev.HostID == "" {
				visible = f.svc.CanCallerSeeEvent(f.caller, ev)
				if allowed != nil && ev.HostID != "" {
					allowed[ev.HostID] = visible
				}
			}
			if visible {
				page.Events = append(page.Events, ev)
				f.last = row.ID
				if len(page.Events) == limit {
					break
				}
			}
		}
		if len(rows) < 200 && len(page.Events) < limit {
			f.seq = head
		}
	}
	f.gap = false
	page.Count = len(page.Events)
	page.More = f.seq < head
	page.LastID = f.last
	page.Next = fmt.Sprintf("scan:%d", f.seq)
	if page.Count > 0 && page.More {
		page.Next = page.LastID
	}
	if page.LastID == "" || (page.Count == 0 && f.seq > start) {
		page.LastID = page.Next
		f.last = page.Next
	}
	return page, nil
}

func (f *EventFeed) Next(ctx context.Context, limit int, wait time.Duration) (EventPage, error) {
	page, err := f.next(ctx, limit, wait)
	if err != nil {
		return page, err
	}
	// hm:if mcp
	// 等待期间策略或节点出口可能改变。MCP 的 SSE 和长轮询均在交付前复核。
	if err = f.svc.RecheckMCPSource(f.caller); err != nil {
		return EventPage{}, err
	}
	// hm:end
	return page, nil
}

func (f *EventFeed) next(ctx context.Context, limit int, wait time.Duration) (EventPage, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 500)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var progress *alerting.EventEnvelope
	for {
		page, err := f.read(ctx, limit)
		if err != nil || page.Count > 0 || page.Gap {
			return page, err
		}
		if progress != nil {
			page.Events = append(page.Events, *progress)
			page.Count++
			return page, nil
		}
		if wait <= 0 {
			return page, nil
		}
		select {
		case <-ctx.Done():
			return page, ctx.Err()
		case <-timer.C:
			return page, nil
		case ev := <-f.wake:
			if ev.Transfer != nil && f.svc.CanCallerSeeEvent(f.caller, ev) {
				progress = &ev
			}
		}
	}
}
