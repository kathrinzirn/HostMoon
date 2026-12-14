package model

// Agent counters cover the current process lifetime. An unconfirmed batch may have reached the server.
type SendCounters struct {
	ProducedRows    uint64 `json:"produced_rows"`
	AckedRows       uint64 `json:"acked_rows"`
	FailedBatches   uint64 `json:"failed_batches"`
	UnconfirmedRows uint64 `json:"unconfirmed_rows"`
}
type AgentIngestStats struct {
	Metrics SendCounters `json:"metrics"`
	// hm:if network
	Network SendCounters `json:"network"`
	// hm:end
}
type StoreIngestCounters struct {
	ReceivedRows          uint64 `json:"received_rows"`
	LastReceivedMs        int64  `json:"last_received_ms,omitempty"`
	CommittedRows         uint64 `json:"committed_rows"`
	FlushFailures         uint64 `json:"flush_failures"`
	DroppedRows           uint64 `json:"dropped_rows"`
	LastCommitMs          int64  `json:"last_commit_ms,omitempty"`
	PendingRows           int    `json:"pending_rows"`
	OldestPendingSampleMs int64  `json:"oldest_pending_sample_ms,omitempty"`
}
type HostIngestStats struct {
	Metrics StoreIngestCounters `json:"metrics"`
	Network StoreIngestCounters `json:"network"`
	Agent   *AgentIngestStats   `json:"agent,omitempty"`
}
