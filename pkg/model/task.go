package model

import "time"

// ScheduleType 描述执行快照中的触发方式。
type ScheduleType string

const (
	ScheduleOnce ScheduleType = "once"
)

// StepKind 支持 shell、python 以及支持中继 C 的跨主机流式文件传输 transfer。
type StepKind string

const (
	StepShell    StepKind = "shell"
	StepPython   StepKind = "python"
	StepTransfer StepKind = "transfer"
)

// TransferRouteMode 决定跨主机文件传输走哪条路径。
type TransferRouteMode string

const (
	TransferDirect     TransferRouteMode = "direct"
	TransferViaControl TransferRouteMode = "via_control"
	TransferViaRelay   TransferRouteMode = "via_relay" // 经已纳管可信中继节点 C 零落盘流式转发
)

// TransferIPFamily 控制跨主机传输单段链路使用的 IP 协议族策略（默认 auto 智能优选）。
type TransferIPFamily string

const (
	TransferIPAuto TransferIPFamily = "auto"
	TransferIPv4   TransferIPFamily = "ipv4"
	TransferIPv6   TransferIPFamily = "ipv6"
)

// NormalizeTransferIPFamily 规范化传输 IP 协议族配置，空串默认转为 auto，非法值返回 ok=false。
func NormalizeTransferIPFamily(raw TransferIPFamily) (TransferIPFamily, bool) {
	switch raw {
	case "", TransferIPAuto:
		return TransferIPAuto, true
	case TransferIPv4:
		return TransferIPv4, true
	case TransferIPv6:
		return TransferIPv6, true
	default:
		return "", false
	}
}

// TaskStep 描述单次命令或跨主机传输。
type TaskStep struct {
	Name            string            `json:"name"`
	Kind            StepKind          `json:"kind"`
	HostIDs         []string          `json:"host_ids,omitempty"`
	Script          string            `json:"script,omitempty"`
	RunAsUser       string            `json:"run_as_user,omitempty"` // 显式指定执行用户（默认按策略校验）
	WorkDir         string            `json:"work_dir,omitempty"`
	TimeoutSec      int               `json:"timeout_sec"`
	Retries         int               `json:"retries"`
	RetryDelaySec   int               `json:"retry_delay_sec"`
	SuccessCodes    []int             `json:"success_codes,omitempty"`
	ContinueOnError bool              `json:"continue_on_error"`
	Env             map[string]string `json:"env,omitempty"`
	// Transfer 专用字段
	SourceHostID      string            `json:"source_host_id,omitempty"`
	DestinationHostID string            `json:"destination_host_id,omitempty"`
	SourcePath        string            `json:"source_path,omitempty"`
	DestinationPath   string            `json:"destination_path,omitempty"`
	RouteMode         TransferRouteMode `json:"route_mode,omitempty"`
	IPFamily          TransferIPFamily  `json:"ip_family,omitempty"` // 直连链路协议策略：auto(默认) | ipv4 | ipv6
	RelayHostID       string            `json:"relay_host_id,omitempty"`
	MaxBytes          int64             `json:"max_bytes,omitempty"`
	Compress          bool              `json:"compress,omitempty"` // 可选在途 zstd（256MiB LXC 默认关闭）
}

// Task 是运维执行快照。
type Task struct {
	ID                string       `json:"id"`
	Name              string       `json:"name"`
	Description       string       `json:"description,omitempty"`
	FolderID          string       `json:"folder_id,omitempty"`
	Tags              []string     `json:"tags"`
	ScheduleType      ScheduleType `json:"schedule_type"`
	Enabled           bool         `json:"enabled"`
	Idempotent        bool         `json:"idempotent,omitempty"`        // 显式声明幂等才允许 link_lost 自动重试，默认 false
	State             string       `json:"state"`                       // active | archived
	ResourceLockKey   string       `json:"resource_lock_key,omitempty"` // 并发执行互斥键
	Notify            string       `json:"notify"`                      // failure | always | never
	Steps             []TaskStep   `json:"steps"`
	AuthorizedHostIDs []string     `json:"authorized_host_ids,omitempty"` // 保存时服务端经授权记录的最终主机集合，防执行期静默引入未授权新中继（G5）
	Revision          int64        `json:"revision"`
	FinishedAt        *time.Time   `json:"finished_at,omitempty"`
	CreatedAt         time.Time    `json:"created_at"`
	UpdatedAt         time.Time    `json:"updated_at"`
}

// RunStatus 精确区分断连/取消/终态语义，避免盲目重放副作用。
type RunStatus string

const (
	RunQueued         RunStatus = "queued"
	RunRunning        RunStatus = "running"
	RunSuccess        RunStatus = "success"
	RunFailed         RunStatus = "failed"
	RunCancelled      RunStatus = "cancelled"
	RunInterrupted    RunStatus = "interrupted"
	RunLinkLost       RunStatus = "link_lost"
	RunOutcomeUnknown RunStatus = "outcome_unknown"
)

// TaskRun 表示一次不可变快照的执行实例。
type TaskRun struct {
	ID              string        `json:"id"`
	TaskID          string        `json:"task_id,omitempty"`
	TaskRevision    int64         `json:"task_revision"`
	Name            string        `json:"name"`
	Source          string        `json:"source"` // schedule | manual | once | adhoc | test | mcp | alert_action
	Actor           string        `json:"actor"`
	Status          RunStatus     `json:"status"`
	SnapshotJSON    string        `json:"snapshot_json"`
	IdempotencyKey  string        `json:"idempotency_key,omitempty"`
	ScheduledFor    *time.Time    `json:"scheduled_for,omitempty"`
	CancelRequested bool          `json:"cancel_requested"`
	Error           string        `json:"error,omitempty"`
	CreatedAt       time.Time     `json:"created_at"`
	StartedAt       *time.Time    `json:"started_at,omitempty"`
	EndedAt         *time.Time    `json:"ended_at,omitempty"`
	Attempts        []StepAttempt `json:"attempts,omitempty"`
}

// StepAttempt 记录单步在单台目标主机上的每次尝试输出与回执。
type StepAttempt struct {
	ID              int64      `json:"id"`
	RunID           string     `json:"run_id"`
	StepIndex       int        `json:"step_index"`
	StepName        string     `json:"step_name"`
	HostID          string     `json:"host_id"`
	HostName        string     `json:"host_name"`
	AttemptNum      int        `json:"attempt"`
	Status          RunStatus  `json:"status"`
	ExitCode        *int       `json:"exit_code,omitempty"`
	TimedOut        bool       `json:"timed_out"`
	Stdout          string     `json:"stdout"`
	Stderr          string     `json:"stderr"`
	Truncated       bool       `json:"truncated"`
	TransferReceipt string     `json:"transfer_receipt,omitempty"` // JSON: transfer_id, sha256, bytes, committed_at
	ProgressJSON    string     `json:"progress_json,omitempty"`    // 实时传输进度 JSON（TransferProgress）
	StartedAt       time.Time  `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
}

// TransferProgress 与前端流式传输进度条对齐。
type TransferProgress struct {
	Type           string  `json:"type"` // transfer_progress
	TransferID     string  `json:"transfer_id"`
	RouteMode      string  `json:"route_mode"`
	RelayHostName  string  `json:"relay_host_name,omitempty"`
	LinkSummary    string  `json:"link_summary,omitempty"` // 链路协议决策摘要（直连或中继两段实际采用的 IPv4/IPv6 与依据）
	Phase          string  `json:"phase"`                  // scanning | connecting | streaming | verifying | committed
	FilesDone      int     `json:"files"`
	TotalFiles     int     `json:"total_files"`
	BytesDone      int64   `json:"bytes"`
	TotalBytes     int64   `json:"total_bytes"`
	BytesPerSecond float64 `json:"bytes_per_second"`
	ETASeconds     float64 `json:"eta_seconds"`
	Percent        float64 `json:"percent"`
	LastFile       string  `json:"last_file"`
	SHA256         string  `json:"sha256,omitempty"`
}
