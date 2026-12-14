// 实时链路健康态类型契约、状态配色、3D 飞线物理动效参数与相机锁源纯工具
// 契约严格对齐 algo_spec.md §4 与 design_spec.md §2-§4

import { useEffect, useState } from 'react';

export type LinkHealthState =
  | 'unknown'
  | 'healthy'
  | 'recovering'
  | 'elevated'
  | 'degraded'
  | 'lossy'
  | 'critical'
  | 'outage';

export type HealthGroupScope = 'source' | 'route' | 'isp' | 'region' | 'target';

/** 始终锚定 [now - window_sec, now] 的原始高频实时指标（与所选 1h/6h/24h/7d 无关） */
export interface LinkLiveStats {
  window_sec: number;
  rounds: number;
  samples: number;
  p50_ms: number;
  p95_ms: number;
  /** 稳健跨包 σ = 1.4826 * MAD */
  jitter_ms: number;
  /** 真实 3m 原始丢包率 [0, 100] */
  loss_pct: number;
  /** 该链路最新原始样本时间戳（毫秒） */
  updated_at_ms: number;
}

export type LinkSuppressReason =
  | 'scope_filtered'
  | 'chronic_loss'
  | 'chronic_unreachable'
  | (string & {});

/** 基于 24h 去污染稳健基线 + 物理光纤路径的诊断态（全端同构、零敏感字段） */
export interface LinkHealthInfo {
  state: LinkHealthState;
  /** 真实物理链路流态（不受范围开关或常态高丢包/长期不可达抑制，仅驱动 3D 飞线物理动效） */
  flow_state?: LinkHealthState;
  /** 为 true 时表示告警态已被抑制（保留物理流态动效，严禁渲染红色/异常告警视觉） */
  suppressed?: boolean;
  /** 抑制原因轻量标识（scope_filtered | chronic_loss | chronic_unreachable） */
  suppress_reason?: LinkSuppressReason;
  /** latency_spike|high_jitter|packet_loss|timeout|recovering|route_stretch|insufficient_samples */
  reasons?: string[];
  /** rollup_24h|window_fallback|insufficient */
  baseline_source?: string;
  baseline_p50_ms?: number;
  baseline_mad_ms?: number;
  baseline_jitter_ms?: number;
  baseline_loss_pct?: number;
  /** live.p50_ms / baseline_p50_ms */
  ratio?: number;
  /** live.p50_ms - baseline_p50_ms */
  delta_ms?: number;
  /** delta_ms / sigma_eff */
  z_score?: number;
  /** 沿 waypoints 折线累计大圆距离（无则直连） */
  path_distance_km?: number;
  direct_distance_km?: number;
  /** path_distance_km / 102.0 */
  fiber_rtt_ms?: number;
  /** max(6.0, 6.0 + 1.35 * fiber_rtt_ms) */
  expected_rtt_ms?: number;
  /** live.p50_ms / expected_rtt_ms */
  stretch?: number;
  /** 精确到单轮的异常起始时刻（毫秒）；前端由 now - started_at_ms 实时派生时长以保 ETag 稳定 */
  started_at_ms?: number | null;
  /** recovering 态最近恢复时刻（毫秒） */
  recovered_at_ms?: number | null;
}

/** 共因聚合态势条 DTO（游客端 members 严格为 public_target_id，零 IP/hostname/host_id） */
export interface HealthGroupItem {
  scope: HealthGroupScope;
  key: string;
  label: string;
  family?: string;
  protocol?: string;
  route_tier?: string;
  isps?: string[];
  cities?: string[];
  state: LinkHealthState;
  members: string[];
  affected_count: number;
  member_total: number;
  started_at_ms?: number | null;
  recovered_at_ms?: number | null;
  live_p50_ms?: number;
  baseline_p50_ms?: number;
  ratio?: number;
  jitter_ms?: number;
  loss_pct?: number;
}

/** 趋势图单段异常区段（≤20 段，无内部 ID） */
export interface LinkIncidentItem {
  start_ms: number;
  /** null 表示进行中 */
  end_ms: number | null;
  /** degraded | lossy | critical | outage */
  state: LinkHealthState;
  peak_p50_ms?: number;
  peak_p95_ms?: number;
  peak_loss_pct: number;
}

/** /api/{v1,public}/network/series?include_meta=1 返回包络 */
export interface NetSeriesMetaPayload<TSample = unknown> {
  samples: TSample[];
  baseline_source?: 'rollup_24h' | 'window_fallback' | 'insufficient' | (string & {});
  baseline_p50_ms?: number;
  baseline_mad_ms?: number;
  baseline_jitter_ms?: number;
  baseline_loss_pct?: number;
  incidents?: LinkIncidentItem[];
}

/** 运营商轮换进度条共享时钟快照（ChinaIspControlStrip 与 ChinaISPMatrix 同源零漂移） */
export interface IspRotationClockState {
  cycleKey: number;
  durationMs: number;
  elapsedMs: number;
  paused: boolean;
}

/** 3D 飞线链路感知输入（向后兼容，缺省沿用旧单光点逻辑） */
export interface GlobeArcFlow {
  state: LinkHealthState;
  /** live_p50 / expected_rtt（≥0） */
  stretch?: number;
  /** live 抖动（1.4826 × MAD，ms） */
  jitterMs?: number;
  /** live P50（ms），用于 jitterRatio = jitterMs / max(rttMs, 60) */
  rttMs?: number;
  /** live 丢包率 [0, 100] */
  lossPct?: number;
  /** 为 true 时保留全部物理流态动效，但强制关闭红色/琥珀色热晕与告警头环 */
  suppressAlertVisual?: boolean;
}

/** 3D 飞线渲染器派生参数（在 preparedArcs 中一次性计算，不在帧内分配） */
export interface ArcFlowParams {
  /** unknown 时为 true，沿用旧单光点渲染逻辑 */
  useLegacy: boolean;
  state: LinkHealthState;
  /** 是否抑制告警视觉（保留物理流速/抖动/丢包溶解/断续探针，不绘制红/琥珀热晕与告警头环） */
  suppressAlertVisual: boolean;
  /** 单个光点走完全程秒数 */
  traverseSec: number;
  /** 延迟倍率减速因子 slow */
  slow: number;
  /** 同时在途光点数 */
  packets: number;
  /** 尾迹占弧长比例 (0..1) */
  tailFrac: number;
  /** 速度扰动幅度 (0..0.45) */
  jitterAmp: number;
  /** 每包中途消散概率 (0..1) */
  dropP: number;
  /** 头部环色（null 表示沿用弧线 tier 颜色） */
  headColor: string | null;
  /** 线体底层热晕颜色（null 表示无热晕） */
  haloColor: string | null;
  /** 热晕 alpha 下限（0 = 无） */
  haloAlphaMin: number;
  /** 热晕 alpha 上限（0 = 无） */
  haloAlphaMax: number;
  /** 热晕呼吸频率 Hz（0 = 静态） */
  haloPulseHz: number;
  /** 线体描边不透明度 */
  lineAlpha: number;
  /** 线体虚线模式（null = 实线） */
  lineDash: readonly number[] | null;
  /** 光点头半径增量（critical +0.4px） */
  headRadiusBonus: number;
  /** critical 成团不等距分布 */
  clustered: boolean;
  /** outage 探针固定溶解位置（0..1，非 outage 为 null） */
  probeDissolveAt: number | null;
  /** 抵达目标是否绘制轻量涟漪（仅高亮弧生效） */
  arrivalRipple: boolean;
}

export interface ComputeArcFlowOptions {
  /** 球面大圆角距离（弧度，0 ~ π），默认 π / 3 */
  arcAngleRad?: number;
  /** 是否浅色主题，默认 false */
  light?: boolean;
  /** 是否视为长弧；未传时按 arcAngleRad >= 0.45 判定（约 26° / 2860km） */
  isLongArc?: boolean;
}

export interface LinkHealthStateMeta {
  state: LinkHealthState;
  label: string;
  shortLabel: string;
  /** 浅色主题主色（Apple iOS 语义色） */
  lightColor: string;
  /** 深色主题主色（Apple iOS 语义色） */
  darkColor: string;
  /** 实心圆点 Tailwind 类 */
  dotClass: string;
  /** 文本强调 Tailwind 类 */
  textClass: string;
  /** 克制液态玻璃徽章 Tailwind 类 */
  badgeClass: string;
  /** 卡片微染背景与描边 Tailwind 类 */
  cardClass: string;
  /** 态势条微染背景与描边 Tailwind 类 */
  bannerClass: string;
  /** ECharts markArea 浅色填充 */
  areaLight: string;
  /** ECharts markArea 深色填充 */
  areaDark: string;
  /** 是否为异常态（elevated 及以上） */
  isAlert: boolean;
  /** 是否为严重态（degraded 及以上，主数字切实时 3m P50） */
  isSevere: boolean;
  /** critical 态微弱呼吸动画标记 */
  pulseDot: boolean;
}

/** 严格按 outage > critical > lossy > degraded > elevated > recovering > healthy > unknown 排序 */
export const HEALTH_STATE_PRIORITY: Readonly<Record<LinkHealthState, number>> = {
  unknown: 0,
  healthy: 1,
  recovering: 2,
  elevated: 3,
  degraded: 4,
  lossy: 5,
  critical: 6,
  outage: 7,
} as const;

/** 共因聚合优先级：source > route > isp > region > target */
export const HEALTH_GROUP_SCOPE_PRIORITY: Readonly<Record<HealthGroupScope, number>> = {
  target: 1,
  region: 2,
  isp: 3,
  route: 4,
  source: 5,
} as const;

const VALID_HEALTH_STATES = new Set<string>([
  'unknown',
  'healthy',
  'recovering',
  'elevated',
  'degraded',
  'lossy',
  'critical',
  'outage',
]);

export function normalizeHealthState(state?: string | null): LinkHealthState {
  if (!state) return 'unknown';
  const s = String(state).trim().toLowerCase();
  return VALID_HEALTH_STATES.has(s) ? (s as LinkHealthState) : 'unknown';
}

export function compareHealthState(
  a?: LinkHealthState | string | null,
  b?: LinkHealthState | string | null
): number {
  return HEALTH_STATE_PRIORITY[normalizeHealthState(a)] - HEALTH_STATE_PRIORITY[normalizeHealthState(b)];
}

export function pickWorstHealthState(
  states: Iterable<LinkHealthState | string | null | undefined>
): LinkHealthState {
  let worst: LinkHealthState = 'unknown';
  let worstPrio = 0;
  for (const raw of states) {
    const st = normalizeHealthState(raw);
    const p = HEALTH_STATE_PRIORITY[st];
    if (p > worstPrio) {
      worst = st;
      worstPrio = p;
    }
  }
  return worst;
}

/** 返回考虑 suppressed 抑制后的有效告警态（被抑制链路严禁进入任何异常态） */
export function effectiveAlertState(
  health?: Pick<LinkHealthInfo, 'state' | 'suppressed'> | null
): LinkHealthState {
  if (!health) return 'unknown';
  const st = normalizeHealthState(health.state);
  if (health.suppressed) {
    return st === 'unknown' ? 'unknown' : 'healthy';
  }
  return st;
}

/** 是否为任意告警/异常态（elevated / degraded / lossy / critical / outage） */
export function isAlertState(state?: LinkHealthState | string | null): boolean {
  const st = normalizeHealthState(state);
  return HEALTH_STATE_PRIORITY[st] >= HEALTH_STATE_PRIORITY.elevated;
}

/** 是否为严重异常态（degraded / lossy / critical / outage：主数字切换为实时 3m P50） */
export function isSevereState(state?: LinkHealthState | string | null): boolean {
  const st = normalizeHealthState(state);
  return HEALTH_STATE_PRIORITY[st] >= HEALTH_STATE_PRIORITY.degraded;
}

/** 是否为 critical 或 outage（ISP 轮换驻留 ×1.5、地球目标节点红环） */
export function isCriticalOrOutage(state?: LinkHealthState | string | null): boolean {
  const st = normalizeHealthState(state);
  return st === 'critical' || st === 'outage';
}

const STATE_META_MAP: Readonly<Record<LinkHealthState, LinkHealthStateMeta>> = {
  unknown: {
    state: 'unknown',
    label: '无数据',
    shortLabel: '无数据',
    lightColor: '#8E8E93',
    darkColor: '#98989D',
    dotClass: 'bg-[#8E8E93] dark:bg-[#98989D]',
    textClass: 'text-slate-500 dark:text-slate-400',
    badgeClass:
      'bg-slate-500/10 text-slate-600 ring-1 ring-inset ring-slate-500/20 dark:bg-slate-400/12 dark:text-slate-300 dark:ring-slate-400/20',
    cardClass: '',
    bannerClass:
      'bg-slate-500/[0.05] border-slate-500/20 text-slate-700 dark:bg-slate-400/[0.08] dark:border-slate-400/20 dark:text-slate-200',
    areaLight: 'rgba(142, 142, 147, 0.06)',
    areaDark: 'rgba(152, 152, 157, 0.08)',
    isAlert: false,
    isSevere: false,
    pulseDot: false,
  },
  healthy: {
    state: 'healthy',
    label: '正常',
    shortLabel: '正常',
    lightColor: '#34C759',
    darkColor: '#30D158',
    dotClass: 'bg-[#34C759] dark:bg-[#30D158]',
    textClass: 'text-[#248A3D] dark:text-[#30D158]',
    badgeClass:
      'bg-[#34C759]/10 text-[#248A3D] ring-1 ring-inset ring-[#34C759]/25 dark:bg-[#30D158]/14 dark:text-[#30D158] dark:ring-[#30D158]/25',
    cardClass: '',
    bannerClass:
      'bg-[#34C759]/[0.05] border-[#34C759]/22 text-[#1E7A34] dark:bg-[#30D158]/[0.08] dark:border-[#30D158]/25 dark:text-[#7CE89A]',
    areaLight: 'rgba(52, 199, 89, 0.06)',
    areaDark: 'rgba(48, 209, 88, 0.08)',
    isAlert: false,
    isSevere: false,
    pulseDot: false,
  },
  recovering: {
    state: 'recovering',
    label: '恢复中',
    shortLabel: '恢复',
    lightColor: '#34C759',
    darkColor: '#30D158',
    dotClass: 'bg-[#34C759] dark:bg-[#30D158]',
    textClass: 'text-[#248A3D] dark:text-[#30D158]',
    badgeClass:
      'bg-[#34C759]/10 text-[#248A3D] ring-1 ring-inset ring-[#34C759]/25 dark:bg-[#30D158]/14 dark:text-[#30D158] dark:ring-[#30D158]/25',
    cardClass:
      'bg-[#34C759]/[0.03] border-[#34C759]/24 dark:bg-[#30D158]/[0.05] dark:border-[#30D158]/25',
    bannerClass:
      'bg-[#34C759]/[0.06] border-[#34C759]/25 text-[#1E7A34] dark:bg-[#30D158]/[0.09] dark:border-[#30D158]/28 dark:text-[#7CE89A]',
    areaLight: 'rgba(52, 199, 89, 0.06)',
    areaDark: 'rgba(48, 209, 88, 0.09)',
    isAlert: false,
    isSevere: false,
    pulseDot: false,
  },
  elevated: {
    state: 'elevated',
    label: '延迟升高',
    shortLabel: '升高',
    lightColor: '#FF9500',
    darkColor: '#FFB340',
    dotClass: 'bg-[#FF9500] dark:bg-[#FFB340]',
    textClass: 'text-[#B25E00] dark:text-[#FFB340]',
    badgeClass:
      'bg-[#FF9500]/10 text-[#B25E00] ring-1 ring-inset ring-[#FF9500]/26 dark:bg-[#FFB340]/14 dark:text-[#FFB340] dark:ring-[#FFB340]/28',
    cardClass: '',
    bannerClass:
      'bg-[#FF9500]/[0.06] border-[#FF9500]/25 text-[#9A5000] dark:bg-[#FFB340]/[0.09] dark:border-[#FFB340]/28 dark:text-[#FFD08A]',
    areaLight: 'rgba(255, 149, 0, 0.06)',
    areaDark: 'rgba(255, 179, 64, 0.09)',
    isAlert: true,
    isSevere: false,
    pulseDot: false,
  },
  degraded: {
    state: 'degraded',
    label: '网络降级',
    shortLabel: '降级',
    lightColor: '#FF9500',
    darkColor: '#FFB340',
    dotClass: 'bg-[#FF9500] dark:bg-[#FFB340]',
    textClass: 'text-[#B25E00] dark:text-[#FFB340]',
    badgeClass:
      'bg-[#FF9500]/12 text-[#B25E00] ring-1 ring-inset ring-[#FF9500]/30 dark:bg-[#FFB340]/16 dark:text-[#FFB340] dark:ring-[#FFB340]/30',
    cardClass:
      'bg-[#FF9500]/[0.04] border-[#FF9500]/28 dark:bg-[#FFB340]/[0.07] dark:border-[#FFB340]/30',
    bannerClass:
      'bg-[#FF9500]/[0.06] border-[#FF9500]/28 text-[#9A5000] dark:bg-[#FFB340]/[0.09] dark:border-[#FFB340]/30 dark:text-[#FFD08A]',
    areaLight: 'rgba(255, 149, 0, 0.07)',
    areaDark: 'rgba(255, 179, 64, 0.10)',
    isAlert: true,
    isSevere: true,
    pulseDot: false,
  },
  lossy: {
    state: 'lossy',
    label: '持续丢包',
    shortLabel: '丢包',
    lightColor: '#FF3B30',
    darkColor: '#FF6961',
    dotClass: 'bg-[#FF3B30] dark:bg-[#FF6961]',
    textClass: 'text-[#C92A22] dark:text-[#FF6961]',
    badgeClass:
      'bg-[#FF3B30]/10 text-[#C92A22] ring-1 ring-inset ring-[#FF3B30]/28 dark:bg-[#FF6961]/15 dark:text-[#FF8A84] dark:ring-[#FF6961]/30',
    cardClass:
      'bg-[#FF3B30]/[0.045] border-[#FF3B30]/28 dark:bg-[#FF6961]/[0.08] dark:border-[#FF6961]/30',
    bannerClass:
      'bg-[#FF3B30]/[0.06] border-[#FF3B30]/28 text-[#B4231B] dark:bg-[#FF6961]/[0.09] dark:border-[#FF6961]/30 dark:text-[#FFA49F]',
    areaLight: 'rgba(255, 59, 48, 0.07)',
    areaDark: 'rgba(255, 105, 97, 0.10)',
    isAlert: true,
    isSevere: true,
    pulseDot: false,
  },
  critical: {
    state: 'critical',
    label: '严重降级',
    shortLabel: '降级',
    lightColor: '#FF3B30',
    darkColor: '#FF6961',
    dotClass: 'bg-[#FF3B30] dark:bg-[#FF6961]',
    textClass: 'text-[#C92A22] dark:text-[#FF6961]',
    badgeClass:
      'bg-[#FF3B30]/12 text-[#C92A22] ring-1 ring-inset ring-[#FF3B30]/32 dark:bg-[#FF6961]/16 dark:text-[#FF8A84] dark:ring-[#FF6961]/34',
    cardClass:
      'bg-[#FF3B30]/[0.05] border-[#FF3B30]/30 dark:bg-[#FF6961]/[0.09] dark:border-[#FF6961]/34',
    bannerClass:
      'bg-[#FF3B30]/[0.06] border-[#FF3B30]/30 text-[#B4231B] dark:bg-[#FF6961]/[0.10] dark:border-[#FF6961]/34 dark:text-[#FFA49F]',
    areaLight: 'rgba(255, 59, 48, 0.07)',
    areaDark: 'rgba(255, 105, 97, 0.10)',
    isAlert: true,
    isSevere: true,
    pulseDot: true,
  },
  outage: {
    state: 'outage',
    label: '网络中断',
    shortLabel: '中断',
    lightColor: '#FF3B30',
    darkColor: '#FF6961',
    dotClass: 'bg-[#FF3B30] dark:bg-[#FF6961]',
    textClass: 'text-[#C92A22] dark:text-[#FF6961]',
    badgeClass:
      'bg-[#FF3B30]/12 text-[#C92A22] ring-1 ring-inset ring-[#FF3B30]/34 dark:bg-[#FF6961]/18 dark:text-[#FF8A84] dark:ring-[#FF6961]/36',
    cardClass:
      'bg-[#FF3B30]/[0.05] border-[#FF3B30]/32 dark:bg-[#FF6961]/[0.09] dark:border-[#FF6961]/36',
    bannerClass:
      'bg-[#FF3B30]/[0.07] border-[#FF3B30]/32 text-[#B4231B] dark:bg-[#FF6961]/[0.11] dark:border-[#FF6961]/36 dark:text-[#FFA49F]',
    areaLight: 'rgba(255, 59, 48, 0.08)',
    areaDark: 'rgba(255, 105, 97, 0.12)',
    isAlert: true,
    isSevere: true,
    pulseDot: false,
  },
};

export function healthStateMeta(state?: LinkHealthState | string | null): LinkHealthStateMeta {
  return STATE_META_MAP[normalizeHealthState(state)];
}

export function healthStateColor(state: LinkHealthState | string | null | undefined, light: boolean): string {
  const m = healthStateMeta(state);
  return light ? m.lightColor : m.darkColor;
}

/** 格式化异常/恢复持续时长（如 <1m / 3m / 1h32m / 1d4h） */
export function formatDurationSince(startedAtMs?: number | null, nowMs: number = Date.now()): string {
  if (startedAtMs == null || !Number.isFinite(startedAtMs) || startedAtMs <= 0) return '';
  if (!Number.isFinite(nowMs)) return '';
  const diffSec = Math.max(0, Math.floor((nowMs - startedAtMs) / 1000));
  if (diffSec < 60) return '<1m';
  const totalMin = Math.floor(diffSec / 60);
  if (totalMin < 60) return `${totalMin}m`;
  const totalHours = Math.floor(totalMin / 60);
  const remMin = totalMin % 60;
  if (totalHours < 24) {
    return remMin > 0 ? `${totalHours}h${remMin}m` : `${totalHours}h`;
  }
  const days = Math.floor(totalHours / 24);
  const remHours = totalHours % 24;
  return remHours > 0 ? `${days}d${remHours}h` : `${days}d`;
}

function isSameLocalDay(a: Date, b: Date): boolean {
  return (
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate()
  );
}

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

function formatLocalHM(d: Date, includeSeconds = false): string {
  const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  return includeSeconds ? `${hm}:${pad2(d.getSeconds())}` : hm;
}

function formatLocalMDHM(d: Date, includeSeconds = false): string {
  return `${pad2(d.getMonth() + 1)}/${pad2(d.getDate())} ${formatLocalHM(d, includeSeconds)}`;
}

/** 格式化本地 24h 时钟时刻（与参考时间同日返回 HH:mm[:ss]，跨日返回 MM/DD HH:mm[:ss]） */
export function formatClockTime(
  tsMs?: number | null,
  nowMs: number = Date.now(),
  includeSeconds = false
): string {
  if (tsMs == null || !Number.isFinite(tsMs) || tsMs <= 0) return '';
  const refMs = Number.isFinite(nowMs) ? nowMs : Date.now();
  const d = new Date(tsMs);
  const ref = new Date(refMs);
  return isSameLocalDay(d, ref) ? formatLocalHM(d, includeSeconds) : formatLocalMDHM(d, includeSeconds);
}

/**
 * 格式化异常事件时间区间（本地 24h）：
 * - 进行中：当日 `14:48 ~ NOW`，跨日 `MM/DD 14:48 ~ NOW`
 * - 已恢复：同日 `14:48 ~ 18:10`，跨日带 `MM/DD HH:mm`
 */
export function formatIncidentTimeRange(
  startedAtMs?: number | null,
  recoveredAtMs?: number | null,
  nowMs: number = Date.now()
): string {
  if (startedAtMs == null || !Number.isFinite(startedAtMs) || startedAtMs <= 0) return '';
  const refMs = Number.isFinite(nowMs) ? nowMs : Date.now();
  const startDate = new Date(startedAtMs);
  const refDate = new Date(refMs);
  const startStr = isSameLocalDay(startDate, refDate)
    ? formatLocalHM(startDate)
    : formatLocalMDHM(startDate);
  if (recoveredAtMs != null && Number.isFinite(recoveredAtMs) && recoveredAtMs > 0) {
    const endDate = new Date(recoveredAtMs);
    const endStr = isSameLocalDay(startDate, endDate)
      ? formatLocalHM(endDate)
      : formatLocalMDHM(endDate);
    return `${startStr} ~ ${endStr}`;
  }
  return `${startStr} ~ NOW`;
}

// ============================================================================
// 模块级共享轻量定时器（按 intervalMs 复用单 interval，页面隐藏自动暂停）
// ============================================================================

interface NowTickBucket {
  intervalMs: number;
  nowMs: number;
  listeners: Set<(nowMs: number) => void>;
  timer: ReturnType<typeof setInterval> | null;
  onVisibilityChange: (() => void) | null;
}

const nowTickBuckets = new Map<number, NowTickBucket>();

function startBucketTimer(bucket: NowTickBucket): void {
  if (bucket.timer != null) return;
  if (typeof document !== 'undefined' && document.hidden) return;
  bucket.timer = setInterval(() => {
    if (typeof document !== 'undefined' && document.hidden) return;
    bucket.nowMs = Date.now();
    for (const fn of bucket.listeners) {
      fn(bucket.nowMs);
    }
  }, bucket.intervalMs);
}

function stopBucketTimer(bucket: NowTickBucket): void {
  if (bucket.timer != null) {
    clearInterval(bucket.timer);
    bucket.timer = null;
  }
}

function subscribeNowTick(intervalMs: number, listener: (nowMs: number) => void): () => void {
  const safeMs = Math.max(1000, Math.round(Number.isFinite(intervalMs) ? intervalMs : 30000));
  let bucket = nowTickBuckets.get(safeMs);
  if (!bucket) {
    bucket = {
      intervalMs: safeMs,
      nowMs: Date.now(),
      listeners: new Set(),
      timer: null,
      onVisibilityChange: null,
    };
    if (typeof document !== 'undefined') {
      const b = bucket;
      b.onVisibilityChange = () => {
        if (document.hidden) {
          stopBucketTimer(b);
        } else {
          b.nowMs = Date.now();
          for (const fn of b.listeners) {
            fn(b.nowMs);
          }
          startBucketTimer(b);
        }
      };
      document.addEventListener('visibilitychange', b.onVisibilityChange);
    }
    nowTickBuckets.set(safeMs, bucket);
  }
  bucket.listeners.add(listener);
  startBucketTimer(bucket);

  return () => {
    const current = nowTickBuckets.get(safeMs);
    if (!current) return;
    current.listeners.delete(listener);
    if (current.listeners.size === 0) {
      stopBucketTimer(current);
      if (typeof document !== 'undefined' && current.onVisibilityChange) {
        document.removeEventListener('visibilitychange', current.onVisibilityChange);
      }
      nowTickBuckets.delete(safeMs);
    }
  };
}

/** 页面级共享低频时钟 Hook（默认 30s 刷新一次，后台标签页自动暂停；enabled=false 时零订阅） */
export function useNowTick(intervalMs = 30000, enabled = true): number {
  const safeMs = Math.max(1000, Math.round(Number.isFinite(intervalMs) ? intervalMs : 30000));
  const [nowMs, setNowMs] = useState<number>(() => Date.now());

  useEffect(() => {
    if (!enabled) return;
    setNowMs(Date.now());
    return subscribeNowTick(safeMs, setNowMs);
  }, [safeMs, enabled]);

  return nowMs;
}

// ============================================================================
// 3D 飞线物理动效纯函数（#8 与 design_spec.md §2.3 / §2.4 定稿公式）
// ============================================================================

function clamp(v: number, min: number, max: number): number {
  if (!Number.isFinite(v)) return min;
  return v < min ? min : v > max ? max : v;
}

/** 各档抖动扰动幅度 [floor, cap]（防短距 elevated 比长距 critical 爆炸更抖的倒挂） */
export const ARC_JITTER_BOUNDS: Readonly<Record<LinkHealthState, readonly [number, number]>> = {
  unknown: [0, 0],
  healthy: [0, 0.06],
  recovering: [0, 0.06],
  elevated: [0, 0.18],
  degraded: [0.18, 0.30],
  lossy: [0, 0.30],
  critical: [0.30, 0.45],
  outage: [0, 0],
} as const;

/** 计算物理延迟倍率减速因子：Math.pow(clamp(stretch / 1.20, 1, 2.6), 0.85) */
export function computeSlowFactor(stretch?: number): number {
  const s = typeof stretch === 'number' && Number.isFinite(stretch) && stretch > 0 ? stretch : 1;
  return Math.pow(clamp(s / 1.20, 1, 2.6), 0.85);
}

/** 计算抖动扰动幅度：clamp(1.6 * (jitterMs / max(rttMs, 60) - 0.04), floor, cap) */
export function computeJitterAmp(
  state: LinkHealthState,
  jitterMs?: number,
  rttMs?: number
): number {
  const [floor, cap] = ARC_JITTER_BOUNDS[state] ?? [0, 0];
  if (cap <= 0) return 0;
  const j = typeof jitterMs === 'number' && Number.isFinite(jitterMs) && jitterMs > 0 ? jitterMs : 0;
  const r = typeof rttMs === 'number' && Number.isFinite(rttMs) && rttMs > 0 ? rttMs : 0;
  const raw = 1.6 * (j / Math.max(r, 60) - 0.04);
  return clamp(raw, floor, cap);
}

/** 计算包中途溶解概率：min(0.7, 1 - (1 - clamp(lossPct/100, 0, 1))^6) */
export function computeDropProbability(lossPct?: number): number {
  const p = clamp((typeof lossPct === 'number' && Number.isFinite(lossPct) ? lossPct : 0) / 100, 0, 1);
  if (p <= 0) return 0;
  return Math.min(0.7, 1 - Math.pow(1 - p, 6));
}

/** 32-bit 确定性无符号整数哈希（Murmur3 finalizer，零堆分配） */
export function hash32(x: number): number {
  let h = x >>> 0;
  h ^= h >>> 16;
  h = Math.imul(h, 0x85ebca6b) >>> 0;
  h ^= h >>> 13;
  h = Math.imul(h, 0xc2b2ae35) >>> 0;
  h ^= h >>> 16;
  return h >>> 0;
}

/** 字符串 FNV-1a 32-bit 哈希（arc prepared 阶段一次性计算） */
export function hashString32(str: string): number {
  let h = 0x811c9dc5;
  for (let i = 0; i < str.length; i++) {
    h ^= str.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h >>> 0;
}

const OUTAGE_LINE_DASH: readonly number[] = [3, 5];

/**
 * 依据链路实时 flow 与弧角派生 3D 飞线渲染参数（8 档严格对齐 design_spec.md §2.4）。
 * - `flow` 缺省或 `state === 'unknown'` 时返回 `useLegacy: true`，100% 沿用旧单光点逻辑。
 */
export function computeArcFlowParams(
  flow?: GlobeArcFlow | null,
  opts: ComputeArcFlowOptions = {}
): ArcFlowParams {
  const arcAngleRad = clamp(opts.arcAngleRad ?? Math.PI / 3, 0, Math.PI);
  const light = Boolean(opts.light);
  const isLongArc = opts.isLongArc !== undefined ? opts.isLongArc : arcAngleRad >= 0.45;
  const baseSec = 1.6 + 1.6 * (arcAngleRad / Math.PI);

  const state = normalizeHealthState(flow?.state);
  const suppressAlertVisual = Boolean(flow?.suppressAlertVisual);
  if (!flow || state === 'unknown') {
    return {
      useLegacy: true,
      state: 'unknown',
      suppressAlertVisual,
      traverseSec: 3.57,
      slow: 1,
      packets: 1,
      tailFrac: 0.16,
      jitterAmp: 0,
      dropP: 0,
      headColor: null,
      haloColor: null,
      haloAlphaMin: 0,
      haloAlphaMax: 0,
      haloPulseHz: 0,
      lineAlpha: 0.84,
      lineDash: null,
      headRadiusBonus: 0,
      clustered: false,
      probeDissolveAt: null,
      arrivalRipple: false,
    };
  }

  const slow = computeSlowFactor(flow.stretch);
  const jitterAmp = computeJitterAmp(state, flow.jitterMs, flow.rttMs);
  const rawDropP = computeDropProbability(flow.lossPct);
  const amber = light ? '#FF9500' : '#FFB340';
  const red = light ? '#FF3B30' : '#FF6961';
  const green = light ? '#34C759' : '#30D158';
  const neutralProbe = light ? '#8E8E93' : '#98989D';

  const applySuppress = (params: ArcFlowParams): ArcFlowParams => {
    if (!suppressAlertVisual) return params;
    return {
      ...params,
      suppressAlertVisual: true,
      headColor: params.state === 'outage' ? neutralProbe : null,
      haloColor: null,
      haloAlphaMin: 0,
      haloAlphaMax: 0,
      haloPulseHz: 0,
      headRadiusBonus: 0,
    };
  };

  switch (state) {
    case 'healthy':
      return applySuppress({
        useLegacy: false,
        state,
        suppressAlertVisual: false,
        traverseSec: baseSec * slow,
        slow,
        packets: isLongArc ? 3 : 2,
        tailFrac: 0.16,
        jitterAmp,
        dropP: 0,
        headColor: null,
        haloColor: null,
        haloAlphaMin: 0,
        haloAlphaMax: 0,
        haloPulseHz: 0,
        lineAlpha: 0.84,
        lineDash: null,
        headRadiusBonus: 0,
        clustered: false,
        probeDissolveAt: null,
        arrivalRipple: true,
      });
    case 'recovering':
      return applySuppress({
        useLegacy: false,
        state,
        suppressAlertVisual: false,
        traverseSec: baseSec * slow,
        slow,
        packets: isLongArc ? 3 : 2,
        tailFrac: 0.16,
        jitterAmp,
        dropP: 0,
        headColor: green,
        haloColor: null,
        haloAlphaMin: 0,
        haloAlphaMax: 0,
        haloPulseHz: 0,
        lineAlpha: 0.84,
        lineDash: null,
        headRadiusBonus: 0,
        clustered: false,
        probeDissolveAt: null,
        arrivalRipple: true,
      });
    case 'elevated':
      return applySuppress({
        useLegacy: false,
        state,
        suppressAlertVisual: false,
        traverseSec: baseSec * slow,
        slow,
        packets: 2,
        tailFrac: 0.20,
        jitterAmp,
        dropP: rawDropP,
        headColor: amber,
        haloColor: null,
        haloAlphaMin: 0,
        haloAlphaMax: 0,
        haloPulseHz: 0,
        lineAlpha: 0.84,
        lineDash: null,
        headRadiusBonus: 0,
        clustered: false,
        probeDissolveAt: null,
        arrivalRipple: true,
      });
    case 'degraded':
      return applySuppress({
        useLegacy: false,
        state,
        suppressAlertVisual: false,
        traverseSec: baseSec * slow,
        slow,
        packets: isLongArc ? 2 : 1,
        tailFrac: 0.12,
        jitterAmp,
        dropP: rawDropP,
        headColor: amber,
        haloColor: amber,
        haloAlphaMin: 0.10,
        haloAlphaMax: 0.10,
        haloPulseHz: 0,
        lineAlpha: 0.84,
        lineDash: null,
        headRadiusBonus: 0,
        clustered: false,
        probeDissolveAt: null,
        arrivalRipple: false,
      });
    case 'critical': {
      const effectiveSlow = Math.max(slow, 2.2);
      return applySuppress({
        useLegacy: false,
        state,
        suppressAlertVisual: false,
        traverseSec: baseSec * effectiveSlow,
        slow: effectiveSlow,
        packets: isLongArc ? 3 : 2,
        tailFrac: 0.08,
        jitterAmp,
        dropP: rawDropP,
        headColor: red,
        haloColor: red,
        haloAlphaMin: 0.12,
        haloAlphaMax: 0.22,
        haloPulseHz: 0.4,
        lineAlpha: 0.84,
        lineDash: null,
        headRadiusBonus: 0.4,
        clustered: true,
        probeDissolveAt: null,
        arrivalRipple: false,
      });
    }
    case 'lossy':
      return applySuppress({
        useLegacy: false,
        state,
        suppressAlertVisual: false,
        traverseSec: baseSec * slow,
        slow,
        packets: isLongArc ? 3 : 2,
        tailFrac: 0.14,
        jitterAmp,
        dropP: Math.max(0.35, rawDropP),
        headColor: red,
        haloColor: null,
        haloAlphaMin: 0,
        haloAlphaMax: 0,
        haloPulseHz: 0,
        lineAlpha: 0.62,
        lineDash: null,
        headRadiusBonus: 0,
        clustered: false,
        probeDissolveAt: null,
        arrivalRipple: false,
      });
    case 'outage':
      return applySuppress({
        useLegacy: false,
        state,
        suppressAlertVisual: false,
        traverseSec: 3.2,
        slow: 1,
        packets: 1,
        tailFrac: 0,
        jitterAmp: 0,
        dropP: 1,
        headColor: '#8E8E93',
        haloColor: null,
        haloAlphaMin: 0,
        haloAlphaMax: 0,
        haloPulseHz: 0,
        lineAlpha: 0.42,
        lineDash: OUTAGE_LINE_DASH,
        headRadiusBonus: 0,
        clustered: false,
        probeDissolveAt: 0.55,
        arrivalRipple: false,
      });
  }
}

/** 从后端 live / health 字段便捷构造 GlobeArcFlow（优先采用 flow_state 驱动物理动效；无有效 state 或 unknown 返回 undefined） */
export function buildGlobeArcFlow(
  live?: LinkLiveStats | null,
  health?: LinkHealthInfo | null
): GlobeArcFlow | undefined {
  if (!health) return undefined;
  const flowState = normalizeHealthState(health.flow_state);
  const baseState = normalizeHealthState(health.state);
  const state = flowState !== 'unknown' ? flowState : baseState;
  if (state === 'unknown') return undefined;
  return {
    state,
    stretch: typeof health.stretch === 'number' && health.stretch > 0 ? health.stretch : undefined,
    jitterMs: typeof live?.jitter_ms === 'number' && live.jitter_ms >= 0 ? live.jitter_ms : undefined,
    rttMs: typeof live?.p50_ms === 'number' && live.p50_ms > 0 ? live.p50_ms : undefined,
    lossPct: typeof live?.loss_pct === 'number' && live.loss_pct >= 0 ? live.loss_pct : undefined,
    suppressAlertVisual: Boolean(health.suppressed),
  };
}

// ============================================================================
// 运营商轮换驻留时长纯函数
// ============================================================================

export function computeIspPeriodMs(
  basePeriodMs: number,
  worstState?: LinkHealthState | string | null,
  severeMultiplier = 1.5
): number {
  const base = Math.max(1000, Math.round(Number.isFinite(basePeriodMs) ? basePeriodMs : 4200));
  const mult = Number.isFinite(severeMultiplier) && severeMultiplier > 0 ? severeMultiplier : 1.5;
  return isCriticalOrOutage(worstState) ? Math.round(base * mult) : base;
}

export function computeResumeRemainingMs(
  durationMs: number,
  elapsedMs: number,
  minResumeMs = 1200
): number {
  const safeDur = Math.max(0, Number.isFinite(durationMs) ? durationMs : 0);
  const safeElapsed = clamp(elapsedMs, 0, safeDur);
  const rem = safeDur - safeElapsed;
  const floor = Math.min(safeDur, Math.max(0, Number.isFinite(minResumeMs) ? minResumeMs : 1200));
  return Math.max(rem, floor);
}

/**
 * 悬停/后台恢复时若剩余时长 < minResumeMs，对 (durationMs, elapsedMs) 做等比重标定：
 * - frac = min(0.95, elapsed / duration)
 * - duration' = round(remaining / (1 - frac))
 * - elapsed' = duration' - remaining
 * 保证 CSS 进度条视觉位置不回跳，且与 setTimeout 切换同步到达 100%（不满格空等）。
 */
export function computeRescaledResumeClock(
  durationMs: number,
  elapsedMs: number,
  minResumeMs = 1200
): { durationMs: number; elapsedMs: number; remainingMs: number } {
  const safeDur = Math.max(0, Math.round(Number.isFinite(durationMs) ? durationMs : 0));
  const safeElapsed = Math.round(clamp(elapsedMs, 0, safeDur));
  const rawRem = Math.max(0, safeDur - safeElapsed);
  if (safeDur <= 0 || safeElapsed <= 0) {
    return { durationMs: safeDur, elapsedMs: safeElapsed, remainingMs: rawRem };
  }
  const targetRem = Math.round(computeResumeRemainingMs(safeDur, safeElapsed, minResumeMs));
  if (targetRem <= rawRem) {
    return { durationMs: safeDur, elapsedMs: safeElapsed, remainingMs: rawRem };
  }
  const frac = Math.min(0.95, safeElapsed / safeDur);
  const nextDur = Math.max(targetRem, Math.round(targetRem / (1 - frac)));
  const nextElapsed = Math.max(0, nextDur - targetRem);
  return { durationMs: nextDur, elapsedMs: nextElapsed, remainingMs: targetRem };
}

// ============================================================================
// 3D 地球手动切源 cameraLock 飞行纯函数（design_spec.md §4.3）
// ============================================================================

export const CAMERA_LOCK_MIN_LAT = -55;
export const CAMERA_LOCK_MAX_LAT = 62;
export const CAMERA_LOCK_DEFAULT_ZOOM_DESKTOP = 1.75;
export const CAMERA_LOCK_DEFAULT_ZOOM_COMPACT = 1.6;
export const CAMERA_LOCK_MID_ZOOM_OUT = 1.35;
export const CAMERA_LOCK_WIDE_ANGLE_DEG = 120;

export function clampCameraLockLat(lat: number): number {
  return clamp(lat, CAMERA_LOCK_MIN_LAT, CAMERA_LOCK_MAX_LAT);
}

export function normalizeCameraLon(lon: number): number {
  if (!Number.isFinite(lon)) return 0;
  let v = (((lon + 180) % 360) + 360) % 360 - 180;
  if (v === -180) v = 180;
  return v;
}

export function easeInOutCubic(t: number): number {
  const x = clamp(t, 0, 1);
  return x < 0.5 ? 4 * x * x * x : 1 - Math.pow(-2 * x + 2, 3) / 2;
}

/** 相机飞行时长：clamp(450 + 4.2 * angleDeg, 600, 1100) ms */
export function computeCameraFlightDurationMs(angleDeg: number): number {
  const deg = Math.max(0, Number.isFinite(angleDeg) ? angleDeg : 0);
  return Math.round(clamp(450 + 4.2 * deg, 600, 1100));
}

/** 相机飞行缩放曲线；angleDeg > 120° 时在 progress = 0.4 处柔滑 zoom-out 至 ≤ 1.35 */
export function computeCameraFlightZoom(
  fromZoom: number,
  toZoom: number,
  progress: number,
  angleDeg: number
): number {
  const p = clamp(progress, 0, 1);
  const deg = Math.max(0, Number.isFinite(angleDeg) ? angleDeg : 0);
  if (deg <= CAMERA_LOCK_WIDE_ANGLE_DEG) {
    return fromZoom + (toZoom - fromZoom) * easeInOutCubic(p);
  }
  const midZoom = Math.min(CAMERA_LOCK_MID_ZOOM_OUT, fromZoom, toZoom);
  const pivot = 0.4;
  if (p <= pivot) {
    return fromZoom + (midZoom - fromZoom) * easeInOutCubic(p / pivot);
  }
  return midZoom + (toZoom - midZoom) * easeInOutCubic((p - pivot) / (1 - pivot));
}

export function resolveCameraLockTarget(
  lock: { lon: number; lat: number; zoom?: number },
  compact = false
): { lon: number; lat: number; zoom: number } {
  const defaultZoom = compact ? CAMERA_LOCK_DEFAULT_ZOOM_COMPACT : CAMERA_LOCK_DEFAULT_ZOOM_DESKTOP;
  const zoom =
    typeof lock.zoom === 'number' && Number.isFinite(lock.zoom) && lock.zoom > 0
      ? lock.zoom
      : defaultZoom;
  return {
    lon: normalizeCameraLon(lock.lon),
    lat: clampCameraLockLat(lock.lat),
    zoom,
  };
}
