// hm:if network
export interface AlertNetScope {
  categories?: string[];
  isps?: string[];
  iatas?: string[];
  families?: string[];
  protocols?: string[];
  target_host_ids?: string[];
  target_ids?: string[];
}
// hm:end

export interface AlertConditionConfig {
  compare_mode?: 'absolute' | 'rise_pct' | 'rise_abs';
  baseline_window?: '1h' | '6h' | '24h' | '3d' | '7d' | 'prev_day_same_hour';
  eval_window_sec?: number;
  min_abs_delta?: number;
  min_baseline_pts?: number;
  metric_stat?: 'p50' | 'mean' | 'p95';
}

// hm:if network
export interface AlertRoutePolicy {
  aggregate_mode?: 'host_isp_all' | 'host_isp_min' | 'scope_isp_all' | 'single';
  min_cities?: number;
  min_ratio_pct?: number;
  change_type?: 'any' | 'label_only' | 'downgrade_only';
  confirm_runs?: number;
}
// hm:end

export interface AlertQuietHours {
  enabled: boolean;
  start?: string;
  end?: string;
  timezone?: string;
}

export interface AlertRule {
  id?: string;
  name: string;
  kind: string;
  severity: 'info' | 'warning' | 'critical' | string;
  scope_host_ids?: string[];
  scope_folder_ids?: string[];
  scope_tags?: string[];
  exclude_hosts?: string[];
  // hm:if network
  net_scope?: AlertNetScope | null;
  // hm:end
  condition?: AlertConditionConfig | null;
  // hm:if network
  route_policy?: AlertRoutePolicy | null;
  // hm:end
  threshold: number;
  secondary_val?: number;
  for_seconds: number;
  cooldown_sec: number;
  channel_ids?: string[];
  notify_recovery?: boolean | null;
  quiet_hours?: AlertQuietHours | null;
  summary_tpl?: string;
  enabled: boolean;
  silenced_until?: string | null;
  created_at?: string;
  updated_at?: string;
}

export interface AlertRulePreviewMatch {
  host_id?: string;
  host_name?: string;
  target_ref?: string;
  target_label?: string;
  current_value: number;
  baseline_value?: number;
  delta_value?: number;
  delta_pct?: number;
  unit?: string;
  breached: boolean;
  summary: string;
}

export interface AlertRulePreviewResult {
  covered_hosts: number;
  covered_targets: number;
  matched_count: number;
  note?: string;
  matches: AlertRulePreviewMatch[];
  top_near: AlertRulePreviewMatch[];
}

export interface AlertFolderOption {
  id: string;
  name: string;
  kind?: string;
}


export interface AlertHostOption {
  id: string;
  name: string;
  folder_id?: string;
}

export const OPERATIONS_GROUP = ([
  { value: '节点证书', label: '节点证书' },
] as const)[0];

export interface AlertRuleKindMeta {
  value: string;
  label: string;
  shortLabel: string;
  group:
    // hm:if network
    | '网络质量与路由'
    // hm:end
    | '主机资源与在线' | typeof OPERATIONS_GROUP.value;
  description: string;
  defaultSeverity?: 'warning' | 'critical';
  thresholdInput?: { label: string; step: number };
  defaultThreshold: number;
  defaultForSec: number;
  defaultCooldownSec: number;
  unit: string;
  isNetwork?: boolean;
  isRoute?: boolean;
  supportsDynamicBaseline?: boolean;
  eventOnly?: boolean;
  normalizeThreshold?: (threshold: number) => number;
  defaultForNewRule?: boolean;
}

// hm:if network
const degradation = {
  description: '使用近 24 小时的链路基线，将同一原因引发的异常合并告警，遵循全局三网高级线路开关',
  label: '网络性能降级',
  preset: '按近 24 小时的链路基线判断性能变化，持续降级 2 分钟时触发告警',
  summary: '检测到链路性能持续降级，请查看网络监控和路由变化。',
  action: '触发告警',
};

export interface NetHealthLevelOption {
  value: 1 | 2 | 3 | 4 | 5;
  state: 'elevated' | 'degraded' | 'lossy' | 'critical' | 'outage';
  label: string;
  shortLabel: string;
  rangeLabel: string;
  description: string;
  tone: 'amber' | 'rose';
  recommended?: boolean;
}

export const NET_HEALTH_LEVEL_OPTIONS: readonly NetHealthLevelOption[] = [
  {
    value: 1,
    state: 'elevated',
    label: '延迟升高及以上',
    shortLabel: '延迟升高',
    rangeLabel: '≥ 延迟升高',
    description: '包含延迟升高、网络降级、持续丢包、严重降级与网络中断',
    tone: 'amber',
  },
  {
    value: 2,
    state: 'degraded',
    label: '网络降级及以上',
    shortLabel: '网络降级',
    rangeLabel: '≥ 网络降级',
    description: '包含网络降级、持续丢包、严重降级与网络中断，与页面横幅对齐',
    tone: 'amber',
    recommended: true,
  },
  {
    value: 3,
    state: 'lossy',
    label: '持续丢包及以上',
    shortLabel: '持续丢包',
    rangeLabel: '≥ 持续丢包',
    description: '包含持续丢包、严重降级与网络中断',
    tone: 'rose',
  },
  {
    value: 4,
    state: 'critical',
    label: '严重降级及以上',
    shortLabel: '严重降级',
    rangeLabel: '≥ 严重降级',
    description: '包含严重降级与网络中断',
    tone: 'rose',
  },
  {
    value: 5,
    state: 'outage',
    label: '仅网络中断',
    shortLabel: '网络中断',
    rangeLabel: '仅网络中断',
    description: '仅在链路持续中断时触发',
    tone: 'rose',
  },
] as const;

export function normalizeNetHealthLevel(raw?: number | null): 1 | 2 | 3 | 4 | 5 {
  if (raw == null || !Number.isFinite(raw) || raw <= 0) return 2;
  const n = Math.round(raw);
  if (n <= 1) return 1;
  if (n >= 5) return 5;
  return n as 1 | 2 | 3 | 4 | 5;
}

export function getNetHealthLevelOption(raw?: number | null): NetHealthLevelOption {
  return NET_HEALTH_LEVEL_OPTIONS[normalizeNetHealthLevel(raw) - 1];
}
// hm:end

export const ALERT_KIND_LIST: AlertRuleKindMeta[] = [
  // hm:if network
  {
    value: 'net_health_degraded',
    label: '网络性能降级 (智能基线)',
    shortLabel: '性能降级',
    group: '网络质量与路由',
    description: degradation.description,
    normalizeThreshold: normalizeNetHealthLevel,
    defaultThreshold: 2,
    defaultForSec: 120,
    defaultCooldownSec: 1800,
    unit: '',
    isNetwork: true,
  },
  {
    value: 'net_latency_ms',
    defaultForNewRule: true,
    label: '网络探测延迟',
    shortLabel: '延迟',
    group: '网络质量与路由',
    description: '支持固定毫秒阈值，或对比历史 1h~7d / 昨日同时段动态基线按百分比/增量触发',
    defaultThreshold: 35,
    defaultForSec: 60,
    defaultCooldownSec: 300,
    unit: 'ms',
    isNetwork: true,
    supportsDynamicBaseline: true,
  },
  {
    value: 'net_loss_pct',
    label: '网络探测丢包率',
    shortLabel: '丢包率',
    group: '网络质量与路由',
    description: '支持固定丢包率上限，或较历史窗口基线上升超过指定百分点触发',
    defaultThreshold: 10,
    defaultForSec: 60,
    defaultCooldownSec: 300,
    unit: '%',
    isNetwork: true,
    supportsDynamicBaseline: true,
  },
  {
    value: 'net_loss_rise_pct',
    label: '网络丢包率相对上升',
    shortLabel: '丢包突增',
    group: '网络质量与路由',
    description: '丢包率较历史基线上升达到指定百分点时告警（默认对比过去 24h）',
    defaultThreshold: 5,
    defaultForSec: 60,
    defaultCooldownSec: 300,
    unit: '%',
    isNetwork: true,
    supportsDynamicBaseline: true,
  },
  {
    value: 'net_jitter_ms',
    label: '网络延迟波动 / 抖动',
    shortLabel: '延迟抖动',
    group: '网络质量与路由',
    description: '单轮标准差或偏离历史滚动基线超过阈值（ms）时触发',
    defaultThreshold: 25,
    defaultForSec: 60,
    defaultCooldownSec: 300,
    unit: 'ms',
    isNetwork: true,
  },
  {
    value: 'net_route_change',
    label: '中国四网路由变动 (NextTrace)',
    shortLabel: '路由变动',
    group: '网络质量与路由',
    description: '支持同运营商全部/多数城市同时变动合并告警、仅降级触发与连续两轮确认',
    defaultThreshold: 0,
    defaultForSec: 0,
    defaultCooldownSec: 600,
    unit: '',
    isNetwork: true,
    isRoute: true,
    eventOnly: true,
  },
  // hm:end
  {
    value: 'host_offline',
    label: '节点离线',
    shortLabel: '节点离线',
    group: '主机资源与在线',
    description: '节点心跳断连超过设定秒数时触发告警',
    defaultSeverity: 'critical',
    thresholdInput: { label: '离线判定秒数 (秒)', step: 1 },
    defaultThreshold: 60,
    defaultForSec: 30,
    defaultCooldownSec: 300,
    unit: '秒',
  },
  {
    value: 'cpu_pct',
    label: 'CPU 使用率',
    shortLabel: 'CPU',
    group: '主机资源与在线',
    description: '主机整体 CPU 占用达到阈值并持续防抖时长后触发',
    defaultThreshold: 85,
    defaultForSec: 120,
    defaultCooldownSec: 300,
    unit: '%',
  },
  {
    value: 'mem_pct',
    label: '内存使用率',
    shortLabel: '内存',
    group: '主机资源与在线',
    description: '主机物理内存占用达到阈值时触发',
    defaultThreshold: 90,
    defaultForSec: 120,
    defaultCooldownSec: 300,
    unit: '%',
  },
  {
    value: 'disk_pct',
    label: '磁盘使用率',
    shortLabel: '磁盘',
    group: '主机资源与在线',
    description: '根分区磁盘占用超过阈值时触发',
    defaultThreshold: 85,
    defaultForSec: 60,
    defaultCooldownSec: 1800,
    unit: '%',
  },
  {
    value: 'inbound_bandwidth_anomaly',
    label: '入站异常流量',
    shortLabel: '入站异常',
    group: '主机资源与在线',
    description: '入站大流量持续达标且出站远低于入站时触发（支持均值窗口平滑，过滤短时备份/拉取毛刺）',
    defaultThreshold: 300,
    defaultForSec: 300,
    defaultCooldownSec: 600,
    unit: 'Mbps',
  },
  {
    value: 'billing_quota_pct',
    label: '账单周期流量配额',
    shortLabel: '流量配额',
    group: '主机资源与在线',
    description: '当期计费流量消耗百分比达到预警线时触发',
    defaultThreshold: 85,
    defaultForSec: 0,
    defaultCooldownSec: 3600,
    unit: '%',
  },
  {
    value: 'cert_expiring_days',
    label: '节点 TLS 证书临期',
    shortLabel: '证书临期',
    group: OPERATIONS_GROUP.value,
    description: 'Agent 活跃 mTLS 证书剩余有效期低于设定天数时预警',
    thresholdInput: { label: '提前预警剩余天数 (天)', step: 1 },
    defaultThreshold: 14,
    defaultForSec: 0,
    defaultCooldownSec: 86400,
    unit: '天',
  },
];

export const ALERT_KIND_MAP: Record<string, AlertRuleKindMeta> = Object.fromEntries(
  ALERT_KIND_LIST.map((m) => [m.value, m])
);

// hm:if network
export const BASELINE_WINDOW_OPTIONS: Array<{ value: NonNullable<AlertConditionConfig['baseline_window']>; label: string; short: string }> = [
  { value: '1h', label: '过去 1 小时', short: '1h' },
  { value: '6h', label: '过去 6 小时', short: '6h' },
  { value: '24h', label: '过去 24 小时', short: '24h' },
  { value: '3d', label: '过去 3 天', short: '3天' },
  { value: '7d', label: '过去 7 天', short: '7天' },
  { value: 'prev_day_same_hour', label: '昨日同时段', short: '昨日同时段' },
];
// hm:end

export const EVAL_WINDOW_OPTIONS = [
  { value: 0, label: '单轮即时' },
  { value: 60, label: '近 1 分钟' },
  { value: 180, label: '近 3 分钟' },
  { value: 300, label: '近 5 分钟' },
];

// hm:if network
export const NET_CATEGORY_OPTIONS = [
  { value: 'china_isp', label: '中国四网' },
  { value: 'global', label: '全球网测' },
  { value: 'mesh', label: '节点互联' },
  { value: 'custom', label: '自定义' },
];

export const NET_ISP_OPTIONS = ['电信', '联通', '移动', '教育网'];
export const NET_FAMILY_OPTIONS = [
  { value: 'ipv4', label: 'IPv4' },
  { value: 'ipv6', label: 'IPv6' },
];
export const NET_PROTOCOL_OPTIONS = [
  { value: 'tcp', label: 'TCP' },
  { value: 'icmp', label: 'ICMP' },
  { value: 'tls', label: 'TLS' },
];
// hm:end

export interface AlertRulePreset {
  id: string;
  label: string;
  tag: string;
  description: string;
  rule: Partial<AlertRule>;
}

export const ALERT_RULE_PRESETS: AlertRulePreset[] = [
  // hm:if network
  {
    id: 'net_health_degraded_smart',
    label: degradation.label,
    tag: '智能基线',
    description: degradation.preset,
    rule: {
      name: '网络性能降级告警',
      kind: 'net_health_degraded',
      severity: 'warning',
      threshold: 2,
      for_seconds: 120,
      cooldown_sec: 1800,
      notify_recovery: true,
      summary_tpl: degradation.summary,
      enabled: true,
    },
  },
  {
    id: 'latency_rise_24h',
    label: '延迟相对 24h 突增',
    tag: '动态基线',
    description: '近 3 分钟中位延迟较过去 24h 上升 ≥35% 且至少 +20ms',
    rule: {
      name: '线路延迟突增 (相对 24h)',
      kind: 'net_latency_ms',
      severity: 'warning',
      threshold: 35,
      for_seconds: 60,
      cooldown_sec: 300,
      condition: {
        compare_mode: 'rise_pct',
        baseline_window: '24h',
        eval_window_sec: 180,
        min_abs_delta: 20,
        min_baseline_pts: 5,
        metric_stat: 'p50',
      },
      net_scope: { categories: ['china_isp', 'global'] },
      notify_recovery: true,
      enabled: true,
    },
  },
  {
    id: 'route_isp_all_downgrade',
    label: '同运营商全城降级',
    tag: '路由聚合',
    description: '同一节点到同一运营商的所有已配置城市均降级时合并通知',
    rule: {
      name: '中国四网线路降级 (全城合并)',
      kind: 'net_route_change',
      severity: 'critical',
      threshold: 0,
      for_seconds: 0,
      cooldown_sec: 600,
      route_policy: {
        aggregate_mode: 'host_isp_all',
        change_type: 'downgrade_only',
        confirm_runs: 1,
      },
      notify_recovery: false,
      enabled: true,
    },
  },
  {
    id: 'loss_rise_24h',
    label: '线路丢包突增',
    tag: '动态基线',
    description: '近 3 分钟丢包率较过去 24h 基线上升 ≥ +5%',
    rule: {
      name: '线路丢包突增 (+5%)',
      kind: 'net_loss_rise_pct',
      severity: 'warning',
      threshold: 5,
      for_seconds: 60,
      cooldown_sec: 300,
      condition: {
        compare_mode: 'rise_abs',
        baseline_window: '24h',
        eval_window_sec: 180,
        min_baseline_pts: 5,
      },
      notify_recovery: true,
      enabled: true,
    },
  },
  // hm:end
  {
    id: 'host_offline',
    label: '节点离线告警',
    tag: '可用性',
    description: '心跳失联 ≥ 60 秒且持续 30 秒触发',
    rule: {
      name: '节点离线告警',
      kind: 'host_offline',
      severity: 'critical',
      threshold: 60,
      for_seconds: 30,
      cooldown_sec: 300,
      notify_recovery: true,
      enabled: true,
    },
  },
  {
    id: 'cpu_high',
    label: 'VPS 高负载',
    tag: '资源',
    description: 'CPU 使用率持续 2 分钟 ≥ 85%',
    rule: {
      name: 'VPS 高 CPU 预警',
      kind: 'cpu_pct',
      severity: 'warning',
      threshold: 85,
      for_seconds: 120,
      cooldown_sec: 300,
      notify_recovery: true,
      enabled: true,
    },
  },
  {
    id: 'inbound_anomaly',
    label: '入站大流量持续异常',
    tag: '安全',
    description: '近 1m 均值入站 ≥ 300 Mbps 且出站 < 0.6×入站，持续满 5 分钟触发',
    rule: {
      name: '入站异常流量告警',
      kind: 'inbound_bandwidth_anomaly',
      severity: 'warning',
      threshold: 300,
      secondary_val: 0.6,
      for_seconds: 300,
      cooldown_sec: 600,
      condition: {
        eval_window_sec: 60,
      },
      notify_recovery: true,
      enabled: true,
    },
  },
  {
    id: 'billing_quota',
    label: '账单流量配额',
    tag: '配额',
    description: '当期计费流量消耗达 85% 预警',
    rule: {
      name: '账单流量配额预警 (85%)',
      kind: 'billing_quota_pct',
      severity: 'warning',
      threshold: 85,
      for_seconds: 0,
      cooldown_sec: 3600,
      notify_recovery: false,
      enabled: true,
    },
  },
  {
    id: 'cert_expiring',
    label: '证书临期预警',
    tag: '安全',
    description: '节点 mTLS 证书剩余不足 14 天时预警',
    rule: {
      name: '节点证书临期预警',
      kind: 'cert_expiring_days',
      severity: 'warning',
      threshold: 14,
      for_seconds: 0,
      cooldown_sec: 86400,
      notify_recovery: false,
      enabled: true,
    },
  },
];

export type ScopeMode = 'all' | 'folders' | 'hosts';

export interface AlertRuleFormState {
  id: string;
  name: string;
  kind: string;
  severity: 'info' | 'warning' | 'critical';
  scope_mode: ScopeMode;
  scope_host_ids: string[];
  scope_folder_ids: string[];
  exclude_hosts: string[];
  eval_window_sec: number;
  // hm:if network
  net_categories: string[];
  net_isps: string[];
  net_iatas: string[];
  net_families: string[];
  net_protocols: string[];
  compare_mode: 'absolute' | 'rise_pct' | 'rise_abs';
  baseline_window: '1h' | '6h' | '24h' | '3d' | '7d' | 'prev_day_same_hour';
  min_abs_delta: number;
  min_baseline_pts: number;
  metric_stat: 'p50' | 'mean' | 'p95';
  route_aggregate_mode: 'host_isp_all' | 'host_isp_min' | 'scope_isp_all' | 'single';
  route_min_cities: number;
  route_min_ratio_pct: number;
  route_change_type: 'any' | 'label_only' | 'downgrade_only';
  route_confirm_runs: number;
  // hm:end
  threshold: number;
  secondary_val: number;
  for_seconds: number;
  cooldown_sec: number;
  channel_ids: string[];
  notify_recovery: boolean;
  quiet_enabled: boolean;
  quiet_start: string;
  quiet_end: string;
  quiet_timezone: string;
  enabled: boolean;
  silenced_until: string | null;
  summary_tpl?: string;
}

const defaultKind = ALERT_KIND_LIST.find(item => item.defaultForNewRule)?.value ?? ALERT_KIND_LIST[0].value;

export function createEmptyRuleForm(kind = defaultKind): AlertRuleFormState {
  const meta = ALERT_KIND_MAP[kind] || ALERT_KIND_MAP.cpu_pct;
  const isInbound = kind === 'inbound_bandwidth_anomaly';
  let threshold = meta.defaultThreshold;
  let evalWindow = isInbound ? 60 : 0;
  // hm:if network
  const isLat = kind === 'net_latency_ms';
  const isLossRise = kind === 'net_loss_rise_pct';
  if (isLat) threshold = 35;
  if (isLat || isLossRise) evalWindow = 180;
  // hm:end
  return {
    id: '',
    name: '',
    kind,
    severity: meta.defaultSeverity ?? 'warning',
    scope_mode: 'all',
    scope_host_ids: [],
    scope_folder_ids: [],
    exclude_hosts: [],
    // hm:if network
    net_categories: [],
    net_isps: [],
    net_iatas: [],
    net_families: [],
    net_protocols: [],
    compare_mode: isLat ? 'rise_pct' : isLossRise ? 'rise_abs' : 'absolute',
    baseline_window: '24h',
    min_abs_delta: isLat ? 20 : 0,
    min_baseline_pts: 5,
    metric_stat: isLat ? 'p50' : 'mean',
    route_aggregate_mode: 'host_isp_all',
    route_min_cities: 2,
    route_min_ratio_pct: 60,
    route_change_type: 'label_only',
    route_confirm_runs: 1,
    // hm:end
    eval_window_sec: evalWindow,
    threshold,
    secondary_val: isInbound ? 0.6 : 0.8,
    for_seconds: meta.defaultForSec,
    cooldown_sec: meta.defaultCooldownSec,
    channel_ids: [],
    notify_recovery: !meta.eventOnly,
    quiet_enabled: false,
    quiet_start: '23:00',
    quiet_end: '07:00',
    quiet_timezone: 'Asia/Shanghai',
    enabled: true,
    silenced_until: null,
    summary_tpl: undefined,
  };
}

export function ruleToForm(r: Partial<AlertRule>, opts?: { asCopy?: boolean }): AlertRuleFormState {
  const kind = r.kind || 'cpu_pct';
  const base = createEmptyRuleForm(kind);
  const hasFolders = (r.scope_folder_ids?.length || 0) > 0;
  const hasHosts = (r.scope_host_ids?.length || 0) > 0;
  const scopeMode: ScopeMode = hasFolders ? 'folders' : hasHosts ? 'hosts' : 'all';

  const hasPersistedID = !!r.id && !opts?.asCopy;
  // hm:if network
  // 兼容老规则：老路由规则未配 route_policy 时如实回显为 single + any，不篡改既有含义
  const defaultRouteAgg = hasPersistedID && !r.route_policy ? 'single' : 'host_isp_all';
  const defaultRouteChange = hasPersistedID && !r.route_policy ? 'any' : 'label_only';
  const defaultLatCompare = hasPersistedID && !r.condition && kind === 'net_latency_ms'
    ? 'absolute'
    : kind === 'net_loss_rise_pct'
      ? 'rise_abs'
      : base.compare_mode;
  // hm:end

  return {
    ...base,
    id: opts?.asCopy ? '' : (r.id || ''),
    name: opts?.asCopy ? `${r.name || '规则'} (副本)` : (r.name || ''),
    kind,
    severity: (r.severity === 'info' || r.severity === 'critical' ? r.severity : 'warning'),
    scope_mode: scopeMode,
    scope_host_ids: [...(r.scope_host_ids || [])],
    scope_folder_ids: [...(r.scope_folder_ids || [])],
    exclude_hosts: [...(r.exclude_hosts || [])],
    // hm:if network
    net_categories: [...(r.net_scope?.categories || [])],
    net_isps: [...(r.net_scope?.isps || [])],
    net_iatas: [...(r.net_scope?.iatas || [])],
    net_families: [...(r.net_scope?.families || [])],
    net_protocols: [...(r.net_scope?.protocols || [])],
    compare_mode: r.condition?.compare_mode || defaultLatCompare,
    baseline_window: r.condition?.baseline_window || '24h',
    min_abs_delta: r.condition?.min_abs_delta ?? (kind === 'net_latency_ms' && (r.condition?.compare_mode === 'rise_pct') ? 20 : 0),
    min_baseline_pts: r.condition?.min_baseline_pts ?? 5,
    metric_stat: r.condition?.metric_stat || (kind === 'net_latency_ms' ? 'p50' : 'mean'),
    route_aggregate_mode: r.route_policy?.aggregate_mode || defaultRouteAgg,
    route_min_cities: r.route_policy?.min_cities ?? 2,
    route_min_ratio_pct: r.route_policy?.min_ratio_pct ?? 60,
    route_change_type: r.route_policy?.change_type || defaultRouteChange,
    route_confirm_runs: r.route_policy?.confirm_runs ?? 1,
    // hm:end
    eval_window_sec: r.condition?.eval_window_sec ?? (r.condition || (hasPersistedID && kind === 'inbound_bandwidth_anomaly') ? 0 : base.eval_window_sec),
    threshold: ALERT_KIND_MAP[kind]?.normalizeThreshold?.(r.threshold ?? base.threshold) ?? r.threshold ?? base.threshold,
    secondary_val: r.secondary_val ?? base.secondary_val,
    for_seconds: r.for_seconds ?? base.for_seconds,
    cooldown_sec: r.cooldown_sec ?? base.cooldown_sec,
    channel_ids: [...(r.channel_ids || [])],
    notify_recovery: r.notify_recovery !== false,
    quiet_enabled: !!r.quiet_hours?.enabled,
    quiet_start: r.quiet_hours?.start || '23:00',
    quiet_end: r.quiet_hours?.end || '07:00',
    quiet_timezone: r.quiet_hours?.timezone || 'Asia/Shanghai',
    enabled: r.enabled ?? true,
    silenced_until: opts?.asCopy ? null : (r.silenced_until || null),
    summary_tpl: r.summary_tpl,
  };
}

export function presetToForm(preset: AlertRulePreset): AlertRuleFormState {
  return ruleToForm({ ...preset.rule, id: '' });
}

export function formToRulePayload(form: AlertRuleFormState): AlertRule {
  const meta = ALERT_KIND_MAP[form.kind];
  const payload: AlertRule = {
    name: form.name.trim(),
    kind: form.kind,
    severity: form.severity,
    threshold: meta?.eventOnly ? 0 : (meta?.normalizeThreshold?.(form.threshold) ?? Number(form.threshold)) || 0,
    for_seconds: meta?.eventOnly ? 0 : Math.max(0, Math.round(Number(form.for_seconds) || 0)),
    cooldown_sec: Math.max(0, Math.round(Number(form.cooldown_sec) || 0)),
    enabled: !!form.enabled,
    notify_recovery: form.notify_recovery,
  };

  if (form.id) payload.id = form.id;
  if (form.silenced_until) payload.silenced_until = form.silenced_until;
  if (form.summary_tpl) payload.summary_tpl = form.summary_tpl;
  if (form.kind === 'inbound_bandwidth_anomaly') {
    payload.secondary_val = Number(form.secondary_val) > 0 ? Number(form.secondary_val) : 0.6;
    const evalWin = Math.max(0, Math.round(Number(form.eval_window_sec) || 0));
    if (evalWin > 0) {
      payload.condition = { eval_window_sec: evalWin };
    }
  }

  if (form.scope_mode === 'folders' && form.scope_folder_ids.length > 0) {
    payload.scope_folder_ids = [...form.scope_folder_ids];
  } else if (form.scope_mode === 'hosts' && form.scope_host_ids.length > 0) {
    payload.scope_host_ids = [...form.scope_host_ids];
  }
  if (form.exclude_hosts.length > 0 && form.scope_mode !== 'hosts') {
    payload.exclude_hosts = [...form.exclude_hosts];
  }


  // hm:if network
  if (meta?.isNetwork) {
    const ns: AlertNetScope = {};
    if (!meta.isRoute && form.net_categories.length > 0) ns.categories = [...form.net_categories];
    if (form.net_isps.length > 0) ns.isps = [...form.net_isps];
    if (form.net_iatas.length > 0) ns.iatas = [...form.net_iatas];
    if (form.net_families.length > 0) ns.families = [...form.net_families];
    if (!meta.isRoute && form.net_protocols.length > 0) ns.protocols = [...form.net_protocols];
    if (Object.keys(ns).length > 0) {
      payload.net_scope = ns;
    }
  }

  if (meta?.supportsDynamicBaseline) {
    const cond: AlertConditionConfig = {
      compare_mode: form.compare_mode,
      eval_window_sec: Math.max(0, Math.round(Number(form.eval_window_sec) || 0)),
    };
    if (form.kind === 'net_latency_ms') {
      cond.metric_stat = form.metric_stat;
    }
    if (form.compare_mode === 'rise_pct' || form.compare_mode === 'rise_abs') {
      cond.baseline_window = form.baseline_window;
      cond.min_baseline_pts = Math.max(1, Math.round(Number(form.min_baseline_pts) || 5));
      if (form.kind === 'net_latency_ms' && form.compare_mode === 'rise_pct' && Number(form.min_abs_delta) > 0) {
        cond.min_abs_delta = Number(form.min_abs_delta);
      }
    }
    payload.condition = cond;
  }

  if (meta?.isRoute) {
    const rp: AlertRoutePolicy = {
      aggregate_mode: form.route_aggregate_mode,
      change_type: form.route_change_type,
      confirm_runs: form.route_confirm_runs >= 2 ? 2 : 1,
    };
    if (form.route_aggregate_mode === 'host_isp_min') {
      rp.min_cities = Math.max(1, Math.round(Number(form.route_min_cities) || 2));
      if (Number(form.route_min_ratio_pct) > 0) rp.min_ratio_pct = Number(form.route_min_ratio_pct);
    } else if (form.route_aggregate_mode === 'scope_isp_all') {
      rp.min_ratio_pct = Math.max(10, Math.min(100, Number(form.route_min_ratio_pct) || 80));
    }
    payload.route_policy = rp;
  }
  // hm:end

  if (form.channel_ids.length > 0) {
    payload.channel_ids = [...form.channel_ids];
  }

  if (form.quiet_enabled) {
    payload.quiet_hours = {
      enabled: true,
      start: form.quiet_start.trim() || '23:00',
      end: form.quiet_end.trim() || '07:00',
      timezone: form.quiet_timezone.trim() || 'Asia/Shanghai',
    };
  }

  return payload;
}

export function formatDurationShort(sec: number): string {
  if (!sec || sec <= 0) return '0s';
  if (sec % 86400 === 0) return `${sec / 86400}天`;
  if (sec % 3600 === 0) return `${sec / 3600}h`;
  if (sec % 60 === 0) return `${sec / 60}m`;
  return `${sec}s`;
}

// hm:if network
function baselineLabel(win?: string): string {
  const found = BASELINE_WINDOW_OPTIONS.find((w) => w.value === win);
  return found ? found.label : '过去 24 小时';
}
// hm:end

export function describeAlertRule(
  r: Partial<AlertRule>,
  ctx?: {
    hosts?: AlertHostOption[];
    folders?: AlertFolderOption[];
  }
): string {
  const parts: string[] = [];
  const kind = r.kind || '';
  const thr = r.threshold ?? 0;

  // 1. 触发条件
  // hm:if network
  if (kind === 'net_health_degraded') {
    const levelOpt = getNetHealthLevelOption(thr);
    const durSeg = (r.for_seconds || 0) > 0 ? `持续 ${formatDurationShort(r.for_seconds || 0)}，` : '';
    parts.push(`${levelOpt.rangeLabel}（${durSeg}${degradation.action}）`);
  } else if (kind === 'net_latency_ms') {
    const mode = r.condition?.compare_mode || 'absolute';
    const evalStr = r.condition?.eval_window_sec ? `近 ${formatDurationShort(r.condition.eval_window_sec)}` : '单轮';
    if (mode === 'rise_pct') {
      const floor = r.condition?.min_abs_delta ? `且 ≥+${r.condition.min_abs_delta}ms` : '';
      parts.push(`${evalStr}延迟较${baselineLabel(r.condition?.baseline_window)}上升 ≥${thr}%${floor}`);
    } else if (mode === 'rise_abs') {
      parts.push(`${evalStr}延迟较${baselineLabel(r.condition?.baseline_window)}增加 ≥+${thr}ms`);
    } else {
      parts.push(`${evalStr}延迟 ≥ ${thr}ms`);
    }
  } else if (kind === 'net_loss_pct' || kind === 'net_loss_rise_pct') {
    const mode = r.condition?.compare_mode || (kind === 'net_loss_rise_pct' ? 'rise_abs' : 'absolute');
    const evalStr = r.condition?.eval_window_sec ? `近 ${formatDurationShort(r.condition.eval_window_sec)}` : '单轮';
    if (mode === 'rise_abs' || mode === 'rise_pct') {
      parts.push(`${evalStr}丢包率较${baselineLabel(r.condition?.baseline_window)}上升 ≥+${thr}%`);
    } else {
      parts.push(`${evalStr}丢包率 ≥ ${thr}%`);
    }
  } else if (kind === 'net_jitter_ms') {
    parts.push(`延迟波动/偏移 ≥ ${thr}ms`);
  } else if (kind === 'net_route_change') {
    const agg = r.route_policy?.aggregate_mode || 'single';
    const ct = r.route_policy?.change_type || 'any';
    const ctText = ct === 'downgrade_only' ? '线路降级' : ct === 'label_only' ? '线路名变更' : '任意路由变更';
    if (agg === 'host_isp_all') {
      parts.push(`同机同运营商全部城市${ctText}时合并触发`);
    } else if (agg === 'host_isp_min') {
      const c = r.route_policy?.min_cities || 2;
      parts.push(`同机同运营商至少 ${c} 城${ctText}时合并触发`);
    } else if (agg === 'scope_isp_all') {
      const ratio = r.route_policy?.min_ratio_pct || 80;
      parts.push(`全局同运营商 ≥${ratio}% 主机${ctText}时汇总触发`);
    } else {
      parts.push(`单条线路发生${ctText}即时触发`);
    }
    if ((r.route_policy?.confirm_runs || 1) >= 2) {
      parts.push('连续 2 轮确认');
    }
  }
  // hm:end
  if (kind === 'host_offline') {
    parts.push(`离线超过 ${formatDurationShort(thr || 60)}`);
  } else if (kind === 'inbound_bandwidth_anomaly') {
    const ratio = r.secondary_val || 0.8;
    const evalPrefix = r.condition?.eval_window_sec ? `近 ${formatDurationShort(r.condition.eval_window_sec)}均值` : '';
    parts.push(`${evalPrefix}入站 ≥ ${thr} Mbps 且出站 < ${ratio}×入站`);
  } else if (kind === 'cpu_pct') {
    parts.push(`CPU ≥ ${thr}%`);
  } else if (kind === 'mem_pct') {
    parts.push(`内存 ≥ ${thr}%`);
  } else if (kind === 'disk_pct') {
    parts.push(`磁盘 ≥ ${thr}%`);
  } else if (kind === 'billing_quota_pct') {
    parts.push(`周期流量消耗 ≥ ${thr}%`);
  } else if (kind === 'cert_expiring_days') {
    parts.push(`证书剩余 ≤ ${thr || 14} 天`);
  }

  // hm:if network
  // 2. 网络维度筛选
  const ns = r.net_scope;
  if (ns) {
    const dims: string[] = [];
    if (ns.categories?.length) {
      const catNames = ns.categories.map((c) => NET_CATEGORY_OPTIONS.find((x) => x.value === c)?.label || c);
      dims.push(catNames.join('/'));
    }
    if (ns.isps?.length) dims.push(ns.isps.join('/'));
    if (ns.iatas?.length) dims.push(ns.iatas.join('/'));
    if (ns.families?.length) dims.push(ns.families.map((f) => f.toUpperCase()).join('/'));
    if (ns.protocols?.length) dims.push(ns.protocols.map((p) => p.toUpperCase()).join('/'));
    if (dims.length > 0) parts.push(`限定 ${dims.join(' · ')}`);
  }
  // hm:end


  // 4. 主机/分组范围
  if (r.scope_folder_ids?.length) {
    const names = r.scope_folder_ids.map((fid) => ctx?.folders?.find((f) => f.id === fid)?.name || fid);
    parts.push(`分组「${names.join('、')}」`);
  } else if (r.scope_host_ids?.length) {
    if (r.scope_host_ids.length === 1 && ctx?.hosts) {
      const nm = ctx.hosts.find((h) => h.id === r.scope_host_ids?.[0])?.name || r.scope_host_ids[0];
      parts.push(`主机 ${nm}`);
    } else {
      parts.push(`限定 ${r.scope_host_ids.length} 台主机`);
    }
  } else {
    parts.push('全集群');
  }
  if (r.exclude_hosts?.length) {
    parts.push(`排除 ${r.exclude_hosts.length} 台`);
  }

  // 5. 防抖、冷却与静默策略
  if (!ALERT_KIND_MAP[kind]?.normalizeThreshold && (r.for_seconds || 0) > 0) {
    parts.push(`持续 ${formatDurationShort(r.for_seconds || 0)}`);
  }
  if ((r.cooldown_sec || 0) > 0) {
    parts.push(`冷却 ${formatDurationShort(r.cooldown_sec || 0)}`);
  }
  if (r.quiet_hours?.enabled && r.quiet_hours.start && r.quiet_hours.end) {
    parts.push(`免打扰 ${r.quiet_hours.start}-${r.quiet_hours.end}`);
  }
  if (r.notify_recovery === false) {
    parts.push('不发恢复通知');
  }

  return parts.join(' · ');
}

export interface IncidentHighlight {
  label: string;
  tone?: 'sky' | 'amber' | 'rose' | 'emerald' | 'neutral';
}

export function parseIncidentHighlights(contextJson?: string): IncidentHighlight[] {
  if (!contextJson) return [];
  try {
    const obj = JSON.parse(contextJson);
    if (!obj || typeof obj !== 'object') return [];
    const tags: IncidentHighlight[] = [];

    // hm:if network
    const hasLiveP50 = typeof obj.live_p50_ms === 'number' && Number.isFinite(obj.live_p50_ms) && obj.live_p50_ms > 0;
    const hasBaselineP50 =
      typeof obj.baseline_p50_ms === 'number' && Number.isFinite(obj.baseline_p50_ms) && obj.baseline_p50_ms > 0;
    const isRttTimeout =
      !hasLiveP50 && ((typeof obj.live_p50_ms === 'number' && obj.live_p50_ms <= 0) || obj.health_state === 'outage');

    if (typeof obj.current_ms === 'number' && typeof obj.baseline_ms === 'number' && obj.baseline_ms > 0) {
      const pct = typeof obj.delta_pct === 'number' ? ` (+${obj.delta_pct.toFixed(1)}%)` : '';
      tags.push({
        label: `延迟 ${obj.current_ms.toFixed(1)}ms vs 基线 ${obj.baseline_ms.toFixed(1)}ms${pct}`,
        tone: 'amber',
      });
    } else if (hasLiveP50 && hasBaselineP50) {
      const ratio = typeof obj.ratio === 'number' && obj.ratio >= 1.15 ? ` (×${obj.ratio.toFixed(1)})` : '';
      tags.push({
        label: `RTT ${obj.live_p50_ms.toFixed(1)}ms vs 基线 ${obj.baseline_p50_ms.toFixed(1)}ms${ratio}`,
        tone: 'amber',
      });
    } else if (isRttTimeout) {
      tags.push({
        label: hasBaselineP50 ? `RTT 超时 vs 基线 ${obj.baseline_p50_ms.toFixed(1)}ms` : 'RTT 超时',
        tone: 'rose',
      });
    } else if (typeof obj.loss_pct === 'number' && typeof obj.baseline_loss_pct === 'number') {
      tags.push({
        label: `PLR ${obj.loss_pct.toFixed(1)}% vs 基线 ${obj.baseline_loss_pct.toFixed(1)}%`,
        tone: 'rose',
      });
    }

    if (obj.rule_kind === 'net_health_degraded') {
      if (typeof obj.loss_pct === 'number' && obj.loss_pct >= 0.5) {
        tags.push({ label: `PLR ${obj.loss_pct.toFixed(1)}%`, tone: 'rose' });
      }
      if (typeof obj.jitter_ms === 'number' && obj.jitter_ms >= 5) {
        tags.push({ label: `抖动 ±${Math.round(obj.jitter_ms)}ms`, tone: 'neutral' });
      }
      if (typeof obj.affected_count === 'number' && typeof obj.member_total === 'number' && obj.member_total > 0) {
        tags.push({ label: `影响链路 ${obj.affected_count}/${obj.member_total}`, tone: 'rose' });
      }
    }

    if (obj.baseline_window) {
      tags.push({ label: `基线 ${baselineLabel(obj.baseline_window)}`, tone: 'neutral' });
    }

    if (Array.isArray(obj.cities) && obj.cities.length > 0) {
      for (const c of obj.cities.slice(0, 4)) {
        if (c && c.iata) {
          tags.push({
            label: `${c.iata}: ${c.prev_route || '原线路'} → ${c.curr_route || '新线路'}`,
            tone: 'sky',
          });
        }
      }
    } else if (obj.prev_route && obj.curr_route) {
      tags.push({ label: `${obj.prev_route} → ${obj.curr_route}`, tone: 'sky' });
    }

    if (typeof obj.changed_hosts === 'number' && typeof obj.total_hosts === 'number') {
      tags.push({ label: `影响主机 ${obj.changed_hosts}/${obj.total_hosts}`, tone: 'rose' });
    }
    // hm:end
    if (typeof obj.offline_seconds === 'number') {
      tags.push({ label: `离线 ${Math.round(obj.offline_seconds)}s`, tone: 'rose' });
    }
    if (typeof obj.days_left === 'number') {
      tags.push({ label: `剩余 ${obj.days_left.toFixed(1)} 天`, tone: 'amber' });
    }
    return tags;
  } catch {
    return [];
  }
}
