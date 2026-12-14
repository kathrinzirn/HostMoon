package main

import (
	"container/heap"
	"context"
	"fmt"
	"hash/fnv"
	"log"
	"maps"
	"math"
	"net"
	"sync"
	"time"

	"hostmoon/internal/agent/netprobe"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

type scheduledProbe struct {
	target                  model.NetProbeTarget
	addr                    string
	due, lastStart, lastLog time.Time
	interval                time.Duration
	missed                  uint64
	work                    float64
}

type probeQueue []*scheduledProbe

func (q probeQueue) Len() int           { return len(q) }
func (q probeQueue) Less(i, j int) bool { return q[i].due.Before(q[j].due) }
func (q probeQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *probeQueue) Push(v any)        { *q = append(*q, v.(*scheduledProbe)) }
func (q *probeQueue) Pop() any {
	a := *q
	last := a[len(a)-1]
	a[len(a)-1] = nil
	*q = a[:len(a)-1]
	return last
}

// 旧配置中缺少有效端点的任务不入队，避免上报虚假的超时或丢包。
func localProbePeer(cfg *protocol.DesiredConfigMsg, t model.NetProbeTarget) (string, bool) {
	if !t.Enabled || t.RouteMode == model.RouteRelay {
		return "", false
	}
	addr := ""
	if peer, ok := cfg.PeerEndpoints[t.TargetHostID]; ok && t.TargetHostID != "" && peer.AdvertiseHost != "" && peer.AdvertisePort > 0 {
		host := peer.AdvertiseHost
		if ip := net.ParseIP(host); t.AddressFamily == "ipv6" && ip.To4() != nil && t.TargetAddr != "" {
			host = t.TargetAddr
		}
		addr = net.JoinHostPort(host, fmt.Sprint(peer.AdvertisePort))
	}
	_, _, valid := netprobe.DirectEndpoint(t, addr)
	return addr, valid
}

func makeProbeQueue(cfg *protocol.DesiredConfigMsg, now time.Time) probeQueue {
	var q probeQueue
	for _, t := range cfg.NetProbes {
		addr, valid := localProbePeer(cfg, t)
		if !valid {
			continue
		}
		seconds := t.SendIntervalSec
		if seconds <= 0 {
			seconds = 15
		}
		interval := time.Duration(min(seconds, int(time.Duration(1<<63-1)/time.Second))) * time.Second
		h := fnv.New64a()
		_, _ = h.Write([]byte(t.SourceHostID + "/" + t.ID))
		phase := time.Duration(h.Sum64() % uint64(min(interval, 15*time.Second)))
		q = append(q, &scheduledProbe{target: t, addr: addr, due: now.Add(phase), interval: interval})
	}
	heap.Init(&q)
	return q
}

type finishedProbe struct {
	task           *scheduledProbe
	sample         model.NetProbeSample
	started, ended time.Time
}

func runProbeQueue(ctx context.Context, q probeQueue, probe func(context.Context, model.NetProbeTarget, string) model.NetProbeSample, report func([]model.NetProbeSample), observers ...func(model.ProbeSchedule)) {
	if len(q) == 0 {
		return
	}
	// 启动时沿用原并发，随后按已实测的轮耗时调整。单目标完成后才重新入堆。
	ceiling := min(model.ProbeMaxConcurrency, len(q))
	base := min(model.ProbeBaseConcurrency, ceiling)
	stats := model.ProbeSchedule{StartedAtMs: time.Now().UnixMilli(), Concurrency: base, ByTarget: make(map[string]model.ProbeTiming, len(q))}
	running := 0
	var parallelDemand float64
	results := make(chan finishedProbe, ceiling)
	batches := make(chan []model.NetProbeSample, 2)
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case batch := <-batches:
				if ctx.Err() == nil {
					report(batch)
				}
			}
		}
	})
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	publish := time.NewTicker(10 * time.Second)
	defer publish.Stop()
	var pending []model.NetProbeSample
	var deadline time.Time
	for ctx.Err() == nil {
		now := time.Now()
		wake := deadline
		if len(pending) > 0 && (len(pending) >= 64 || !deadline.After(now)) {
			select {
			case batches <- pending:
				pending = nil
				deadline = time.Time{}
			case <-ctx.Done():
				return
			}
			continue
		}
		if len(q) > 0 && running < stats.Concurrency {
			if !q[0].due.After(now) {
				job := heap.Pop(&q).(*scheduledProbe)
				running++
				wg.Go(func() {
					started := time.Now()
					sm := probe(ctx, job.target, job.addr)
					results <- finishedProbe{job, sm, started, time.Now()}
				})
				continue
			}
			if wake.IsZero() || q[0].due.Before(wake) {
				wake = q[0].due
			}
		}
		var tick <-chan time.Time
		if !wake.IsZero() {
			timer.Reset(time.Until(wake))
			tick = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
		case <-publish.C:
			stats.UpdatedAtMs = time.Now().UnixMilli()
			for _, publish := range observers {
				snap := stats
				snap.ByTarget = maps.Clone(stats.ByTarget)
				publish(snap)
			}
		case r := <-results:
			running--
			task := r.task
			lag := r.started.Sub(task.due)
			elapsed := r.ended.Sub(task.due)
			duration := r.ended.Sub(r.started)
			// 每目标耗时使用 1/4 指数平滑。保留 25% 并发余量吸收抖动，超出硬上限仍跳过过期轮次。
			work := float64(duration) / float64(task.interval)
			var actual time.Duration
			if !task.lastStart.IsZero() {
				actual = r.started.Sub(task.lastStart)
				work = (task.work*3 + work) / 4
			}
			// 过慢的单目标不能靠多开并发追赶，最多为它留一个位置。
			parallelDemand += min(1, work) - min(1, task.work)
			stats.Demand += work - task.work
			task.work = work
			stats.Concurrency = min(ceiling, max(base, int(math.Ceil(parallelDemand*1.25))))
			skipped := uint64(elapsed / task.interval)
			byDuration := uint64(duration / task.interval)
			stats.DurationMissed += byDuration
			stats.QueueMissed += skipped - byDuration
			task.missed += skipped
			stats.ByTarget[task.target.ID] = model.ProbeTiming{ActualIntervalMs: actual.Milliseconds(), LagMs: lag.Milliseconds(), DurationMs: duration.Milliseconds(), Missed: task.missed}
			if task.lastLog.IsZero() || r.ended.Sub(task.lastLog) >= 5*time.Minute {
				log.Printf("[netprobe] target=%s lag_ms=%d actual_interval_ms=%d missed=%d", task.target.ID, lag.Milliseconds(), actual.Milliseconds(), task.missed)
				task.lastLog = r.ended
			}
			task.lastStart = r.started
			task.due = r.ended.Add(task.interval - elapsed%task.interval)
			heap.Push(&q, task)
			if r.sample.StatusCode != "cancelled" {
				pending = append(pending, r.sample)
				// Report completed samples promptly even when other targets are slow.
				limit := min(5, task.target.ReportPeriodSec)
				if limit <= 0 {
					limit = 5
				}
				due := r.ended.Add(time.Duration(limit) * time.Second)
				if deadline.IsZero() || due.Before(deadline) {
					deadline = due
				}
			}
		}
	}
}

func (rt *agentRuntime) netProbeWorker(ctx context.Context, cfg *protocol.DesiredConfigMsg) {
	runProbeQueue(ctx, makeProbeQueue(cfg, time.Now()), func(ctx context.Context, t model.NetProbeTarget, addr string) model.NetProbeSample {
		return rt.netEng.RunOnce(ctx, t, addr, "", nil)
	}, func(batch []model.NetProbeSample) {
		rt.mu.Lock()
		rt.netSeq++
		seq, sess := rt.netSeq, rt.sess
		rt.mu.Unlock()
		if ctx.Err() == nil {
			rt.sendIngestBatch(sess, protocol.MsgNetProbeBatch, seq, len(batch), &rt.ingest.Network, protocol.NetProbeBatchMsg{StreamID: rt.streamID, Seq: seq, Samples: batch})
		}
	}, func(snapshot model.ProbeSchedule) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if ctx.Err() == nil {
			rt.probeSchedule = &snapshot
		}
	})
}

func hasLocalNetProbes(cfg *protocol.DesiredConfigMsg) bool {
	if cfg.Modules.NetProbe {
		for _, t := range cfg.NetProbes {
			if _, valid := localProbePeer(cfg, t); valid {
				return true
			}
		}
	}
	return false
}

func (rt *agentRuntime) reconcileNetProbesLocked(parentCtx context.Context, effCfg *protocol.DesiredConfigMsg) {
	prevNet := rt.netProbeW
	rt.reconcileWorkerLocked(parentCtx, &rt.netProbeW, hasLocalNetProbes(effCfg), hashJSON(struct {
		Probes []model.NetProbeTarget
		Peers  map[string]protocol.PeerAddr
	}{effCfg.NetProbes, effCfg.PeerEndpoints}), func(wCtx context.Context) {
		cfgCopy := *effCfg
		rt.netProbeWorker(wCtx, &cfgCopy)
	})
	if prevNet != rt.netProbeW {
		rt.probeSchedule = nil
	}
}

func (rt *agentRuntime) stopNetProbesLocked() {
	rt.probeSchedule = nil
	if rt.netProbeW != nil {
		rt.netProbeW.cancel()
		rt.netProbeW = nil
	}
}
