package alerting

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"hostmoon/pkg/model"
)

const deliverySlots = 8

func (e *Engine) StartOutboxWorker(ctx context.Context) {
	e.ReconcileStaleIncidents()
	e.dispatchOutbox(ctx, true)
}

func (e *Engine) wakeOutbox() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

// ProcessDueOutbox 同步排空一批，用于独立运行和故障恢复。
func (e *Engine) ProcessDueOutbox(ctx context.Context) int { return e.dispatchOutbox(ctx, false) }

// 每个渠道串行。任一空位或新消息都可触发下一轮选择，慢渠道不阻塞其他渠道。
// 最后一个槽位只留给紧急告警，避免普通消息占满所有并发。
func (e *Engine) dispatchOutbox(ctx context.Context, continuous bool) int {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	done := make(chan struct{}, deliverySlots)
	active, started, processed := 0, 0, 0
	for {
		if ctx.Err() != nil {
			for ; active > 0; active-- {
				<-done
			}
			return processed
		}
		free := deliverySlots - active
		if !continuous {
			free = min(free, 50-started)
		}
		if free > 0 {
			claimed, launched := e.launchDeliveries(ctx, deliverySlots-active, free, done)
			started += claimed
			active += launched
			processed += launched
			if claimed > launched {
				continue
			}
		}
		if !continuous && active == 0 {
			return processed
		}
		select {
		case <-ctx.Done():
		case <-done:
			active--
		case <-e.wakeCh:
		case <-tick.C:
		}
	}
}

func (e *Engine) launchDeliveries(ctx context.Context, slots, limit int, done chan<- struct{}) (claimed, launched int) {
	jobs, err := e.meta.ReadyDeliveries(e.nowUTC(), limit)
	if err != nil {
		log.Printf("[alerting] scan outbox: %v", err)
		return
	}
	if len(jobs) == 0 {
		return
	}
	channels, err := e.meta.ListAlertChannels()
	if err != nil {
		log.Printf("[alerting] list channels: %v", err)
		return
	}
	byID := make(map[string]model.AlertChannel, len(channels))
	for _, ch := range channels {
		byID[ch.ID] = ch
	}
	for _, job := range jobs {
		if (slots-launched == 1 && job.Priority == 0) || ctx.Err() != nil {
			break
		}
		ok, err := e.meta.ClaimOutbox(job.OutboxEvent, e.nowUTC())
		if err != nil {
			log.Printf("[alerting] claim outbox: %v", err)
			continue
		}
		if !ok {
			continue
		}
		claimed++
		ch := byID[job.ChannelID]
		if !ch.Enabled {
			if err := e.meta.MarkOutboxDone(job.ID); err != nil {
				log.Printf("[alerting] retire delivery: %v", err)
			}
			continue
		}
		launched++
		go func() {
			if err := e.sendDelivery(ctx, ch, job.OutboxEvent); err != nil {
				log.Printf("[alerting] record delivery %s: %v", job.ID, err)
			}
			done <- struct{}{}
		}()
	}
	return
}

func (e *Engine) sendDelivery(ctx context.Context, ch model.AlertChannel, ev model.OutboxEvent) error {
	var env EventEnvelope
	if err := json.Unmarshal([]byte(ev.PayloadJSON), &env); err != nil {
		return e.meta.MarkOutboxRetry(ev.ID, e.nowUTC(), "invalid outbox payload", true)
	}
	err := e.deliverOnce(ctx, ch, env)
	if err == nil {
		return e.meta.MarkOutboxDone(ev.ID)
	}
	safeErr := sanitizeError(err, secretStringsFromChannel(ch)...)
	attempt := ev.Attempts + 1
	log.Printf("[alerting] outbox %s channel=%s (%s) attempt=%d failed: %s", ev.ID, ch.Name, ch.Kind, attempt, safeErr)
	return e.meta.MarkOutboxRetry(ev.ID, e.nowUTC().Add(retryBackoff(attempt)), safeErr, attempt >= maxOutboxAttempts)
}

func retryBackoff(attempt int) time.Duration {
	delays := []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second, 120 * time.Second, 300 * time.Second}
	return delays[min(len(delays), max(1, attempt))-1]
}
