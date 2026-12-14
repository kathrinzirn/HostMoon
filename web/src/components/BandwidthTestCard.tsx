import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import {
  Activity,
  ArrowDownUp,
  ChevronDown,
  ChevronUp,
  Play,
  Radio,
  Server,
  SlidersHorizontal,
  Square,
  AlertTriangle,
  Pin,
  ArrowRight,
} from 'lucide-react';
import { apiFetch, escapeHtml } from '../api';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { StatusPill } from './ui/GlassSurface';
import { EChart } from './EChart';
import { SegmentedControl } from './SegmentedControl';
import { useIsMobile } from '../hooks/useMediaQuery';
import {
  BandwidthDirectionResult,
  BandwidthTestResult,
  buildBandwidthChartData,
  fmtMbps,
  fmtTrafficBytes,
  formatCCAlgo,
  formatRetrans,
  shortHostLabel,
} from '../utils/bandwidth';
import { TransferIPFamilyOption } from '../utils/relayRoutes';

export interface BandwidthActionControl {
  running: boolean;
  starting: boolean;
  cancelling: boolean;
  canStart: boolean;
  startLabel: string;
  start: () => void;
  cancel: () => void;
}

export interface BandwidthPinSnapshot {
  routeMode: 'direct' | 'relay';
  protocol: 'tcp' | 'udp';
  durationSec: number;
  targetMbps: number;
  result: BandwidthTestResult | null;
}

export interface BandwidthTestCardProps {
  sourceHostId: string;
  sourceHostName: string;
  sourceIATA?: string;
  sourceInboundEnabled?: boolean;
  targetHostId: string;
  targetHostName: string;
  targetIATA?: string;
  targetInboundEnabled?: boolean;
  /** 若当前路径已配全局中继或在中继弹窗中选中了候选节点，传入该中继信息以启用「直连 | 中继」切换 */
  relayHostId?: string;
  relayHostName?: string;
  relayIATA?: string;
  segmentAFamily?: TransferIPFamilyOption;
  segmentBFamily?: TransferIPFamilyOption;
  /** 紧凑模式（用于路径中继设置弹窗） */
  compact?: boolean;
  /** 外层同步锁定的直连协议族（与延迟卡片 IPv4/IPv6 切换同步）；不传或 'auto' 时由后端自动选择 */
  directFamily?: TransferIPFamilyOption;
  /** 可选：将主操作按钮控制句柄暴露给外层（例如移动端全屏 Sheet 吸底主按钮） */
  onActionControlChange?: (ctrl: BandwidthActionControl) => void;
  /** 可选：隐藏卡片内部主操作按钮（当外层 Sheet 底部承载主按钮时使用） */
  hideInlineAction?: boolean;
  /** 是否处于跨源临时固定状态 */
  pinned?: boolean;
  /** 切换临时固定状态回调（传入时在卡片头展示图钉图标按钮） */
  onTogglePin?: (snapshot: BandwidthPinSnapshot) => void;
  /** 固定面板挂载时的初始测速参数与已测快照 */
  initialResult?: BandwidthTestResult | null;
  initialRouteMode?: 'direct' | 'relay';
  initialProtocol?: 'tcp' | 'udp';
  initialDurationSec?: number;
  initialTargetMbps?: number;
  /** 测速状态或结果变化时向外同步最新快照（便于已固定面板与外层对比表联动） */
  onSnapshotChange?: (snapshot: BandwidthPinSnapshot) => void;
  /** 处于跨源对比或已固定上下文时自动展示「源 → 目标 / IATA / 协议栈 / 模式」区分横条 */
  crossSourceMode?: boolean;
  /** 跨源对比时的源节点专属区分色 */
  sourceAccentColor?: string;
}

const DURATION_OPTIONS = [
  { value: '10', label: '10s' },
  { value: '30', label: '30s' },
  { value: '60', label: '60s' },
];

const UDP_BITRATE_OPTIONS = [
  { value: '50', label: '50M' },
  { value: '100', label: '100M' },
  { value: '200', label: '200M' },
  { value: '500', label: '500M' },
  { value: '1000', label: '1G' },
];

/**
 * 拓扑舞台局部样式：明暗双主题色板（CSS 变量）+ 纯 CSS 动画（虚线流动 / 节点呼吸 / 发送脉冲）。
 * 仅作用于 .hm-bw-* 命名空间，尊重系统「减少动态效果」偏好。
 */
const BW_STAGE_STYLE = `
.hm-bw-stage{--bw-fwd:#0a84ff;--bw-rev:#30d158;--bw-relay:#ff9f0a;--bw-src:#bf5af2;--bw-dst:#0a84ff;--bw-fail:#ff453a;}
.light .hm-bw-stage{--bw-fwd:#007aff;--bw-rev:#248a3d;--bw-relay:#c93400;--bw-src:#7d2ca8;--bw-dst:#007aff;--bw-fail:#d70015;}
@keyframes hm-bw-dash{to{stroke-dashoffset:-16}}
@keyframes hm-bw-breath{0%,100%{transform:scale(.9);opacity:.6}50%{transform:scale(1.06);opacity:1}}
@keyframes hm-bw-ping{0%{transform:scale(.92);opacity:.6}80%,100%{transform:scale(1.6);opacity:0}}
.hm-bw-flow{animation:hm-bw-dash .8s linear infinite}
.hm-bw-breath{animation:hm-bw-breath 3.6s ease-in-out infinite;transform-origin:center}
.hm-bw-ping{animation:hm-bw-ping 1.8s cubic-bezier(0,0,.2,1) infinite;transform-origin:center}
@media (prefers-reduced-motion:reduce){.hm-bw-flow,.hm-bw-breath,.hm-bw-ping{animation:none}}
`;

/** 协议族展示名：ipv4 → IPv4，ipv6 → IPv6，其余原样大写 */
function fmtFamily(fam?: string): string {
  const s = (fam || '').trim().toLowerCase();
  if (!s || s === 'auto') return '';
  if (s.includes('6')) return 'IPv6';
  if (s.includes('4')) return 'IPv4';
  return s.toUpperCase();
}

type RailState = 'idle' | 'pending' | 'active' | 'done' | 'cancelled' | 'failed';

interface RailSeg {
  xa: number;
  ya: number;
  cx: number;
  cy: number;
  xb: number;
  yb: number;
}

interface StageGeo {
  W: number;
  H: number;
  x0: number;
  x1: number;
  cy: number;
}

const FLAG_RE = /([\u{1F1E6}-\u{1F1FF}]{2})/u;

/** 拆出节点名称中的国旗 emoji（放入节点徽章），余下文字作为名称标签 */
function splitFlag(name: string): { flag: string; label: string } {
  const s = (name || '').trim();
  const m = s.match(FLAG_RE);
  if (!m) return { flag: '', label: s || '节点' };
  const rest = s.replace(m[1], '').replace(/\s{2,}/g, ' ').trim();
  return { flag: m[1], label: rest || s };
}

function arcSeg(xa: number, xb: number, y: number, depth: number): RailSeg {
  return { xa, ya: y, cx: (xa + xb) / 2, cy: y + depth, xb, yb: y };
}

function segPath(s: RailSeg): string {
  return `M${s.xa.toFixed(1)} ${s.ya.toFixed(1)}Q${s.cx.toFixed(1)} ${s.cy.toFixed(1)} ${s.xb.toFixed(1)} ${s.yb.toFixed(1)}`;
}

/** 沿二次曲线终点切线方向绘制开口箭头 */
function arrowPath(s: RailSeg, size: number): string {
  const ang = Math.atan2(s.yb - s.cy, s.xb - s.cx);
  const bx = s.xb - size * Math.cos(ang);
  const by = s.yb - size * Math.sin(ang);
  const px = -Math.sin(ang) * size * 0.62;
  const py = Math.cos(ang) * size * 0.62;
  return `M${(bx + px).toFixed(1)} ${(by + py).toFixed(1)}L${s.xb.toFixed(1)} ${s.yb.toFixed(1)}L${(bx - px).toFixed(1)} ${(by - py).toFixed(1)}`;
}

/** 速率强弱（相对两向最大值 + 绝对量级对数）→ 0..1，用于轻微呼应线宽与辉光 */
function strengthOf(v: number | undefined, max: number): number {
  if (typeof v !== 'number' || !Number.isFinite(v) || v <= 0) return 0;
  const ratio = max > 0 ? v / max : 0;
  const mag = Math.min(1, Math.log10(v + 1) / 4);
  return Math.max(0, Math.min(1, 0.55 * ratio + 0.45 * mag));
}

export const BandwidthTestCard: React.FC<BandwidthTestCardProps> = ({
  sourceHostId,
  sourceHostName,
  sourceIATA,
  sourceInboundEnabled,
  targetHostId,
  targetHostName,
  targetIATA,
  targetInboundEnabled,
  relayHostId,
  relayHostName,
  relayIATA,
  segmentAFamily = 'auto',
  segmentBFamily = 'auto',
  compact = false,
  directFamily,
  onActionControlChange,
  hideInlineAction = false,
  pinned = false,
  onTogglePin,
  initialResult = null,
  initialRouteMode,
  initialProtocol,
  initialDurationSec,
  initialTargetMbps,
  onSnapshotChange,
  crossSourceMode = false,
  sourceAccentColor,
}) => {
  const isMobile = useIsMobile();
  const cardRef = useRef<HTMLDivElement | null>(null);
  const [cardWidth, setCardWidth] = useState<number>(0);
  const [paramsOpen, setParamsOpen] = useState<boolean>(false);

  const hasRelay = Boolean(relayHostId && relayHostId.trim());
  const directAvailable =
    sourceInboundEnabled === undefined && targetInboundEnabled === undefined
      ? true
      : Boolean(sourceInboundEnabled || targetInboundEnabled);

  const [routeMode, setRouteMode] = useState<'direct' | 'relay'>(() =>
    initialRouteMode ?? (hasRelay && !directAvailable ? 'relay' : hasRelay ? 'relay' : 'direct')
  );
  const [protocol, setProtocol] = useState<'tcp' | 'udp'>(() => initialProtocol ?? 'tcp');
  const [targetMbps, setTargetMbps] = useState<number>(() => initialTargetMbps ?? 100);
  const [durationSec, setDurationSec] = useState<number>(() => initialDurationSec ?? 10);
  const [result, setResult] = useState<BandwidthTestResult | null>(() => initialResult);
  const [error, setError] = useState<string>('');
  const [starting, setStarting] = useState<boolean>(false);
  const [cancelling, setCancelling] = useState<boolean>(false);
  const [pollLost, setPollLost] = useState<boolean>(false);
  const [chartOpen, setChartOpen] = useState<boolean>(false);

  const pollTimerRef = useRef<number | null>(null);
  const activeTestIdRef = useRef<string>(initialResult?.status === 'running' ? initialResult.test_id : '');
  const genRef = useRef<number>(0);
  const mountedRef = useRef<boolean>(true);
  const prevContextKeyRef = useRef<string>('');
  const onSnapshotChangeRef = useRef(onSnapshotChange);
  onSnapshotChangeRef.current = onSnapshotChange;

  const clearPoll = () => {
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current);
      pollTimerRef.current = null;
    }
  };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      genRef.current += 1;
      clearPoll();
    };
  }, []);

  // 节点对或中继候选变化时递增代际号并重置视图与轮询，杜绝旧路径回包覆盖新卡片或误操作旧任务；
  // 首次挂载时保留 initialResult（支持固定卡片携带已测快照，若仍在运行则自动续接轮询）。
  const contextKey = `${sourceHostId}|${targetHostId}|${relayHostId || ''}|${directFamily || 'auto'}`;
  useEffect(() => {
    if (!prevContextKeyRef.current) {
      prevContextKeyRef.current = contextKey;
      if (initialResult && initialResult.status === 'running' && initialResult.test_id) {
        activeTestIdRef.current = initialResult.test_id;
        schedulePoll(initialResult.test_id, genRef.current, 0);
      }
      return;
    }
    if (prevContextKeyRef.current === contextKey) return;
    prevContextKeyRef.current = contextKey;
    genRef.current += 1;
    clearPoll();
    activeTestIdRef.current = '';
    setResult(null);
    setError('');
    setStarting(false);
    setCancelling(false);
    setPollLost(false);
    setChartOpen(false);
    if (hasRelay) {
      setRouteMode('relay');
    } else {
      setRouteMode('direct');
    }
  }, [contextKey, hasRelay]);

  useEffect(() => {
    onSnapshotChangeRef.current?.({
      routeMode,
      protocol: routeMode === 'relay' ? 'tcp' : protocol,
      durationSec,
      targetMbps,
      result,
    });
  }, [routeMode, protocol, durationSec, targetMbps, result]);

  // 中继模式自动切回 TCP（UDP 仅支持直连）
  useEffect(() => {
    if (routeMode === 'relay' && protocol === 'udp') {
      setProtocol('tcp');
    }
  }, [routeMode, protocol]);

  const running = Boolean(result && result.status === 'running');

  const schedulePoll = (testId: string, gen: number, failStreak = 0) => {
    clearPoll();
    const delayMs = failStreak > 0 ? 1500 : 1000;
    pollTimerRef.current = window.setTimeout(async () => {
      if (!mountedRef.current || genRef.current !== gen || activeTestIdRef.current !== testId) return;
      try {
        const snap = await apiFetch<BandwidthTestResult>(
          `/api/v1/network/bandwidth/${encodeURIComponent(testId)}`
        );
        if (!mountedRef.current || genRef.current !== gen || activeTestIdRef.current !== testId) return;
        setPollLost(false);
        setResult(snap);
        if (snap.status === 'running') {
          schedulePoll(testId, gen, 0);
        } else {
          setCancelling(false);
          if (snap.status === 'failed' && snap.error) {
            setError(snap.error);
          }
        }
      } catch (e: any) {
        if (!mountedRef.current || genRef.current !== gen || activeTestIdRef.current !== testId) return;
        if (failStreak < 2) {
          schedulePoll(testId, gen, failStreak + 1);
          return;
        }
        // 仅标记前端进度连接中断，不伪造服务端终态、不隐藏停止按钮，方便用户重试查询或安全中止后台测速
        setPollLost(true);
        setError(e?.message || '进度连接中断，测速可能仍在后台运行');
        setCancelling(false);
      }
    }, delayMs);
  };

  const handleStart = async () => {
    if (starting || running) return;
    if (routeMode === 'direct' && !directAvailable) {
      setError('两端均未开启入站，无法直连测速');
      return;
    }
    const gen = genRef.current;
    clearPoll();
    setError('');
    setPollLost(false);
    setStarting(true);
    setCancelling(false);
    try {
      const effectiveProto = routeMode === 'relay' ? 'tcp' : protocol;
      const body: Record<string, any> = {
        source_host_id: sourceHostId,
        target_host_id: targetHostId,
        protocol: effectiveProto,
        route_mode: routeMode,
        duration_sec: durationSec,
      };
      if (effectiveProto === 'udp') {
        body.target_mbps = targetMbps;
      }
      if (routeMode === 'relay' && relayHostId) {
        body.relay_host_id = relayHostId;
        body.segment_a_family = segmentAFamily;
        body.segment_b_family = segmentBFamily;
      }
      if (routeMode === 'direct' && directFamily && directFamily !== 'auto') {
        body.direct_family = directFamily;
      }
      const started = await apiFetch<BandwidthTestResult>('/api/v1/network/bandwidth/start', {
        method: 'POST',
        body: JSON.stringify(body),
      });
      if (!mountedRef.current || genRef.current !== gen) return;
      activeTestIdRef.current = started.test_id;
      setResult(started);
      if (started.status === 'running') {
        schedulePoll(started.test_id, gen, 0);
      }
    } catch (e: any) {
      if (!mountedRef.current || genRef.current !== gen) return;
      setError(e?.message || '启动带宽测速失败');
    } finally {
      if (mountedRef.current && genRef.current === gen) {
        setStarting(false);
      }
    }
  };

  const handleCancel = async () => {
    const gen = genRef.current;
    const tid = result?.test_id || activeTestIdRef.current;
    if (!tid || cancelling) return;
    setCancelling(true);
    try {
      const snap = await apiFetch<BandwidthTestResult>(
        `/api/v1/network/bandwidth/${encodeURIComponent(tid)}/cancel`,
        { method: 'POST' }
      );
      if (!mountedRef.current || genRef.current !== gen || activeTestIdRef.current !== tid) return;
      setResult(snap);
      if (snap.status === 'running') {
        schedulePoll(tid, gen, 0);
      } else {
        clearPoll();
        setCancelling(false);
      }
    } catch (e: any) {
      if (!mountedRef.current || genRef.current !== gen || activeTestIdRef.current !== tid) return;
      setError(e?.message || '取消测速失败');
      setCancelling(false);
    }
  };

  const chartData = useMemo(() => buildBandwidthChartData(result), [result]);
  const hasIntervals = chartData.seconds.length > 0;

  const chartOption = useMemo(() => {
    if (!hasIntervals) return null;
    const isUDP = result?.protocol === 'udp';
    const fwdLabel = `去程 ${shortHostLabel(sourceHostName)} → ${shortHostLabel(targetHostName)}`;
    const revLabel = `回程 ${shortHostLabel(targetHostName)} → ${shortHostLabel(sourceHostName)}`;
    return {
      backgroundColor: 'transparent',
      tooltip: {
        trigger: 'axis',
        backgroundColor: '#0f172a',
        borderColor: 'rgba(148,163,184,0.25)',
        textStyle: { color: '#e2e8f0', fontSize: 12 },
        formatter: (params: any[]) => {
          if (!Array.isArray(params) || params.length === 0) return '';
          const secLabel = params[0].axisValue;
          const secNum = parseInt(String(secLabel), 10);
          const hasValidSec = Number.isFinite(secNum);
          const lines = [
            `<div style="font-weight:600;margin-bottom:4px">${hasValidSec ? `第 ${secNum} 秒` : String(secLabel ?? '—')}</div>`,
          ];
          for (const p of params) {
            if (p.value === null || p.value === undefined) continue;
            const map = p.seriesIndex === 0 ? chartData.forwardIntervals : chartData.reverseIntervals;
            const pt = hasValidSec ? map.get(secNum) : undefined;
            let extra = '';
            if (pt) {
              if (isUDP && typeof pt.loss_pct === 'number') {
                extra = ` · PLR ${pt.loss_pct.toFixed(1)}%`;
              } else if (!isUDP && typeof pt.retransmits === 'number') {
                extra = ` · Retr ${pt.retransmits}`;
              }
            }
            lines.push(
              `<div style="display:flex;align-items:center;gap:6px;line-height:1.6">` +
                `<span style="display:inline-block;width:8px;height:8px;border-radius:99px;background:${p.color}"></span>` +
                `<span>${escapeHtml(String(p.seriesName || ''))}：<b>${fmtMbps(Number(p.value))}</b>${extra}</span>` +
                `</div>`
            );
          }
          return lines.join('');
        },
      },
      legend: {
        top: 0,
        right: 36,
        icon: 'roundRect',
        itemWidth: 10,
        itemHeight: 3,
        textStyle: { color: '#94a3b8', fontSize: 11 },
      },
      grid: { left: 54, right: 16, top: 30, bottom: 24 },
      xAxis: {
        type: 'category',
        data: chartData.seconds,
        boundaryGap: false,
        axisLine: { lineStyle: { color: 'rgba(148,163,184,0.25)' } },
        axisLabel: { color: '#94a3b8', fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        name: 'Mbps',
        nameTextStyle: { color: '#94a3b8', fontSize: 10, padding: [0, 0, 0, -20] },
        splitLine: { lineStyle: { color: 'rgba(148,163,184,0.12)' } },
        axisLabel: { color: '#94a3b8', fontSize: 11 },
      },
      series: [
        {
          name: fwdLabel,
          type: 'line',
          smooth: 0.25,
          showSymbol: chartData.seconds.length <= 15,
          symbolSize: 5,
          lineStyle: { width: 2, color: '#38bdf8' },
          itemStyle: { color: '#38bdf8' },
          areaStyle: {
            color: {
              type: 'linear',
              x: 0,
              y: 0,
              x2: 0,
              y2: 1,
              colorStops: [
                { offset: 0, color: 'rgba(56,189,248,0.20)' },
                { offset: 1, color: 'rgba(56,189,248,0.01)' },
              ],
            },
          },
          data: chartData.forwardSeries,
        },
        {
          name: revLabel,
          type: 'line',
          smooth: 0.25,
          showSymbol: chartData.seconds.length <= 15,
          symbolSize: 5,
          lineStyle: { width: 2, color: '#34d399' },
          itemStyle: { color: '#34d399' },
          areaStyle: {
            color: {
              type: 'linear',
              x: 0,
              y: 0,
              x2: 0,
              y2: 1,
              colorStops: [
                { offset: 0, color: 'rgba(52,211,153,0.18)' },
                { offset: 1, color: 'rgba(52,211,153,0.01)' },
              ],
            },
          },
          data: chartData.reverseSeries,
        },
      ],
    };
  }, [chartData, hasIntervals, result?.protocol, sourceHostName, targetHostName]);

  // 计算实时进度百分比（双向共 2 * duration_sec）
  const progressInfo = useMemo(() => {
    if (!result || result.status !== 'running') return null;
    const dur = result.duration_sec || durationSec;
    const total = dur * 2;
    const curSec = Math.min(dur, result.current_second || 0);
    const done = result.current_phase === 'reverse' ? dur + curSec : curSec;
    const pct = Math.min(99, Math.max(4, Math.round((done / total) * 100)));
    const phaseText =
      result.current_phase === 'reverse'
        ? `回程 ${shortHostLabel(targetHostName)} → ${shortHostLabel(sourceHostName)}`
        : `去程 ${shortHostLabel(sourceHostName)} → ${shortHostLabel(targetHostName)}`;
    return { pct, phaseText, curSec, dur };
  }, [result, durationSec, sourceHostName, targetHostName]);

  // ---------------------------------------------------------------------------
  // 拓扑舞台视图模型：有结果时以结果为准，否则预览当前参数配置
  // ---------------------------------------------------------------------------
  const isRelayView = result ? result.route_mode === 'relay' : routeMode === 'relay' && hasRelay;
  const viewProto: 'tcp' | 'udp' = result ? result.protocol : routeMode === 'relay' ? 'tcp' : protocol;
  const srcName = result?.source_host_name || sourceHostName;
  const dstName = result?.target_host_name || targetHostName;
  const relayName = result?.relay_host_name || relayHostName || '';
  const relayCode = result?.relay_iata || relayIATA || '';
  // 直连锁定协议族：有结果时以结果实际协议族为准，否则展示外层同步的 directFamily
  const lockedFamilyLabel = routeMode === 'direct' ? fmtFamily(directFamily) : '';
  const viewFamilyLabel = result
    ? result.route_mode === 'direct'
      ? fmtFamily(result.direct_family) || lockedFamilyLabel
      : ''
    : lockedFamilyLabel;

  const railStateOf = (dir: BandwidthDirectionResult | undefined, isForward: boolean): RailState => {
    if (!result) return 'idle';
    const st = dir?.status;
    if (st === 'completed') return 'done';
    if (st === 'failed') return 'failed';
    if (result.status === 'running') {
      const phase = result.current_phase || 'forward';
      const mine = isForward ? phase === 'forward' : phase === 'reverse';
      return mine ? 'active' : 'pending';
    }
    if (st === 'cancelled' || result.status === 'cancelled') return 'cancelled';
    if (result.status === 'failed') return 'failed';
    return 'pending';
  };
  const fwdState = railStateOf(result?.forward, true);
  const revState = railStateOf(result?.reverse, false);
  const maxRate = Math.max(result?.forward?.avg_mbps || 0, result?.reverse?.avg_mbps || 0);
  const fwdStrength = strengthOf(result?.forward?.avg_mbps, maxRate);
  const revStrength = strengthOf(result?.reverse?.avg_mbps, maxRate);

  const reduceMotion = useMemo(
    () =>
      typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-reduced-motion: reduce)').matches,
    []
  );

  const stageBg = compact ? 'var(--hm-surface)' : 'var(--hm-surface-2)';
  const chipBg = compact ? 'var(--hm-surface-2)' : 'var(--hm-surface)';
  const orbSize = compact ? 40 : 46;
  const hubSize = compact ? 28 : 30;
  const railRowH = isRelayView ? 74 : compact ? 50 : 54;

  // 监听卡片容器实际宽度：<420px 切上下端点布局与折叠测速参数，避免窄屏挤断中继弧线与文字
  useLayoutEffect(() => {
    const el = cardRef.current;
    if (!el) return;
    const syncW = () => {
      const w = Math.round(el.clientWidth);
      if (w > 0) setCardWidth((prev) => (prev === w ? prev : w));
    };
    syncW();
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', syncW);
      return () => window.removeEventListener('resize', syncW);
    }
    const ro = new ResizeObserver(syncW);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const isNarrow = cardWidth > 0 ? cardWidth < 420 : isMobile;

  // 舞台几何测量（基于 offset* 布局值，不受弹窗缩放动画 transform 影响）
  const gridRef = useRef<HTMLDivElement | null>(null);
  const srcOrbRef = useRef<HTMLDivElement | null>(null);
  const dstOrbRef = useRef<HTMLDivElement | null>(null);
  const [geo, setGeo] = useState<StageGeo | null>(null);

  const measureStage = useCallback(() => {
    const g = gridRef.current;
    const a = srcOrbRef.current;
    const b = dstOrbRef.current;
    if (!g || !a || !b) return;
    const next: StageGeo = {
      W: g.clientWidth,
      H: g.clientHeight,
      x0: Math.round(a.offsetLeft + a.offsetWidth - 4),
      x1: Math.round(b.offsetLeft + 4),
      cy: Math.round(a.offsetTop + a.offsetHeight / 2),
    };
    setGeo((prev) =>
      prev &&
      prev.W === next.W &&
      prev.H === next.H &&
      prev.x0 === next.x0 &&
      prev.x1 === next.x1 &&
      prev.cy === next.cy
        ? prev
        : next
    );
  }, []);

  useLayoutEffect(() => {
    if (isNarrow) return;
    const g = gridRef.current;
    if (!g) return;
    measureStage();
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', measureStage);
      return () => window.removeEventListener('resize', measureStage);
    }
    const ro = new ResizeObserver(() => measureStage());
    ro.observe(g);
    return () => ro.disconnect();
  }, [measureStage, isNarrow]);

  useLayoutEffect(() => {
    if (!isNarrow) measureStage();
  }, [measureStage, result, isRelayView, compact, viewProto, isNarrow]);

  const railSegs = useMemo(() => {
    if (!geo) return null;
    const { x0, x1, cy } = geo;
    const span = x1 - x0;
    if (span < 36) return null;
    const off = 5;
    if (!isRelayView) {
      const depth = Math.max(14, Math.min(26, span * 0.12));
      return {
        fwd: [arcSeg(x0, x1, cy - off, -depth)],
        rev: [arcSeg(x1, x0, cy + off, depth)],
      };
    }
    const mid = (x0 + x1) / 2;
    const hl = mid - hubSize / 2 - 3;
    const hr = mid + hubSize / 2 + 3;
    const depth = Math.max(10, Math.min(22, (hl - x0) * 0.16));
    if (hl - x0 < 18 || x1 - hr < 18) return null;
    return {
      fwd: [arcSeg(x0, hl, cy - off, -depth), arcSeg(hr, x1, cy - off, -depth)],
      rev: [arcSeg(x1, hr, cy + off, depth), arcSeg(hl, x0, cy + off, depth)],
    };
  }, [geo, isRelayView, hubSize]);

  const renderRail = (segs: RailSeg[], isForward: boolean, state: RailState, strength: number) => {
    const color = isForward ? 'var(--bw-fwd)' : 'var(--bw-rev)';
    const key = isForward ? 'fwd' : 'rev';
    return segs.map((s, i) => {
      const d = segPath(s);
      const ar = arrowPath(s, 5.5);
      if (state === 'active') {
        const len = Math.hypot(s.xb - s.xa, s.yb - s.ya);
        const dur = Math.max(1.0, Math.min(2.6, len / 170));
        return (
          <g key={`${key}-${i}-active`}>
            <path d={d} fill="none" strokeWidth={6} strokeLinecap="round" opacity={0.1} style={{ stroke: color }} />
            <path d={d} fill="none" strokeWidth={1.6} strokeLinecap="round" opacity={0.28} style={{ stroke: color }} />
            <path
              d={d}
              className="hm-bw-flow"
              fill="none"
              strokeWidth={2.2}
              strokeLinecap="round"
              strokeDasharray="8 8"
              style={{ stroke: color }}
            />
            <path
              d={ar}
              fill="none"
              strokeWidth={1.8}
              strokeLinecap="round"
              strokeLinejoin="round"
              style={{ stroke: color }}
            />
            {!reduceMotion &&
              [0, 0.5].map((k) => (
                <g key={k}>
                  <circle r={4.6} opacity={0.22} style={{ fill: color }} />
                  <circle r={2.2} style={{ fill: color }} />
                  <animateMotion
                    dur={`${dur.toFixed(2)}s`}
                    begin={k > 0 ? `-${(dur * k).toFixed(2)}s` : '0s'}
                    repeatCount="indefinite"
                    path={d}
                  />
                </g>
              ))}
          </g>
        );
      }
      if (state === 'done') {
        const w = 1.5 + 1.6 * strength;
        const glow = 0.08 + 0.2 * strength;
        return (
          <g key={`${key}-${i}-done`}>
            <path d={d} fill="none" strokeWidth={w + 5} strokeLinecap="round" opacity={glow} style={{ stroke: color }} />
            <path d={d} fill="none" strokeWidth={w} strokeLinecap="round" style={{ stroke: color }} />
            <path
              d={ar}
              fill="none"
              strokeWidth={1.8}
              strokeLinecap="round"
              strokeLinejoin="round"
              style={{ stroke: color }}
            />
          </g>
        );
      }
      const failed = state === 'failed';
      const dash = failed ? '3 5' : state === 'cancelled' ? '5 4' : '2 5';
      const op = failed ? 0.75 : state === 'cancelled' ? 0.55 : state === 'idle' ? 0.55 : 0.35;
      const stroke = failed ? 'var(--bw-fail)' : color;
      return (
        <g key={`${key}-${i}-${state}`} opacity={op}>
          <path
            d={d}
            fill="none"
            strokeWidth={1.5}
            strokeLinecap="round"
            strokeDasharray={dash}
            style={{ stroke }}
          />
          <path
            d={ar}
            fill="none"
            strokeWidth={1.6}
            strokeLinecap="round"
            strokeLinejoin="round"
            style={{ stroke }}
          />
        </g>
      );
    });
  };

  const renderChip = (label: string, value: React.ReactNode, valueCls = 'text-[var(--hm-text)]', title?: string) => (
    <span
      key={label}
      title={title}
      className="inline-flex items-center gap-1 h-[20px] px-2 rounded-full border text-[10px] leading-none whitespace-nowrap tabular-nums"
      style={{ background: chipBg, borderColor: 'var(--hm-border)' }}
    >
      <span className="text-[var(--hm-muted)]">{label}</span>
      <span className={`font-mono font-medium ${valueCls}`}>{value}</span>
    </span>
  );

  const renderReadout = (dir: BandwidthDirectionResult | undefined, isForward: boolean, state: RailState) => {
    const isUDP = viewProto === 'udp';
    const segs = dir?.segments || [];
    const hasRate = Boolean(dir && (dir.avg_mbps > 0 || dir.status === 'completed'));
    const rateText = hasRate && dir ? fmtMbps(dir.avg_mbps) : '—';
    const sp = rateText.lastIndexOf(' ');
    const num = sp > 0 ? rateText.slice(0, sp) : rateText;
    const unit = sp > 0 ? rateText.slice(sp + 1) : '';
    const toneVar = isForward ? 'var(--bw-fwd)' : 'var(--bw-rev)';
    const rateCls = isForward
      ? 'text-hm-accent'
      : 'text-hm-ok';
    const trafficText = dir && dir.bytes > 0 ? fmtTrafficBytes(dir.bytes) : '—';

    let badge: React.ReactNode = null;
    if (state === 'active') {
      badge = (
        <StatusPill tone={isForward ? 'info' : 'ok'} className="!px-2 !py-0 h-[19px] !text-[10px] self-center">
          <Activity className="w-2.5 h-2.5 animate-pulse shrink-0" />
          测速中{progressInfo ? ` ${progressInfo.curSec}/${progressInfo.dur}s` : ''}
        </StatusPill>
      );
    } else if (state === 'pending' && result?.status === 'running') {
      badge = (
        <StatusPill tone="neutral" className="!px-2 !py-0 h-[19px] !text-[10px] self-center">
          等待中
        </StatusPill>
      );
    } else if (state === 'failed') {
      badge = (
        <StatusPill
          tone="error"
          title={dir?.error || result?.error || ''}
          className="!px-2 !py-0 h-[19px] !text-[10px] self-center"
        >
          失败
        </StatusPill>
      );
    } else if (dir?.budget_reached) {
      badge = (
        <StatusPill tone="warn" className="!px-2 !py-0 h-[19px] !text-[10px] self-center">
          已达上限
        </StatusPill>
      );
    }

    const rateRow = (
      <div data-num-anim="metric" className="flex flex-wrap items-baseline justify-center gap-x-2 gap-y-1 tabular-nums">
        <span className="inline-flex items-center gap-1.5 text-[10.5px] font-semibold self-center whitespace-nowrap">
          <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ background: toneVar }} />
          <span style={{ color: toneVar }}>{isForward ? '去程' : '回程'}</span>
          <span className="font-mono font-medium text-[var(--hm-muted)]">{isForward ? 'A→B' : 'B→A'}</span>
        </span>
        <span
          className={`inline-flex items-baseline gap-0.5 whitespace-nowrap tabular-nums ${rateCls} ${hasRate ? '' : 'opacity-40'}`}
          title={isUDP ? '有效吞吐（接收端实收）' : '平均速率'}
        >
          {isUDP && hasRate && <span className="text-[10px] font-medium text-[var(--hm-muted)] mr-0.5">有效</span>}
          <span className={`${compact ? 'text-lg' : 'text-xl'} font-bold tracking-tight leading-none tabular-nums`}>
            {num}
          </span>
          {unit && <span className="text-[11px] font-semibold opacity-80">{unit}</span>}
        </span>
        {dir && dir.peak_mbps > 0 && (
          <span className="text-[10.5px] font-mono text-[var(--hm-muted)] whitespace-nowrap tabular-nums">
            峰值 {fmtMbps(dir.peak_mbps)}
          </span>
        )}
        {badge}
      </div>
    );

    let chips: React.ReactNode[];
    if (isUDP) {
      const loss = dir?.loss_pct;
      const lossCls =
        typeof loss === 'number'
          ? loss > 2
            ? 'text-hm-error'
            : loss > 0.2
              ? 'text-hm-warn'
              : 'text-hm-ok'
          : 'text-[var(--hm-text)]';
      chips = [
        renderChip('实发', dir && dir.send_mbps ? fmtMbps(dir.send_mbps) : '—'),
        renderChip('PLR', typeof loss === 'number' && Number.isFinite(loss) ? `${loss.toFixed(2)}%` : '—', lossCls),
        renderChip('乱序', typeof dir?.out_of_order === 'number' ? String(dir.out_of_order) : '—'),
        renderChip('抖动', typeof dir?.jitter_ms === 'number' ? `${dir.jitter_ms.toFixed(2)} ms` : '—'),
        renderChip('流量', trafficText),
      ];
    } else if (isRelayView) {
      const labels = isForward ? ['A→R', 'R→B'] : ['B→R', 'R→A'];
      chips = [0, 1].map((idx) => {
        const seg = segs[idx];
        const retr = seg?.retransmits;
        return (
          <span
            key={labels[idx]}
            title={
              seg
                ? `${seg.from_host_name || ''} → ${seg.to_host_name || ''}${seg.family ? ` · ${seg.family.toUpperCase()}` : ''}`
                : undefined
            }
            className="inline-flex items-center gap-1 h-[20px] px-2 rounded-full border text-[10px] leading-none whitespace-nowrap tabular-nums"
            style={{ background: chipBg, borderColor: 'var(--hm-border)' }}
          >
            <span className="font-mono font-semibold text-hm-warn">{labels[idx]}</span>
            <span className="font-mono font-medium text-[var(--hm-text)]">{formatCCAlgo(seg?.cc_algo)}</span>
            <span className="text-[var(--hm-muted)]">· Retr</span>
            <span
              className={`font-mono font-medium ${
                typeof retr === 'number' && retr > 50
                  ? 'text-hm-warn'
                  : 'text-[var(--hm-text)]'
              }`}
            >
              {formatRetrans(retr)}
            </span>
          </span>
        );
      });
      chips.push(renderChip('流量', trafficText));
    } else {
      const retr = dir?.retransmits;
      chips = [
        renderChip('流控', formatCCAlgo(dir?.cc_algo)),
        renderChip(
          'Retr',
          formatRetrans(retr),
          typeof retr === 'number' && retr > 50
            ? 'text-hm-warn'
            : 'text-[var(--hm-text)]'
        ),
        renderChip('流量', trafficText),
      ];
    }
    const chipRow = <div className="flex flex-wrap items-center justify-center gap-1">{chips}</div>;

    return (
      <div className="hm-card-subtle !rounded-[12px] px-2.5 py-2 flex flex-col items-center gap-1.5 min-w-0 w-full tabular-nums">
        {isForward ? (
          <>
            {chipRow}
            {rateRow}
          </>
        ) : (
          <>
            {rateRow}
            {chipRow}
          </>
        )}
      </div>
    );
  };

  const renderOrb = (isSrc: boolean) => {
    const name = isSrc ? srcName : dstName;
    const { flag } = splitFlag(name || '');
    const tone = isSrc ? 'var(--bw-src)' : 'var(--bw-dst)';
    const sending = (isSrc && fwdState === 'active') || (!isSrc && revState === 'active');
    const receiving = (isSrc && revState === 'active') || (!isSrc && fwdState === 'active');
    const inner = Math.round(orbSize * 0.58);
    return (
      <div
        ref={isSrc ? srcOrbRef : dstOrbRef}
        className={`${isSrc ? 'col-start-1' : 'col-start-3'} row-start-2 self-center justify-self-center relative shrink-0`}
        style={{ width: orbSize, height: orbSize }}
        title={name}
      >
        {/* 外圈柔和光晕（呼吸） */}
        <span
          className="absolute -inset-1.5 rounded-full pointer-events-none"
          style={{ opacity: sending || receiving ? 0.55 : 0.32 }}
        >
          <span
            className="block w-full h-full rounded-full hm-bw-breath"
            style={{ background: `radial-gradient(circle, ${tone} 0%, transparent 68%)` }}
          />
        </span>
        {/* 发送端脉冲波纹 */}
        {sending && (
          <span
            className="absolute inset-[3px] rounded-full border-2 hm-bw-ping pointer-events-none"
            style={{ borderColor: tone }}
          />
        )}
        {/* 轨道环 */}
        <span
          className="absolute inset-[3px] rounded-full border pointer-events-none"
          style={{ borderColor: tone, opacity: 0.5 }}
        />
        {/* 中心节点徽章 */}
        <span
          className="absolute rounded-full border flex items-center justify-center overflow-hidden"
          style={{
            width: inner,
            height: inner,
            left: (orbSize - inner) / 2,
            top: (orbSize - inner) / 2,
            background: stageBg,
            borderColor: 'var(--hm-border)',
            boxShadow: `0 0 0 1px ${stageBg}`,
          }}
        >
          {flag ? (
            <span className={`${compact ? 'text-[14px]' : 'text-[16px]'} leading-none select-none`}>{flag}</span>
          ) : (
            <Server className="w-3.5 h-3.5" style={{ color: tone }} />
          )}
        </span>
        {/* 端点字母角标 A / B */}
        <span
          className="absolute -top-0.5 -right-0.5 w-4 h-4 rounded-full flex items-center justify-center text-[9px] font-bold leading-none font-mono"
          style={{ background: tone, color: '#ffffff', boxShadow: `0 0 0 2px ${stageBg}` }}
        >
          {isSrc ? 'A' : 'B'}
        </span>
      </div>
    );
  };

  const renderNodeLabel = (isSrc: boolean) => {
    const name = isSrc ? srcName : dstName;
    const { label } = splitFlag(name || '');
    return (
      <div
        className={`${isSrc ? 'col-start-1' : 'col-start-3'} row-start-3 self-start min-w-0 w-full pt-1.5 text-center`}
      >
        <div className="truncate text-[11px] font-medium text-[var(--hm-text)] leading-tight" title={name}>
          {label}
        </div>
      </div>
    );
  };

  const renderRole = (isSrc: boolean) => (
    <div
      className={`${isSrc ? 'col-start-1' : 'col-start-3'} row-start-1 self-end justify-self-center pb-1.5 text-[9.5px] font-bold font-mono tracking-[0.16em] leading-none`}
      style={{ color: isSrc ? 'var(--bw-src)' : 'var(--bw-dst)' }}
    >
      {isSrc ? 'SRC' : 'DST'}
    </div>
  );

  const relayActive = isRelayView && (fwdState === 'active' || revState === 'active');
  const sideCol = `clamp(3.75rem, 20%, ${compact ? '5.5rem' : '7rem'})`;

  const canStart = !starting && (routeMode !== 'direct' || directAvailable);
  const startLabel = starting
    ? '启动中...'
    : lockedFamilyLabel
      ? `开始测速 · ${lockedFamilyLabel}`
      : '开始测速';

  const startFnRef = useRef(handleStart);
  const cancelFnRef = useRef(handleCancel);
  startFnRef.current = handleStart;
  cancelFnRef.current = handleCancel;

  const stableStart = useCallback(() => {
    startFnRef.current();
  }, []);
  const stableCancel = useCallback(() => {
    cancelFnRef.current();
  }, []);

  useEffect(() => {
    if (!onActionControlChange) return;
    onActionControlChange({
      running,
      starting,
      cancelling,
      canStart,
      startLabel,
      start: stableStart,
      cancel: stableCancel,
    });
  }, [onActionControlChange, running, starting, cancelling, canStart, startLabel, stableStart, stableCancel]);

  const narrowRailSegs = useMemo(() => {
    const x0 = 18;
    const x1 = 302;
    const cy = 31;
    const off = 5;
    if (!isRelayView) {
      return {
        fwd: [arcSeg(x0, x1, cy - off, -20)],
        rev: [arcSeg(x1, x0, cy + off, 20)],
      };
    }
    const mid = 160;
    const hl = mid - 18;
    const hr = mid + 18;
    return {
      fwd: [arcSeg(x0, hl, cy - off, -18), arcSeg(hr, x1, cy - off, -18)],
      rev: [arcSeg(x1, hr, cy + off, 18), arcSeg(hl, x0, cy + off, 18)],
    };
  }, [isRelayView]);

  const renderNarrowEndpoint = (isSrc: boolean) => {
    const name = isSrc ? srcName : dstName;
    const { flag, label } = splitFlag(name || '');
    const tone = isSrc ? 'var(--bw-src)' : 'var(--bw-dst)';
    const sending = (isSrc && fwdState === 'active') || (!isSrc && revState === 'active');
    return (
      <div
        className="flex items-center justify-between gap-2 px-3 py-2 rounded-[12px] border"
        style={{ background: chipBg, borderColor: 'var(--hm-border)' }}
      >
        <div className="flex items-center gap-2 min-w-0 flex-1">
          <div className="relative w-7 h-7 shrink-0 flex items-center justify-center">
            {sending && (
              <span
                className="absolute inset-0 rounded-full border-2 hm-bw-ping pointer-events-none"
                style={{ borderColor: tone }}
              />
            )}
            <span
              className="w-7 h-7 rounded-full border flex items-center justify-center"
              style={{ borderColor: tone, background: stageBg }}
            >
              {flag ? (
                <span className="text-sm leading-none select-none">{flag}</span>
              ) : (
                <Server className="w-3.5 h-3.5" style={{ color: tone }} />
              )}
            </span>
          </div>
          <div className="min-w-0 flex-1">
            <div className="text-xs font-semibold text-[var(--hm-text)] break-words leading-snug">
              {label}
            </div>
          </div>
        </div>
        <span
          className="px-1.5 py-0.5 rounded font-mono text-[10px] font-bold tracking-wider shrink-0"
          style={{ color: tone, background: stageBg, border: '1px solid var(--hm-border)' }}
        >
          {isSrc ? 'A · SRC' : 'B · DST'}
        </span>
      </div>
    );
  };

  const paramsSummaryText = [
    hasRelay ? (routeMode === 'relay' ? '中继' : '直连') : null,
    viewProto.toUpperCase(),
    protocol === 'udp' && routeMode === 'direct'
      ? UDP_BITRATE_OPTIONS.find((o) => o.value === String(targetMbps))?.label || `${targetMbps}M`
      : null,
    `${durationSec}s`,
  ]
    .filter(Boolean)
    .join(' · ');

  const showIdentityBar = Boolean(pinned || crossSourceMode);
  const resolvedFamLabel =
    fmtFamily(
      result?.direct_family ||
        result?.forward?.segments?.[0]?.family ||
        (routeMode === 'direct' ? directFamily : '')
    ) ||
    lockedFamilyLabel ||
    '';
  const resultTimeLabel = useMemo(() => {
    const raw = result?.finished_at || result?.started_at;
    if (!raw) return '';
    const d = new Date(raw);
    if (Number.isNaN(d.getTime())) return '';
    return d.toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' });
  }, [result?.finished_at, result?.started_at]);

  const handlePinClick = () => {
    onTogglePin?.({
      routeMode,
      protocol: routeMode === 'relay' ? 'tcp' : protocol,
      durationSec,
      targetMbps,
      result,
    });
  };

  const renderPinButton = () =>
    onTogglePin ? (
      <GlassButton
        size="sm"
        icon={<Pin className={pinned ? 'fill-current' : ''} />}
        onClick={handlePinClick}
        aria-pressed={pinned}
        className={`w-8 !px-0 ${pinned ? 'text-hm-accent' : ''}`}
        title={pinned ? '已临时固定（切源时保留）· 点击取消固定' : '临时固定此测速面板（切换观测源时保留，支持跨源同屏对比）'}
        aria-label={pinned ? `取消固定 ${sourceHostName} 到 ${targetHostName} 测速面板` : `临时固定 ${sourceHostName} 到 ${targetHostName} 测速面板`}
      />
    ) : null;

  const containerCls = `${
    compact ? 'hm-card-subtle p-3.5 space-y-3' : 'hm-card p-3.5 sm:p-5 space-y-3.5 sm:space-y-4'
  } ${pinned ? 'border-hm-accent/45 ring-1 ring-hm-focus/20' : ''}`;

  const renderActionButton = () =>
    running ? (
      <GlassButton
        size="sm"
        material="tinted"
        icon={<Square className="fill-current" />}
        iconPosition="start"
        onClick={handleCancel}
        disabled={cancelling}
        className="bg-hm-danger text-white !px-3.5"
      >
        {cancelling ? '停止中...' : '停止'}
      </GlassButton>
    ) : (
      <GlassButton
        size="sm"
        material="tinted"
        icon={<Play className="fill-current" />}
        iconPosition="start"
        onClick={handleStart}
        disabled={!canStart}
        className="hm-primary !px-3.5"
      >
        {startLabel}
      </GlassButton>
    );

  return (
    <div
      ref={cardRef}
      className={containerCls}
      style={
        showIdentityBar && sourceAccentColor
          ? { borderLeftWidth: 3, borderLeftColor: sourceAccentColor }
          : undefined
      }
    >
      <style>{BW_STAGE_STYLE}</style>

      {/* 固定或跨源对比时自动展示的路径身份区分横条（源专属色点 + 源/中继/目标 + 协议栈 + 测速时间） */}
      {showIdentityBar && (
        <div className="flex flex-wrap items-center justify-between gap-2 pb-2.5 border-b border-[var(--hm-border)] text-xs">
          <div className="flex flex-wrap items-center gap-1.5 min-w-0">
            {sourceAccentColor && (
              <span
                className="inline-flex items-center gap-1 h-5 px-1.5 rounded-md text-[10px] font-semibold leading-none border whitespace-nowrap shrink-0"
                style={{
                  borderColor: `${sourceAccentColor}55`,
                  backgroundColor: `${sourceAccentColor}18`,
                  color: sourceAccentColor,
                }}
              >
                <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: sourceAccentColor }} />
                <span>源{sourceIATA ? ` · ${sourceIATA}` : ''}</span>
              </span>
            )}
            <span className="font-semibold text-[var(--hm-text)] truncate max-w-[180px] sm:max-w-[220px]" title={sourceHostName}>
              {sourceHostName}
            </span>
            <ArrowRight className="w-3 h-3 text-[var(--hm-muted)] shrink-0" />
            {routeMode === 'relay' && relayHostName && (
              <>
                <StatusPill tone="warn" className="!px-2 !py-0 h-5 !text-[10px]">
                  经 {shortHostLabel(relayHostName)}
                </StatusPill>
                <ArrowRight className="w-3 h-3 text-[var(--hm-muted)] shrink-0" />
              </>
            )}
            <span className="font-semibold text-[var(--hm-text)] truncate max-w-[180px] sm:max-w-[220px]" title={targetHostName}>
              {targetHostName}
            </span>
            {targetIATA && (
              <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
                {targetIATA}
              </StatusPill>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-1.5 shrink-0 text-[10.5px] font-mono">
            <StatusPill tone="info" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
              {viewProto.toUpperCase()}
              {resolvedFamLabel ? ` · ${resolvedFamLabel}` : ''}
            </StatusPill>
            <StatusPill tone={routeMode === 'relay' ? 'warn' : 'neutral'} className="!px-2 !py-0 h-5 !text-[10px]">
              {routeMode === 'relay' ? '中继' : '直连'}
            </StatusPill>
            {resultTimeLabel && (
              <span className="text-[var(--hm-muted)] tabular-nums whitespace-nowrap" title="最近一次测速时间">
                {resultTimeLabel}
              </span>
            )}
          </div>
        </div>
      )}

      {/* 头部标题与参数控制区（<420px 收进紧凑「测速参数」展开区；≥420px 维持原有完整参数栏） */}
      {isNarrow ? (
        <div className="space-y-2">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <ArrowDownUp className="w-4 h-4 text-hm-accent shrink-0" />
              <span className="text-sm font-semibold tracking-tight text-[var(--hm-text)] whitespace-nowrap">
                带宽测量
              </span>
              <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10px]">
                {viewProto.toUpperCase()}
              </StatusPill>
              {lockedFamilyLabel && (
                <StatusPill
                  tone="info"
                  className="!px-2 !py-0 h-5 font-mono !text-[10px]"
                  title={`直连锁定 ${lockedFamilyLabel}（与延迟卡片同步）`}
                >
                  {lockedFamilyLabel}
                </StatusPill>
              )}
            </div>
            <div className="flex items-center gap-2 shrink-0">
              {renderPinButton()}
              {!hideInlineAction && renderActionButton()}
            </div>
          </div>

          <button
            type="button"
            onClick={() => setParamsOpen((v) => !v)}
            aria-expanded={paramsOpen}
            className="w-full min-h-[36px] px-3 py-1.5 rounded-[12px] border border-[var(--hm-border)] bg-[var(--hm-surface)] text-xs flex items-center justify-between gap-2 text-[var(--hm-muted)] hover:border-[var(--hm-border-strong)] transition"
          >
            <span className="inline-flex items-center gap-1.5 min-w-0">
              <SlidersHorizontal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
              <span className="text-[var(--hm-text)] font-medium whitespace-nowrap">测速参数</span>
              <span className="font-mono text-[11px] truncate tabular-nums">{paramsSummaryText}</span>
            </span>
            {paramsOpen ? (
              <ChevronUp className="w-3.5 h-3.5 shrink-0" />
            ) : (
              <ChevronDown className="w-3.5 h-3.5 shrink-0" />
            )}
          </button>

          {paramsOpen && (
            <div className="p-3 rounded-[14px] border border-[var(--hm-border)] bg-[var(--hm-surface)] space-y-2.5 text-xs">
              {hasRelay && (
                <div className="space-y-1">
                  <div className="text-[11px] text-[var(--hm-muted)]">路径模式</div>
                  <SegmentedControl
                    fill
                    size="xs"
                    value={routeMode}
                    onChange={(v) => {
                      if (running) return;
                      setRouteMode(v as 'direct' | 'relay');
                      setError('');
                    }}
                    options={[
                      { value: 'direct', label: directAvailable ? '直连' : '直连不可用' },
                      { value: 'relay', label: '中继' },
                    ]}
                  />
                </div>
              )}

              <div className="grid grid-cols-2 gap-2">
                <div className="space-y-1">
                  <div className="text-[11px] text-[var(--hm-muted)]">传输协议</div>
                  <SegmentedControl
                    fill
                    size="xs"
                    value={routeMode === 'relay' ? 'tcp' : protocol}
                    onChange={(v) => {
                      if (running) return;
                      if (v === 'udp' && routeMode === 'relay') return;
                      setProtocol(v as 'tcp' | 'udp');
                      setError('');
                    }}
                    options={
                      routeMode === 'relay'
                        ? [{ value: 'tcp', label: 'TCP' }]
                        : [
                            { value: 'tcp', label: 'TCP' },
                            { value: 'udp', label: 'UDP' },
                          ]
                    }
                  />
                </div>

                <div className="space-y-1">
                  <div className="text-[11px] text-[var(--hm-muted)]">单向时长</div>
                  <SegmentedControl
                    fill
                    size="xs"
                    mono
                    value={String(durationSec)}
                    onChange={(v) => {
                      if (running) return;
                      setDurationSec(Number(v));
                    }}
                    options={DURATION_OPTIONS}
                  />
                </div>
              </div>

              {protocol === 'udp' && routeMode === 'direct' && (
                <div className="space-y-1">
                  <div className="text-[11px] text-[var(--hm-muted)]">UDP 目标码率</div>
                  <SegmentedControl
                    scrollable
                    fill
                    size="xs"
                    mono
                    value={String(targetMbps)}
                    onChange={(v) => {
                      if (running) return;
                      setTargetMbps(Number(v));
                    }}
                    options={UDP_BITRATE_OPTIONS}
                  />
                </div>
              )}
            </div>
          )}
        </div>
      ) : (
        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <div className="flex items-center gap-2 min-w-0">
            <ArrowDownUp className="w-4 h-4 text-hm-accent shrink-0" />
            <span className="text-sm font-semibold tracking-tight text-[var(--hm-text)] whitespace-nowrap">
              带宽测量
            </span>
            <StatusPill tone="neutral" className="!px-2 !py-0 h-5 font-mono !text-[10.5px]">
              {viewProto.toUpperCase()}
            </StatusPill>
            {lockedFamilyLabel && (
              <StatusPill
                tone="info"
                className="!px-2 !py-0 h-5 font-mono !text-[10px]"
                title={`直连锁定 ${lockedFamilyLabel}（与延迟卡片同步）`}
              >
                {lockedFamilyLabel}
              </StatusPill>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {hasRelay && (
              <SegmentedControl
                size="xs"
                value={routeMode}
                onChange={(v) => {
                  if (running) return;
                  setRouteMode(v as 'direct' | 'relay');
                  setError('');
                }}
                options={[
                  {
                    value: 'direct',
                    label: directAvailable ? '直连' : '直连不可用',
                  },
                  { value: 'relay', label: '中继' },
                ]}
              />
            )}

            <SegmentedControl
              size="xs"
              value={routeMode === 'relay' ? 'tcp' : protocol}
              onChange={(v) => {
                if (running) return;
                if (v === 'udp' && routeMode === 'relay') return;
                setProtocol(v as 'tcp' | 'udp');
                setError('');
              }}
              options={
                routeMode === 'relay'
                  ? [{ value: 'tcp', label: 'TCP' }]
                  : [
                      { value: 'tcp', label: 'TCP' },
                      { value: 'udp', label: 'UDP' },
                    ]
              }
            />

            {protocol === 'udp' && routeMode === 'direct' && (
              <SegmentedControl
                size="xs"
                value={String(targetMbps)}
                onChange={(v) => {
                  if (running) return;
                  setTargetMbps(Number(v));
                }}
                options={UDP_BITRATE_OPTIONS}
              />
            )}

            <SegmentedControl
              size="xs"
              value={String(durationSec)}
              onChange={(v) => {
                if (running) return;
                setDurationSec(Number(v));
              }}
              options={DURATION_OPTIONS}
            />

            {renderPinButton()}
            {!hideInlineAction && renderActionButton()}
          </div>
        </div>
      )}

      {/* 错误或轮询中断提示 */}
      {error && (
        <div className="px-3.5 py-2.5 rounded-[14px] bg-hm-negative/12 border border-hm-negative/28 text-hm-error text-xs flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0">
            <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
            <span className="break-all">{error}</span>
          </div>
          {pollLost && running && result?.test_id && (
            <GlassButton
              size="sm"
              onClick={() => {
                setPollLost(false);
                setError('');
                schedulePoll(result.test_id, genRef.current, 0);
              }}
              className="!px-3 text-[11px] text-hm-error"
            >
              重新连接
            </GlassButton>
          )}
        </div>
      )}

      {/* 双节点抽象拓扑舞台：A ⇄ (R) ⇄ B，上轨去程、下轨回程 */}
      <div
        className="hm-bw-stage relative overflow-hidden rounded-[16px] border"
        style={{
          borderColor: 'var(--hm-border)',
          backgroundColor: stageBg,
          backgroundImage: 'radial-gradient(circle, var(--hm-border) 1px, transparent 1.3px)',
          backgroundSize: '14px 14px',
        }}
      >
        {/* 中心色晕 + 边缘暗角，让点阵背景向四周自然淡出 */}
        <div
          className="absolute inset-0 pointer-events-none"
          style={{
            background: `radial-gradient(ellipse 58% 80% at 50% 50%, transparent 30%, ${stageBg} 96%)`,
          }}
        />
        <div
          className="absolute inset-0 pointer-events-none"
          style={{
            opacity: running ? 0.09 : 0.05,
            background: 'radial-gradient(ellipse 45% 60% at 50% 50%, var(--bw-fwd), transparent 72%)',
            transition: 'opacity 400ms ease',
          }}
        />

        {isNarrow ? (
          /* 窄容器（<420px）上下端点布局：端点卡在上下、双轨与中继弧线独占全宽绝不折断 */
          <div className="relative p-3 space-y-2.5">
            {renderNarrowEndpoint(true)}

            <div className="space-y-1.5">
              {renderReadout(result?.forward, true, fwdState)}

              <div className="relative w-full h-[64px] flex items-center justify-center">
                <svg
                  className="w-full h-full overflow-visible"
                  viewBox="0 0 320 62"
                  preserveAspectRatio="none"
                  aria-hidden="true"
                >
                  <circle cx="14" cy="31" r="4" style={{ fill: 'var(--bw-src)' }} />
                  <circle cx="306" cy="31" r="4" style={{ fill: 'var(--bw-dst)' }} />
                  {renderRail(narrowRailSegs.fwd, true, fwdState, fwdStrength)}
                  {renderRail(narrowRailSegs.rev, false, revState, revStrength)}
                </svg>

                {!isRelayView && viewFamilyLabel && (
                  <span
                    className="absolute left-1/2 top-1/2 -translate-x-1/2 -translate-y-1/2 h-4 px-1.5 inline-flex items-center rounded-md border text-[9.5px] font-mono font-semibold leading-none text-sky-400 pointer-events-none"
                    style={{ borderColor: 'var(--hm-border)', background: stageBg }}
                  >
                    {viewFamilyLabel}
                  </span>
                )}

                {isRelayView && (
                  <div className="absolute left-1/2 top-1/2 -translate-x-1/2 -translate-y-1/2 flex flex-col items-center pointer-events-none">
                    <div className="relative w-7 h-7">
                      {relayActive && (
                        <span
                          className="absolute inset-0 rounded-full border hm-bw-ping"
                          style={{ borderColor: 'var(--bw-relay)' }}
                        />
                      )}
                      <span
                        className="absolute inset-0 rounded-full border flex items-center justify-center"
                        style={{ borderColor: 'var(--bw-relay)', background: stageBg }}
                      >
                        <Radio className="w-3.5 h-3.5 text-amber-400" />
                      </span>
                    </div>
                    <span
                      className="mt-0.5 h-4 px-1.5 max-w-[10rem] inline-flex items-center rounded-md border text-[9.5px] font-mono font-semibold text-amber-400 leading-none"
                      style={{ borderColor: 'var(--hm-border)', background: stageBg }}
                      title={relayName ? `中继 ${relayName}` : '中继节点'}
                    >
                      <span className="truncate">{relayCode || shortHostLabel(relayName, 'R')}</span>
                    </span>
                  </div>
                )}
              </div>

              {renderReadout(result?.reverse, false, revState)}
            </div>

            {renderNarrowEndpoint(false)}
          </div>
        ) : (
          <div
            ref={gridRef}
            className={`relative grid gap-x-1.5 sm:gap-x-2 ${compact ? 'px-2 py-2.5' : 'px-3 py-3.5'}`}
            style={{
              gridTemplateColumns: `${sideCol} minmax(0, 1fr) ${sideCol}`,
              gridTemplateRows: `auto ${railRowH}px auto`,
            }}
          >
            {/* 双轨流向矢量层（位于节点之下） */}
            {geo && railSegs && (
              <svg
                className="absolute left-0 top-0 pointer-events-none overflow-visible"
                width={geo.W}
                height={geo.H}
                viewBox={`0 0 ${geo.W} ${geo.H}`}
                aria-hidden="true"
              >
                {renderRail(railSegs.fwd, true, fwdState, fwdStrength)}
                {renderRail(railSegs.rev, false, revState, revStrength)}
              </svg>
            )}

            {renderRole(true)}
            {renderRole(false)}

            {/* 去程读数（贴近上轨） */}
            <div className="col-start-2 row-start-1 self-end min-w-0 pb-2">
              {renderReadout(result?.forward, true, fwdState)}
            </div>

            {renderOrb(true)}
            {renderOrb(false)}

            {/* 回程读数（贴近下轨） */}
            <div className="col-start-2 row-start-3 self-start min-w-0 pt-2">
              {renderReadout(result?.reverse, false, revState)}
            </div>

            {renderNodeLabel(true)}
            {renderNodeLabel(false)}

            {/* 直连协议族链路标签（位于双轨之间的中轴） */}
            {!isRelayView && geo && railSegs && viewFamilyLabel && (
              <div
                className="absolute pointer-events-none"
                style={{ left: (geo.x0 + geo.x1) / 2, top: geo.cy, transform: 'translate(-50%, -50%)' }}
              >
                <span
                  className="h-4 px-1.5 inline-flex items-center rounded-md border text-[9.5px] font-mono font-semibold leading-none text-sky-400"
                  style={{ borderColor: 'var(--hm-border)', background: stageBg }}
                  title={`直连 ${viewFamilyLabel}`}
                >
                  {viewFamilyLabel}
                </span>
              </div>
            )}

            {/* 中继枢纽 */}
            {isRelayView && geo && railSegs && (
              <div
                className="absolute flex flex-col items-center pointer-events-none"
                style={{
                  left: (geo.x0 + geo.x1) / 2,
                  top: geo.cy - hubSize / 2,
                  transform: 'translateX(-50%)',
                }}
              >
                <div className="relative" style={{ width: hubSize, height: hubSize }}>
                  <span className="absolute -inset-2 rounded-full" style={{ opacity: relayActive ? 0.45 : 0.28 }}>
                    <span
                      className="block w-full h-full rounded-full hm-bw-breath"
                      style={{ background: 'radial-gradient(circle, var(--bw-relay) 0%, transparent 68%)' }}
                    />
                  </span>
                  {relayActive && (
                    <span
                      className="absolute inset-0 rounded-full border hm-bw-ping"
                      style={{ borderColor: 'var(--bw-relay)' }}
                    />
                  )}
                  <span
                    className="absolute inset-0 rounded-full border flex items-center justify-center"
                    style={{ borderColor: 'var(--bw-relay)', background: stageBg }}
                  >
                    <Radio className="w-3.5 h-3.5 text-amber-400" />
                  </span>
                </div>
                <span
                  className="mt-1 h-4 px-1.5 max-w-[7rem] inline-flex items-center rounded-md border text-[9.5px] font-mono font-semibold text-amber-400 leading-none"
                  style={{ borderColor: 'var(--hm-border)', background: stageBg }}
                  title={relayName ? `中继 ${relayName}` : '中继节点'}
                >
                  <span className="truncate">{relayCode || shortHostLabel(relayName, 'R')}</span>
                </span>
              </div>
            )}
          </div>
        )}

        {/* 底部总进度细线（去程 → 回程渐变） */}
        {progressInfo && (
          <div
            className="absolute left-0 right-0 bottom-0 h-[2px] pointer-events-none"
            style={{ background: 'var(--hm-border)' }}
            title={progressInfo.phaseText}
          >
            <div
              className="h-full transition-all duration-300"
              style={{
                width: `${progressInfo.pct}%`,
                background: 'linear-gradient(90deg, var(--bw-fwd), var(--bw-rev))',
              }}
            />
          </div>
        )}
      </div>

      {/* 汇总信息栏 */}
      {result && (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-[var(--hm-muted)] tabular-nums">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono">
              <span>
                双向总流量{' '}
                <span className="font-medium text-[var(--hm-text)]">{fmtTrafficBytes(result.total_bytes)}</span>
              </span>
              {result.route_mode === 'relay' && (result.relay_bytes || 0) > 0 && (
                <span>
                  中继转发{' '}
                  <span className="font-medium text-[var(--hm-text)]">{fmtTrafficBytes(result.relay_bytes)}</span>
                </span>
              )}
              {result.route_mode === 'relay' && result.segment_a_family && result.segment_b_family && (
                <StatusPill tone="neutral" className="!px-2 !py-0 h-[19px] font-mono !text-[10px]">
                  A→R {result.segment_a_family.toUpperCase()} · R→B {result.segment_b_family.toUpperCase()}
                </StatusPill>
              )}
              {result.protocol === 'udp' && <span>已认证 · 未加密</span>}
              {result.status === 'cancelled' && (
                <StatusPill tone="warn" className="!px-2 !py-0 h-[19px] !text-[10px]">
                  已取消
                </StatusPill>
              )}
            </div>

            {hasIntervals && (
              <GlassButton
                size="sm"
                icon={chartOpen ? <ChevronUp /> : <ChevronDown />}
                iconPosition="start"
                onClick={() => setChartOpen((v) => !v)}
                className="!px-3 text-xs"
              >
                {chartOpen ? '收起速率图表' : '展开速率图表'}
              </GlassButton>
            )}
          </div>

          {chartOpen && chartOption && (
            <div className="pt-1">
              <EChart
                option={chartOption}
                height={compact ? 190 : 220}
                allowFullscreen
                fullscreenTitle="双向带宽速率曲线"
              />
            </div>
          )}
        </div>
      )}
    </div>
  );
};
