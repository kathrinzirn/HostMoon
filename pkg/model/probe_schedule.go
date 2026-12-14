package model

import "time"

const (
	ProbeBaseConcurrency = 8
	ProbeMaxConcurrency  = 32
)

// ProbeGap 同步实际轮内发包间隔和容量预估。
func ProbeGap(protocol ProbeProtocol, count int) time.Duration {
	if protocol == ProbeICMP {
		return 150 * time.Millisecond
	}
	if count >= 8 {
		return 80 * time.Millisecond
	}
	return 120 * time.Millisecond
}

// ProbeSchedule 为本轮调度的快照。重新连接或更新目标后重新计数。
type ProbeSchedule struct {
	StartedAtMs    int64                  `json:"started_at_ms"`
	UpdatedAtMs    int64                  `json:"updated_at_ms"`
	Concurrency    int                    `json:"concurrency"`
	Demand         float64                `json:"demand"` // 各目标平滑轮耗时与计划间隔之比的总和
	QueueMissed    uint64                 `json:"queue_missed"`
	DurationMissed uint64                 `json:"duration_missed"`
	ByTarget       map[string]ProbeTiming `json:"by_target"`
}

type ProbeTiming struct {
	ActualIntervalMs int64  `json:"actual_interval_ms,omitempty"`
	LagMs            int64  `json:"lag_ms"`
	DurationMs       int64  `json:"duration_ms"`
	Missed           uint64 `json:"missed"`
}
