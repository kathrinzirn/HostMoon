import React, { useMemo, useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Crosshair,
  GitCompareArrows,
} from 'lucide-react';
import {
  HEALTH_GROUP_SCOPE_PRIORITY,
  HEALTH_STATE_PRIORITY,
  formatDurationSince,
  formatIncidentTimeRange,
  healthStateMeta,
  isAlertState,
  isSevereState,
  normalizeHealthState,
  useNowTick,
  type HealthGroupItem,
  type LinkHealthState,
} from '../utils/linkHealth';

const RECOVERING_KEEP_MS = 10 * 60 * 1000;

/** 单个受影响成员的脱敏元信息（严禁包含 IP、hostname 或 host_id） */
export interface LinkHealthGroupMemberMeta {
  /** 脱敏运营商名，如 "联通" / "教育网" */
  isp?: string;
  /** 脱敏城市/节点 IATA，如 "PEK" / "SHA" / "CAN" */
  iata?: string;
  /** 成员实时 3m P50（ms），用于拼出区间如 356~423ms */
  liveP50Ms?: number;
  /** 成员基线 P50（ms），用于拼出区间如 125~158ms */
  baselineP50Ms?: number;
}

export interface LinkHealthBannerProps {
  /** 后端权威共因聚合分组（按 source > route > isp > region > target 展示；无异常时返回 null 零占位） */
  groups?: readonly HealthGroupItem[] | null;
  /** 可选：成员脱敏元信息映射（key 与 group.members 一致），提供时自动聚合运营商名与 RTT/基线区间 */
  memberMetaMap?: Readonly<Record<string, LinkHealthGroupMemberMeta>>;
  /** 可选：按协议族过滤（未传则展示全部） */
  family?: 'ipv4' | 'ipv6';
  /** 可选：按探测协议过滤（未传则展示全部） */
  protocol?: string;
  /** 是否保留 recovering 恢复中提示条（默认 true，恢复满 10 分钟后自动隐藏） */
  showRecovering?: boolean;
  /** 点击「聚焦」回调；primaryIsp 为自动推导的受影响最多 ISP（供四网切换地球与矩阵焦点） */
  onFocusGroup?: (group: HealthGroupItem, primaryIsp?: string) => void;
  /** 点击「加入对比」回调；传入该组全部脱敏 member 键（管理端 target_id / 游客端 ptgt_*） */
  onCompareGroup?: (members: string[], group: HealthGroupItem) => void;
  /** 可选：当前已加入趋势对比的 member 键集合，用于渲染克制「已对比」状态 */
  selectedMembers?: ReadonlySet<string> | readonly string[];
  /** 容器外观：card = 独立液态玻璃态势条；embedded = 贴合矩阵卡片顶缘内嵌条 */
  variant?: 'card' | 'embedded';
  /** 紧凑模式（窄屏/移动端） */
  compact?: boolean;
  className?: string;
}

function fmtRoundMs(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '—';
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)}s`;
  return ms >= 100 ? `${Math.round(ms)}ms` : `${ms.toFixed(1)}ms`;
}

function fmtRangeMs(values: number[]): string | null {
  const valid = values.filter((v) => Number.isFinite(v) && v > 0);
  if (valid.length === 0) return null;
  const min = Math.min(...valid);
  const max = Math.max(...valid);
  if (max - min < 1 || valid.length === 1) {
    return fmtRoundMs(min);
  }
  if (max >= 1000) {
    return `${fmtRoundMs(min)}~${fmtRoundMs(max)}`;
  }
  const minTxt = min >= 100 ? String(Math.round(min)) : min.toFixed(1);
  const maxTxt = max >= 100 ? String(Math.round(max)) : max.toFixed(1);
  return minTxt === maxTxt ? `${minTxt}ms` : `${minTxt}~${maxTxt}ms`;
}

function resolvePrimaryIsp(
  group: HealthGroupItem,
  memberMetaMap?: Readonly<Record<string, LinkHealthGroupMemberMeta>>
): string | undefined {
  if (memberMetaMap && group.members?.length) {
    const counts = new Map<string, number>();
    for (const id of group.members) {
      const isp = memberMetaMap[id]?.isp?.trim();
      if (!isp) continue;
      counts.set(isp, (counts.get(isp) ?? 0) + 1);
    }
    let bestIsp: string | undefined;
    let bestCount = 0;
    for (const [isp, count] of counts.entries()) {
      if (count > bestCount) {
        bestIsp = isp;
        bestCount = count;
      }
    }
    if (bestIsp) return bestIsp;
  }
  if (group.isps && group.isps.length > 0 && group.isps[0]) {
    return group.isps[0];
  }
  if (group.scope === 'isp' && group.key) {
    return group.key;
  }
  return undefined;
}

function formatFamilyShortTag(family?: string): 'v4' | 'v6' | '' {
  const f = String(family || '').trim().toLowerCase();
  if (f === 'ipv4' || f === 'v4') return 'v4';
  if (f === 'ipv6' || f === 'v6') return 'v6';
  return '';
}

function getRegionFamilyTag(group: HealthGroupItem, includeFamilyTag: boolean): 'v4' | 'v6' | '' {
  if (!includeFamilyTag || group.scope !== 'region') return '';
  const tag = formatFamilyShortTag(group.family);
  if (!tag) return '';
  const rawLabel = String(group.label || group.key || '').trim();
  if (/\b(?:ip)?v[46]\b/i.test(rawLabel)) return '';
  return tag;
}

function buildGroupTitle(group: HealthGroupItem, includeFamilyTag = false): string {
  const rawLabel = String(group.label || group.key || '')
    .trim()
    .replace(/\s*走廊$/g, '')
    .trim();
  if (group.scope === 'route') {
    return rawLabel || String(group.key || '').trim() || '骨干线路';
  }
  if (group.scope === 'source') {
    return rawLabel || '源节点出口';
  }
  const base = rawLabel || '链路异常';
  const famTag = getRegionFamilyTag(group, includeFamilyTag);
  return famTag ? `${base} ${famTag}` : base;
}

function bannerStateVerb(state: LinkHealthState): string {
  switch (state) {
    case 'critical':
    case 'degraded':
      return '网络降级中';
    case 'lossy':
      return '持续丢包';
    case 'elevated':
      return '延迟升高';
    case 'outage':
      return '网络中断';
    case 'recovering':
      return '恢复中';
    default:
      return healthStateMeta(state).label;
  }
}

function buildIspSummary(
  group: HealthGroupItem,
  memberMetaMap?: Readonly<Record<string, LinkHealthGroupMemberMeta>>
): string {
  if (group.scope !== 'route' && group.scope !== 'source') {
    return '';
  }
  if (memberMetaMap && group.members?.length) {
    const counts = new Map<string, number>();
    const ispOrder: string[] = [];
    for (const id of group.members) {
      const isp = memberMetaMap[id]?.isp?.trim();
      if (!isp) continue;
      if (!counts.has(isp)) {
        counts.set(isp, 0);
        ispOrder.push(isp);
      }
      counts.set(isp, (counts.get(isp) ?? 0) + 1);
    }
    if (ispOrder.length > 0) {
      ispOrder.sort((a, b) => (counts.get(b) ?? 0) - (counts.get(a) ?? 0));
      return ispOrder.join(' + ');
    }
  }
  if (group.isps && group.isps.length > 0) {
    const uniqIsps = Array.from(new Set(group.isps.map((s) => String(s || '').trim()).filter(Boolean)));
    if (uniqIsps.length > 0) {
      return uniqIsps.join(' + ');
    }
  }
  return '';
}

function buildLatencySummary(
  group: HealthGroupItem,
  memberMetaMap?: Readonly<Record<string, LinkHealthGroupMemberMeta>>
): string {
  const st = normalizeHealthState(group.state);
  if (st === 'outage') {
    return group.loss_pct != null && group.loss_pct > 0
      ? `PLR ${group.loss_pct >= 99.95 ? '100%' : `${group.loss_pct.toFixed(1)}%`}`
      : '连续超时';
  }
  if (st === 'lossy') {
    const lossStr =
      group.loss_pct != null && Number.isFinite(group.loss_pct)
        ? `PLR ${group.loss_pct >= 99.95 ? '100%' : `${group.loss_pct.toFixed(1)}%`}`
        : '';
    const liveStr =
      group.live_p50_ms && group.live_p50_ms > 0 ? `RTT ${fmtRoundMs(group.live_p50_ms)}` : '';
    return [lossStr, liveStr].filter(Boolean).join(' · ');
  }

  const liveVals: number[] = [];
  const baseVals: number[] = [];
  if (memberMetaMap && group.members?.length) {
    for (const id of group.members) {
      const m = memberMetaMap[id];
      if (m?.liveP50Ms && m.liveP50Ms > 0) liveVals.push(m.liveP50Ms);
      if (m?.baselineP50Ms && m.baselineP50Ms > 0) baseVals.push(m.baselineP50Ms);
    }
  }

  const liveRange = fmtRangeMs(liveVals);
  const baseRange = fmtRangeMs(baseVals);
  const liveText = liveRange ?? (group.live_p50_ms && group.live_p50_ms > 0 ? fmtRoundMs(group.live_p50_ms) : '');
  const baseText =
    baseRange ?? (group.baseline_p50_ms && group.baseline_p50_ms > 0 ? fmtRoundMs(group.baseline_p50_ms) : '');

  if (st === 'recovering') {
    if (liveText && baseText) return `RTT ${liveText} (基线 ${baseText})`;
    if (baseText) return `基线 ${baseText}`;
    return liveText ? `RTT ${liveText}` : '';
  }

  const ratioTag =
    !liveRange && group.ratio && Number.isFinite(group.ratio) && group.ratio >= 1.25
      ? ` ×${group.ratio.toFixed(1)}`
      : '';

  if (liveText && baseText) {
    return `RTT ${liveText} (基线 ${baseText}${ratioTag})`;
  }
  if (liveText) {
    return `RTT ${liveText}${ratioTag}`;
  }
  if (group.loss_pct != null && group.loss_pct >= 2) {
    return `PLR ${group.loss_pct.toFixed(1)}%`;
  }
  return '';
}

function compareGroups(a: HealthGroupItem, b: HealthGroupItem): number {
  const sa = normalizeHealthState(a.state);
  const sb = normalizeHealthState(b.state);
  // 严重异常 (>= degraded) > 延迟升高 (elevated) > 恢复中 (recovering)
  const tier = (s: ReturnType<typeof normalizeHealthState>) =>
    isSevereState(s) ? 3 : isAlertState(s) ? 2 : s === 'recovering' ? 1 : 0;
  const tierDiff = tier(sb) - tier(sa);
  if (tierDiff !== 0) return tierDiff;

  // 共因聚合优先级：source > route > isp > region > target
  const scopeDiff =
    (HEALTH_GROUP_SCOPE_PRIORITY[b.scope] ?? 0) - (HEALTH_GROUP_SCOPE_PRIORITY[a.scope] ?? 0);
  if (scopeDiff !== 0) return scopeDiff;

  // 同 scope 按状态严重度降序
  const prioDiff = HEALTH_STATE_PRIORITY[sb] - HEALTH_STATE_PRIORITY[sa];
  if (prioDiff !== 0) return prioDiff;

  // 受影响成员数降序
  const countDiff = (b.affected_count || 0) - (a.affected_count || 0);
  if (countDiff !== 0) return countDiff;

  // 更早开始优先
  const ta = a.started_at_ms ?? Number.MAX_SAFE_INTEGER;
  const tb = b.started_at_ms ?? Number.MAX_SAFE_INTEGER;
  return ta - tb;
}

interface BannerRowProps {
  group: HealthGroupItem;
  nowMs: number;
  memberMetaMap?: Readonly<Record<string, LinkHealthGroupMemberMeta>>;
  selectedSet: ReadonlySet<string> | null;
  showRegionFamilyTag: boolean;
  onFocusGroup?: (group: HealthGroupItem, primaryIsp?: string) => void;
  onCompareGroup?: (members: string[], group: HealthGroupItem) => void;
  compact: boolean;
  isPrimary: boolean;
  extraCount: number;
  expanded: boolean;
  onToggleExpand?: () => void;
}

const LinkHealthBannerRow: React.FC<BannerRowProps> = ({
  group,
  nowMs,
  memberMetaMap,
  selectedSet,
  showRegionFamilyTag,
  onFocusGroup,
  onCompareGroup,
  compact,
  isPrimary,
  extraCount,
  expanded,
  onToggleExpand,
}) => {
  const state = normalizeHealthState(group.state);
  const meta = healthStateMeta(state);
  const isRecovering = state === 'recovering';
  const baseTitle = buildGroupTitle(group, false);
  const regionFamilyTag = getRegionFamilyTag(group, showRegionFamilyTag);
  const title = buildGroupTitle(group, showRegionFamilyTag);
  const statusVerb = bannerStateVerb(state);
  const ispSummary = buildIspSummary(group, memberMetaMap);
  const latencySummary = buildLatencySummary(group, memberMetaMap);
  const primaryIsp = resolvePrimaryIsp(group, memberMetaMap);
  const rawMembers = group.members ?? [];
  const memberCount = rawMembers.length;
  const comparableMembers = memberMetaMap
    ? rawMembers.filter((id) => Object.prototype.hasOwnProperty.call(memberMetaMap, id))
    : rawMembers;
  const comparableCount = comparableMembers.length;
  const isCompared =
    comparableCount > 0 &&
    selectedSet != null &&
    comparableMembers.every((id) => selectedSet.has(id));

  const countRatio =
    group.member_total > 1 && group.affected_count > 0
      ? `${group.affected_count}/${group.member_total}`
      : '';

  const timeRange = formatIncidentTimeRange(
    group.started_at_ms,
    isRecovering ? group.recovered_at_ms : null,
    nowMs
  );
  const onsetDur = !isRecovering ? formatDurationSince(group.started_at_ms, nowMs) : '';
  const incidentDur =
    isRecovering && group.started_at_ms && group.recovered_at_ms
      ? formatDurationSince(group.started_at_ms, group.recovered_at_ms)
      : isRecovering
        ? formatDurationSince(group.recovered_at_ms, nowMs)
        : '';

  const showJitter =
    !isRecovering &&
    state !== 'outage' &&
    state !== 'lossy' &&
    typeof group.jitter_ms === 'number' &&
    Number.isFinite(group.jitter_ms) &&
    group.jitter_ms >= 20;

  const showLossExtra =
    !isRecovering &&
    state !== 'outage' &&
    state !== 'lossy' &&
    typeof group.loss_pct === 'number' &&
    Number.isFinite(group.loss_pct) &&
    group.loss_pct >= 2;

  const segments: string[] = [];
  if (ispSummary) segments.push(ispSummary);
  if (countRatio) segments.push(countRatio);
  if (isRecovering) {
    if (incidentDur) {
      segments.push(
        group.started_at_ms && group.recovered_at_ms ? `持续 ${incidentDur}` : `${incidentDur}前恢复`
      );
    }
  } else if (onsetDur) {
    segments.push(`持续 ${onsetDur}`);
  }
  if (latencySummary) segments.push(latencySummary);
  if (showJitter) segments.push(`抖动 ±${Math.round(group.jitter_ms!)}ms`);
  if (showLossExtra) segments.push(`PLR ${group.loss_pct!.toFixed(1)}%`);

  const headline = `${title} ${statusVerb}${timeRange ? ` ${timeRange}` : ''}`;
  const fullSummaryTitle = `${headline}${segments.length > 0 ? ` · ${segments.join(' · ')}` : ''}`;

  const canFocus = Boolean(onFocusGroup);
  const canCompare = Boolean(onCompareGroup && memberCount > 0);

  return (
    <div
      className={`flex flex-wrap sm:flex-nowrap items-center justify-between gap-x-2.5 gap-y-1.5 min-w-0 ${
        compact ? 'px-2.5 py-1.5' : 'px-3 py-1.5'
      } ${!isPrimary ? 'border-t border-[var(--hm-border)]/75' : ''}`}
    >
      {/* 左侧：克制状态图标 + 脱敏共因摘要 */}
      <div
        title={fullSummaryTitle}
        className="flex items-center gap-2 min-w-0 flex-1 text-[11.5px] leading-[18px] tabular-nums"
      >
        <span className="relative inline-flex items-center justify-center shrink-0">
          {isRecovering ? (
            <CheckCircle2 className={`size-3.5 shrink-0 ${meta.textClass}`} aria-hidden="true" />
          ) : (
            <AlertTriangle className={`size-3.5 shrink-0 ${meta.textClass}`} aria-hidden="true" />
          )}
        </span>

        <div className="min-w-0 flex-1 flex flex-wrap items-baseline gap-x-1.5 gap-y-0.5 sm:flex-nowrap sm:overflow-hidden">
          <span
            className={`inline-flex items-baseline gap-1 font-semibold whitespace-nowrap shrink-0 ${meta.textClass}`}
          >
            <span>{baseTitle}</span>
            {regionFamilyTag && (
              <span className="self-center font-mono text-[9.5px] font-medium leading-none px-1 py-[1.5px] rounded-[4px] border border-current/25 opacity-80">
                {regionFamilyTag}
              </span>
            )}
            <span>{statusVerb}</span>
          </span>
          {timeRange && (
            <span className="font-mono text-[11px] text-[var(--hm-text-secondary)] whitespace-nowrap shrink-0">
              {timeRange}
            </span>
          )}
          {!isRecovering && !timeRange && onsetDur && (
            <>
              <span className="opacity-35 select-none shrink-0" aria-hidden="true">
                ·
              </span>
              <span className="font-mono text-[11px] text-[var(--hm-text-secondary)] whitespace-nowrap shrink-0">
                持续 {onsetDur}
              </span>
            </>
          )}
          {isRecovering && incidentDur && (
            <>
              <span className="opacity-35 select-none shrink-0" aria-hidden="true">
                ·
              </span>
              <span className="font-mono text-[11px] text-[var(--hm-muted)] whitespace-nowrap shrink-0">
                {group.started_at_ms && group.recovered_at_ms
                  ? `持续 ${incidentDur}`
                  : `${incidentDur}前恢复`}
              </span>
            </>
          )}
          {ispSummary && (
            <>
              <span className="opacity-35 select-none shrink-0" aria-hidden="true">
                ·
              </span>
              <span className="text-[var(--hm-text)] font-medium whitespace-nowrap shrink-0">
                {ispSummary}
              </span>
            </>
          )}
          {latencySummary && (
            <>
              <span
                className="hidden md:inline opacity-35 select-none shrink-0"
                aria-hidden="true"
              >
                ·
              </span>
              <span className="font-mono text-[11px] text-[var(--hm-text-secondary)] truncate min-w-0">
                {latencySummary}
              </span>
            </>
          )}
          {showJitter && (
            <>
              <span
                className="hidden xl:inline opacity-35 select-none shrink-0"
                aria-hidden="true"
              >
                ·
              </span>
              <span className="hidden xl:inline font-mono text-[10.5px] text-[var(--hm-muted)] whitespace-nowrap shrink-0">
                抖动 ±{Math.round(group.jitter_ms!)}ms
              </span>
            </>
          )}
          {showLossExtra && (
            <>
              <span
                className="hidden xl:inline opacity-35 select-none shrink-0"
                aria-hidden="true"
              >
                ·
              </span>
              <span className="hidden xl:inline font-mono text-[10.5px] text-hm-error whitespace-nowrap shrink-0">
                PLR {group.loss_pct!.toFixed(1)}%
              </span>
            </>
          )}
        </div>
      </div>

      {/* 右侧：Apple Liquid Glass 克制磨砂胶囊操作按钮 */}
      {(canFocus || canCompare || (isPrimary && extraCount > 0)) && (
        <div className="inline-flex items-center gap-1.5 shrink-0 ml-auto">
          {canFocus && (
            <button
              type="button"
              onClick={() => onFocusGroup?.(group, primaryIsp)}
              title={
                primaryIsp
                  ? `聚焦至受影响最多的「${primaryIsp}」并暂停轮换`
                  : `聚焦查看「${title}」`
              }
              className="hm-pill-btn !h-[22px] !px-2 !py-0 text-[10.5px] leading-none gap-1"
            >
              <Crosshair className="size-2.5 opacity-80 shrink-0" aria-hidden="true" />
              <span>聚焦</span>
            </button>
          )}
          {canCompare && (
            <button
              type="button"
              onClick={() => onCompareGroup?.(rawMembers.slice(), group)}
              aria-pressed={isCompared}
              title={
                memberMetaMap && comparableCount > 0 && comparableCount < memberCount
                  ? isCompared
                    ? `该组当前视图 ${comparableCount} 条链路已在下方趋势图中`
                    : `一键勾选该组当前视图 ${comparableCount} 条链路加入下方趋势对比`
                  : isCompared
                    ? `该组全部 ${memberCount} 条链路已在下方趋势图中`
                    : `一键勾选该组全部 ${memberCount} 条链路加入下方趋势对比`
              }
              className={`hm-pill-btn !h-[22px] !px-2 !py-0 text-[10.5px] leading-none gap-1 ${
                isCompared ? 'hm-pill-btn-active' : ''
              }`}
            >
              <GitCompareArrows className="size-2.5 opacity-80 shrink-0" aria-hidden="true" />
              <span>{isCompared ? '已对比' : '加入对比'}</span>
            </button>
          )}
          {isPrimary && extraCount > 0 && onToggleExpand && (
            <button
              type="button"
              onClick={onToggleExpand}
              aria-expanded={expanded}
              title={expanded ? '收起其余异常分组' : `展开查看其余 ${extraCount} 个异常分组`}
              className="hm-pill-btn !h-[22px] !px-2 !py-0 text-[10.5px] font-mono leading-none gap-0.5 tabular-nums"
            >
              <span>+{extraCount}</span>
              {expanded ? (
                <ChevronUp className="size-3 opacity-75 shrink-0" aria-hidden="true" />
              ) : (
                <ChevronDown className="size-3 opacity-75 shrink-0" aria-hidden="true" />
              )}
            </button>
          )}
        </div>
      )}
    </div>
  );
};

interface InnerBannerProps extends Omit<LinkHealthBannerProps, 'groups'> {
  candidates: readonly HealthGroupItem[];
}

const LinkHealthBannerInner: React.FC<InnerBannerProps> = ({
  candidates,
  memberMetaMap,
  family,
  showRecovering = true,
  onFocusGroup,
  onCompareGroup,
  selectedMembers,
  variant = 'card',
  compact = false,
  className = '',
}) => {
  const showRegionFamilyTag = !family;
  const nowMs = useNowTick(30000);
  const [expanded, setExpanded] = useState(false);

  const visibleGroups = useMemo(() => {
    const out = candidates.filter((g) => {
      const st = normalizeHealthState(g.state);
      if (isAlertState(st)) return true;
      if (st === 'recovering' && showRecovering) {
        if (g.recovered_at_ms && Number.isFinite(g.recovered_at_ms)) {
          return nowMs - g.recovered_at_ms <= RECOVERING_KEEP_MS;
        }
        return true;
      }
      return false;
    });
    out.sort(compareGroups);
    return out;
  }, [candidates, showRecovering, nowMs]);

  const selectedSet = useMemo<ReadonlySet<string> | null>(() => {
    if (!selectedMembers) return null;
    if (selectedMembers instanceof Set) return selectedMembers;
    return new Set(selectedMembers as readonly string[]);
  }, [selectedMembers]);

  if (visibleGroups.length === 0) return null;

  const primary = visibleGroups[0];
  const rest = visibleGroups.slice(1);
  const primaryMeta = healthStateMeta(primary.state);

  const isEmbedded = variant === 'embedded';

  const content = (
    <>
      <LinkHealthBannerRow
        group={primary}
        nowMs={nowMs}
        memberMetaMap={memberMetaMap}
        selectedSet={selectedSet}
        showRegionFamilyTag={showRegionFamilyTag}
        onFocusGroup={onFocusGroup}
        onCompareGroup={onCompareGroup}
        compact={compact}
        isPrimary
        extraCount={rest.length}
        expanded={expanded}
        onToggleExpand={rest.length > 0 ? () => setExpanded((v) => !v) : undefined}
      />

      {expanded && rest.length > 0 && (
        <div className="bg-white/35 dark:bg-black/15">
          {rest.map((g, idx) => (
            <LinkHealthBannerRow
              key={`${g.scope}:${g.key}:${g.family ?? ''}:${g.protocol ?? ''}:${idx}`}
              group={g}
              nowMs={nowMs}
              memberMetaMap={memberMetaMap}
              selectedSet={selectedSet}
              showRegionFamilyTag={showRegionFamilyTag}
              onFocusGroup={onFocusGroup}
              onCompareGroup={onCompareGroup}
              compact={compact}
              isPrimary={false}
              extraCount={0}
              expanded={false}
            />
          ))}
        </div>
      )}
    </>
  );

  if (isEmbedded) {
    return (
      <div
        role="status"
        aria-live="polite"
        className={`min-w-0 overflow-hidden border-b transition-colors ${primaryMeta.bannerClass} ${className}`}
      >
        {content}
      </div>
    );
  }

  return (
    <div
      role="status"
      aria-live="polite"
      className={`min-w-0 overflow-hidden rounded-[14px] bg-white/94 dark:bg-[#0f1626]/92 shadow-[0_2px_10px_-4px_rgba(15,23,42,0.10)] dark:shadow-[0_4px_14px_-4px_rgba(0,0,0,0.38)] ${className}`}
    >
      <div
        className={`rounded-[14px] border transition-colors shadow-[inset_0_1px_0_rgba(255,255,255,0.68)] dark:shadow-[inset_0_1px_0_rgba(255,255,255,0.08)] ${primaryMeta.bannerClass}`}
      >
        {content}
      </div>
    </div>
  );
};

/**
 * 实时共因聚合态势条（管理端与游客端共用，严守脱敏）：
 * - 消费后端权威 `health_groups`（按 `source > route > isp > region > target` 排序）；
 * - 解决四网矩阵折叠单行时，非当前轮播运营商/骨干线路异常不可见的盲区；
 * - 无异常或仅 `healthy`/`unknown` 时直接返回 `null`（零占位、零定时器订阅）。
 */
export const LinkHealthBanner: React.FC<LinkHealthBannerProps> = React.memo(({
  groups,
  family,
  protocol,
  showRecovering = true,
  ...rest
}) => {
  const candidates = useMemo(() => {
    if (!groups || groups.length === 0) return [];
    const wantFam = family ? family.toLowerCase() : '';
    const wantProto = protocol ? protocol.toLowerCase() : '';
    return groups.filter((g) => {
      if (!g) return false;
      const st = normalizeHealthState(g.state);
      if (!isAlertState(st) && !(showRecovering && st === 'recovering')) {
        return false;
      }
      if (wantFam && g.family && g.family.toLowerCase() !== wantFam) {
        return false;
      }
      if (wantProto && g.protocol && g.protocol.toLowerCase() !== wantProto) {
        return false;
      }
      return true;
    });
  }, [groups, family, protocol, showRecovering]);

  if (candidates.length === 0) return null;

  return (
    <LinkHealthBannerInner
      candidates={candidates}
      family={family}
      showRecovering={showRecovering}
      {...rest}
    />
  );
});
