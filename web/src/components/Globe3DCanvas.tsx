import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { GlobePlaybackButton } from './GlobePlaybackButton';
import { RotateCcw } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import {
  type CameraBasis,
  type GlobeAvoidRect,
  type GlobeCamera,
  type GlobeContinentRegionKey,
  constrainRegionCamera,
  type GlobeFloatSide,
  type Vec3,
  clampLat,
  estimateNodeAvoidRect,
  calcGlobeBaseRadius,
  fitObservationRoute,
  globeMTRLabelWidth,
  greatCircleAngle,
  isOccludedByGlobe,
  lonLatToVec3,
  makeCameraBasis,
  mergeNodeAndLabelRect,
  normalizeLon,
  placeGlobeFloatingBox,
  planGlobeShowcaseRoute,
  rotateVec3,
  sampleGreatCircleArc,
  shortestLonDelta,
} from '../utils/globeMath';
import {
  type GlobeAtlasData,
  type GlobeLandRing,
  ensureWorldAtlas3DLoaded,
  useWorldAtlas3D,
} from '../utils/worldAtlas3D';
import { useCoarsePointer, useIsMobile, useMediaQuery } from '../hooks/useMediaQuery';
import {
  type ArcFlowParams,
  type GlobeArcFlow,
  computeArcFlowParams,
  computeCameraFlightDurationMs,
  computeCameraFlightZoom,
  easeInOutCubic,
  hash32,
  hashString32,
  resolveCameraLockTarget,
} from '../utils/linkHealth';
import { GlobeLoadingPlaceholder, LoadingPill, TopLoadingBar } from './ui/LoadingState';

export type { GlobeArcFlow };

export interface GlobeCameraLock {
  destination?: { lon: number; lat: number };
  key: string;
  lon: number;
  lat: number;
  zoom?: number;
}

export interface GlobeArcItem {
  id: string;
  from: { lon: number; lat: number };
  to: { lon: number; lat: number };
  color: string;
  width?: number;
  opacity?: number;
  dashed?: boolean;
  /** 连续实线与同色实心流点，中断用静态标记表示。显式 dashed 优先。 */
  continuous?: boolean;
  altitude?: number;
  lateralOffset?: number;
  highlighted?: boolean;
  animated?: boolean;
  /** 可选自定义动画相位偏移 (0~1)，供多段连续路由共用同一流光节奏 */
  phaseOffset?: number;
  /** 可选接力区间 [start, end] ⊆ [0, 1]，用于多跳路径让同一光点依次流经各段大圆弧 */
  segmentRange?: [number, number];
  /** 是否在滑点后方绘制轻柔微尾迹 */
  trail?: boolean;
  /** 可选无向两端节点 ID（用于全球骨干 Mesh 聚焦某地区时点亮其全部相连飞线） */
  endpoints?: [string, string];
  /** 可选实时链路感知动效参数（缺省 100% 沿用旧单光点渲染逻辑） */
  flow?: GlobeArcFlow;
  /** 可选多跳接力链共享相位键（同链多段共享同一相位与丢包/抖动状态） */
  flowGroupId?: string;
  /** 可选整条多跳链累计大圆弧角（弧度），保证多段接力速度与整链长度一致 */
  totalArcAngleRad?: number;
  tooltipHtml?: string;
  data?: unknown;
}

export interface GlobeNodeItem {
  id: string;
  /** 关联的飞线 ID（自动预览聚焦该节点时同步高亮对应飞线） */
  arcId?: string;
  lon: number;
  lat: number;
  label?: string;
  /** 城市有 MTR 记录时，在 IATA 旁显示独立标签。 */
  hasMTR?: boolean;
  labelPosition?: 'right' | 'top' | 'bottom' | 'left';
  /** 标签视觉样式：'source' 紫色胶囊、'gateway' 重点入境口岸实底胶囊、'waypoint' 轻量途经点胶囊、'default' 标准城市胶囊 */
  labelTone?: 'source' | 'gateway' | 'waypoint' | 'default';
  /** 空心圆环样式（用于 traceroute 中间途经跳点） */
  hollow?: boolean;
  /** 中国入境第一跳口岸双同心靶心标记（◉） */
  gateway?: boolean;
  color: string;
  borderColor?: string;
  borderWidth?: number;
  size?: number;
  shape?: 'circle' | 'diamond';
  pulse?: boolean;
  /** 可选自定义脉冲频率（Hz，如 critical/outage 目标节点降速至 0.5Hz） */
  pulseHz?: number;
  /** 可选节点外围健康状态静态环色（critical/outage 红环等；缺省不绘制） */
  statusRingColor?: string;
  highlighted?: boolean;
  priority?: number;
  tooltipHtml?: string;
  data?: unknown;
}

function showsMTRBadge(node: GlobeNodeItem): boolean {
  return Boolean(node.hasMTR && (node.labelTone === 'default' || (!node.labelTone && !node.pulse)));
}

export interface GlobeSelectAnchorRect {
  left: number;
  top: number;
  width: number;
  height: number;
}

export interface GlobeSelectScreenPos {
  x: number;
  y: number;
  boxW: number;
  boxH: number;
  /** 点击节点时若当前已展示同节点的巡航卡或悬停卡，附带其相对容器的矩形以供平滑 FLIP 展开动画 */
  anchorRect?: GlobeSelectAnchorRect;
  /** 节点圆点及其 IATA 小标签胶囊的屏幕禁遮挡包围盒，用于弹出浮窗时零遮挡避让 */
  avoidRect?: GlobeAvoidRect;
}

export interface Globe3DCanvasProps {
  arcs: GlobeArcItem[];
  nodes: GlobeNodeItem[];
  cameraTarget: GlobeCamera;
  cameraResetKey?: string;
  viewRegion?: string;
  insetRegion?: GlobeContinentRegionKey;
  fitOverview?: boolean;
  /** 手动切源视角锁定（key 变化时平滑飞向源中心并退出自转，直到用户主动点击「自转」按钮） */
  cameraLock?: GlobeCameraLock | null;
  /** 用户主动点击右上角「自转」按钮解除锁定时触发 */
  onResumeAutoRotate?: () => void;
  onPauseAutoRotate?: () => void;
  height: number | string;
  light: boolean;
  interactive: boolean;
  compact?: boolean;
  showAutoRotateToggle?: boolean;
  /** 自定义暂停状态下播放按钮的提示与无障碍名称。 */
  resumeTourLabel?: string;
  /** 巡展时轮流聚焦节点，关闭时播放按钮仅控制自转。 */
  autoTour?: boolean;
  /** 允许未手动播放时随视图自动开始巡展。 */
  autoPlayTour?: boolean;
  /** 自动动态预览状态变化回调（用于调用方在「全球骨干预览」与「标准源→目标」间无缝切换） */
  onAutoPreviewChange?: (active: boolean) => void;
  /** 左下角自动预览徽章文案（默认「全球骨干」） */
  previewBadgeLabel?: string;
  /** 当前展示/聚焦节点变化回调（优先悬停节点，其次自动巡展展开节点） */
  onFocusNodeChange?: (node: GlobeNodeItem | null) => void;
  /** 外部已展开交互式浮窗时，临时隐藏自动巡展卡与悬停 Tooltip 避免重叠 */
  suppressTooltip?: boolean;
  /** 外部已展开交互式节点菜单/浮窗时，临时挂起地球自动旋转与巡航推进（不退出骨干预览态，关闭后平滑续转） */
  suspendAutoRotate?: boolean;
  /** Return true when the caller presents its own interactive hover panel for this node. */
  onHoverNode?: (node: GlobeNodeItem | null, pos?: GlobeSelectScreenPos) => boolean;
  onSelectNode?: (
    node: GlobeNodeItem,
    screenPos?: GlobeSelectScreenPos
  ) => void;
  onSelectArc?: (arc: GlobeArcItem, screenPos: GlobeSelectScreenPos) => void;
  /** 点击画布空白处回调（用于收起外部固定浮窗） */
  onClickEmpty?: () => void;
  extraTopRight?: React.ReactNode;
  fullBleed?: boolean;
  hintText?: string;
  overlay?: React.ReactNode;
  /** 拓扑/节点数据正在加载中（无数据时居中显示扁平加载胶囊，已有数据时仅在顶缘/左上角轻量提示） */
  loading?: boolean;
  /** 自定义加载提示文案 */
  loadingLabel?: string;
  /** 外部显式暂停渲染循环（如全屏弹窗打开时暂停背后被遮挡的行内球） */
  paused?: boolean;
  /** 非 autoTour 模式下 cameraResetKey 切换（如中国四网切源）完成 S-curve 飞行后，在该坐标泛开到达涟漪 */
  flightArriveTarget?: { lon: number; lat: number };
  /** 外部一次性平滑定位飞行（如点击大洲小图节点联动大地球飞向该城市，不改变 autoTour / cameraLock 模式） */
  focusFlight?: { key: string; lon: number; lat: number; zoom?: number; ripple?: boolean } | null;
  /** 宽屏沉浸分屏右侧预留像素（在 canvas 内部以 60fps 同频缓动缩放平移地球至左侧可视区，零 canvas 重建） */
  viewportInsetRight?: number;
  /** 顶部悬浮控制浮岛预留像素（令地球航线视觉居中于上下浮岛之间的黄金区域） */
  viewportInsetTop?: number;
  /** 底部悬浮矩阵浮岛预留像素（令地球航线视觉居中于上下浮岛之间的黄金区域） */
  viewportInsetBottom?: number;
  /** 右上角地球控制按钮组距容器顶部像素偏移（默认 10） */
  controlsTopOffset?: number;
}

interface PreparedArc {
  item: GlobeArcItem;
  /** 扁平 3D 采样坐标 [x0, y0, z0, ...]（标量展开零对象分配） */
  xyz: Float32Array;
  count: number;
  phaseOffset: number;
  arcAngleRad: number;
  idHash: number;
  flowKey: string;
  flowParams: ArcFlowParams;
  continuous: boolean;
  showOutageMarker: boolean;
  /** 预分配屏幕投影缓冲（每帧复写，零每帧数组分配） */
  projX: Float32Array;
  projY: Float32Array;
  vis: Uint8Array;
  hasVisibleSeg: boolean;
}

interface FlowRuntime {
  pktPhases: Float64Array;
  lastArrivalMs: Float64Array;
  lastFrameId: number;
  lastPackets: number;
  lastClustered: boolean;
  smoothTraverseSec: number;
}

interface CameraFlight {
  fromLon: number;
  fromLat: number;
  fromZoom: number;
  toLon: number;
  toLat: number;
  toZoom: number;
  startMs: number;
  durationMs: number;
  angleDeg: number;
  rippleOnArrive: boolean;
  /** 可选自定义到达涟漪坐标（如中国四网切源到达新观测源） */
  rippleVec?: Vec3;
}

interface PreparedNode {
  item: GlobeNodeItem;
  vec: Vec3;
}

interface HitNode {
  item: GlobeNodeItem;
  sx: number;
  sy: number;
  radius: number;
  rz: number;
}

interface ProjectedNodeItem {
  item: GlobeNodeItem;
  sx: number;
  sy: number;
  rz: number;
  edgeFade: number;
  baseRadius: number;
  isHov: boolean;
  isTourFocus: boolean;
}

interface LabelBox {
  x1: number;
  y1: number;
  x2: number;
  y2: number;
}

/** 3D 地球统一动画速率倍率（0.75x = 整体放慢 25%，时长同步拉长 4/3） */
export const GLOBE_ANIM_SPEED = 0.75;
const GLOBE_DURATION_SCALE = 1 / GLOBE_ANIM_SPEED;
/** 帧率门限：60Hz 屏（~16.6ms）零丢帧，120Hz ProMotion（~8.3ms）稳定锁 60fps */
export const GLOBE_FPS60_MIN_MS = 13.0;
/** 仅在连续多帧实测绘制超时后启用的自适应降频兜底门限（~30fps） */
const GLOBE_ADAPTIVE_FPS30_MIN_MS = 29.0;
const ADAPTIVE_SLOW_COST_MS = 14.5;
const ADAPTIVE_FAST_COST_MS = 7.5;
const ADAPTIVE_SLOW_STREAK = 6;
const ADAPTIVE_FAST_STREAK = 8;
const HIRES_ZOOM_THRESHOLD = 1.35;

const MAX_PACKETS_PER_ARC = 3;
const GLOBAL_PACKET_BUDGET = 48;
const TRAIL_BANDS = 4;
const DISSOLVE_SPAN = 0.12;
const ARRIVAL_RIPPLE_MS = Math.round(240 * GLOBE_DURATION_SCALE);
const LOCK_ARRIVE_RIPPLE_MS = Math.round(600 * GLOBE_DURATION_SCALE);
const GOLDEN_ANGLE = 2.399963229728653;
const CLUSTER_OFFSETS_3 = [0, 0.14, 0.31] as const;
const CLUSTER_OFFSETS_2 = [0, 0.21] as const;
const EMPTY_DASH: number[] = [];
const DASH_4_4: number[] = [4, 4];
const DASH_25_25: number[] = [2.5, 2.5];
const DASH_2_15: number[] = [2, 1.5];
const TOUR_CARD_OPACITY_MS = Math.round(360 * GLOBE_DURATION_SCALE);
const TOUR_CARD_TRANSFORM_MS = Math.round(420 * GLOBE_DURATION_SCALE);
const TOUR_CARD_UNMOUNT_MS = Math.round(430 * GLOBE_DURATION_SCALE);
const TOUR_BADGE_PULSE_MS = Math.round(2000 * GLOBE_DURATION_SCALE);
const ALERT_RED_COLORS = new Set([
  '#ff3b30',
  '#ff453a',
  '#ff6961',
  '#f43f5e',
  '#ef4444',
  '#dc2626',
  '#e11d48',
  '#fb7185',
]);

function isAlertRedHex(color?: string): boolean {
  if (!color) return false;
  return ALERT_RED_COLORS.has(color.trim().toLowerCase());
}

function initPacketOffsets(
  out: Float64Array,
  packets: number,
  clustered: boolean,
  phaseOffset: number
): void {
  const n = Math.min(MAX_PACKETS_PER_ARC, Math.max(1, packets));
  for (let i = 0; i < MAX_PACKETS_PER_ARC; i++) {
    let off = 0;
    if (i < n) {
      if (clustered && n === 3) off = CLUSTER_OFFSETS_3[i];
      else if (clustered && n === 2) off = CLUSTER_OFFSETS_2[i];
      else off = i / n;
    }
    out[i] = (phaseOffset + off) % 1;
  }
}

/** 沿预分配投影缓冲绘制 4 段阶梯 alpha 尾迹（零 createLinearGradient、零每帧数组分配） */
function drawSteppedTrail(
  ctx: CanvasRenderingContext2D,
  projX: Float32Array,
  projY: Float32Array,
  vis: Uint8Array,
  count: number,
  localT: number,
  tailFrac: number,
  color: string,
  baseAlpha: number,
  lineWidth: number
): void {
  if (tailFrac <= 1e-4 || count < 2 || baseAlpha <= 0.01) return;
  const maxIdx = count - 1;
  const tStart = Math.max(0, localT - tailFrac);
  const span = localT - tStart;
  if (span <= 1e-4) return;

  ctx.strokeStyle = color;
  for (let b = 0; b < TRAIL_BANDS; b++) {
    const b0 = tStart + (span * b) / TRAIL_BANDS;
    const b1 = tStart + (span * (b + 1)) / TRAIL_BANDS;
    const f0 = b0 * maxIdx;
    const f1 = b1 * maxIdx;
    const i0 = Math.floor(f0);
    const i1 = Math.floor(f1);
    const n0 = Math.min(maxIdx, i0 + 1);
    const n1 = Math.min(maxIdx, i1 + 1);
    if (!vis[i0] && !vis[n0] && !vis[i1] && !vis[n1]) continue;

    const frac0 = f0 - i0;
    const frac1 = f1 - i1;
    const sx0 = projX[i0] + (projX[n0] - projX[i0]) * frac0;
    const sy0 = projY[i0] + (projY[n0] - projY[i0]) * frac0;
    const sx1 = projX[i1] + (projX[n1] - projX[i1]) * frac1;
    const sy1 = projY[i1] + (projY[n1] - projY[i1]) * frac1;

    const ratio = (b + 1) / TRAIL_BANDS;
    ctx.globalAlpha = Math.min(1, baseAlpha * 0.8 * Math.pow(ratio, 1.75));
    ctx.lineWidth = lineWidth + 0.25 + ratio * 0.95;

    ctx.beginPath();
    let penDown = false;
    if (vis[i0] && vis[n0]) {
      ctx.moveTo(sx0, sy0);
      penDown = true;
    }
    for (let k = i0 + 1; k <= i1; k++) {
      if (vis[k]) {
        if (!penDown) {
          ctx.moveTo(projX[k], projY[k]);
          penDown = true;
        } else {
          ctx.lineTo(projX[k], projY[k]);
        }
      } else {
        penDown = false;
      }
    }
    if (vis[i1] && vis[n1]) {
      if (!penDown) {
        ctx.moveTo(sx1, sy1);
      } else {
        ctx.lineTo(sx1, sy1);
      }
      ctx.stroke();
    } else if (penDown) {
      ctx.stroke();
    }
  }
}

/** 沿预分配投影缓冲描边可见弧段（零 segments 数组分配） */
function strokeVisibleArc(
  ctx: CanvasRenderingContext2D,
  projX: Float32Array,
  projY: Float32Array,
  vis: Uint8Array,
  count: number
): void {
  ctx.beginPath();
  let runLen = 0;
  let hasStroke = false;
  for (let i = 0; i < count; i++) {
    if (vis[i]) {
      if (runLen === 0) {
        ctx.moveTo(projX[i], projY[i]);
      } else {
        ctx.lineTo(projX[i], projY[i]);
        hasStroke = true;
      }
      runLen++;
    } else {
      runLen = 0;
    }
  }
  if (hasStroke) {
    ctx.stroke();
  }
}

/** 标记锚定在球面弧线中点，随主线一起缓存。短弧与背面弧不遮挡节点。 */
function drawOutageMarker(
  ctx: CanvasRenderingContext2D,
  { projX, projY, vis, count }: PreparedArc,
  compact: boolean,
  light: boolean
): void {
  const mid = Math.floor(count / 2);
  if (!vis[mid] || !(vis[mid - 1] || vis[mid + 1])) return;
  const x = projX[mid];
  const y = projY[mid];
  const radius = compact ? 4.5 : 5.5;
  const clearance = radius + (compact ? 5 : 7);
  const end = count - 1;
  if (
    (vis[0] && Math.hypot(x - projX[0], y - projY[0]) < clearance) ||
    (vis[end] && Math.hypot(x - projX[end], y - projY[end]) < clearance)
  ) return;

  ctx.beginPath();
  ctx.arc(x, y, radius, 0, Math.PI * 2);
  ctx.fillStyle = light ? '#475569' : '#536179';
  ctx.fill();
  ctx.strokeStyle = light ? 'rgba(255,255,255,0.85)' : 'rgba(226,232,240,0.65)';
  ctx.lineWidth = 1;
  ctx.stroke();
  ctx.beginPath();
  ctx.moveTo(x - radius * 0.46, y);
  ctx.lineTo(x + radius * 0.46, y);
  ctx.strokeStyle = '#ffffff';
  ctx.lineWidth = compact ? 1.5 : 1.8;
  ctx.stroke();
}

interface HoverState {
  customPanel?: boolean;
  kind: 'node' | 'arc';
  x: number;
  y: number;
  anchorX?: number;
  anchorY?: number;
  avoidRect?: GlobeAvoidRect;
  html: string;
  cursorPointer: boolean;
  id: string;
}

interface StoredNodeLabelRect extends GlobeAvoidRect {
  sx: number;
  sy: number;
}

interface TourCardState {
  id: string;
  arcId?: string;
  label: string;
  color: string;
  html: string;
  index: number;
  total: number;
  open: boolean;
  x: number;
  y: number;
  originX: 'left' | 'right';
  originY: 'top' | 'bottom';
}

interface TourStopEntry {
  node: PreparedNode;
  uniqueIndex: number;
}

type TourPhase = 'cruise' | 'dwell' | 'collapse';

const TOUR_MIN_CRUISE_SEC = 1.15 * GLOBE_DURATION_SCALE;
const TOUR_MAX_CRUISE_SEC = 2.65 * GLOBE_DURATION_SCALE;
const TOUR_DWELL_SEC = 3.4 * GLOBE_DURATION_SCALE;
const TOUR_COLLAPSE_SEC = 0.4 * GLOBE_DURATION_SCALE;

const SPLIT_INSET_ANIM_MS = 540;

/** 精确求解 cubic-bezier(0.22, 1, 0.36, 1)，与右侧分屏面板 CSS 过渡曲线同频共振 */
function easeSplitBezier(x: number): number {
  if (x <= 0) return 0;
  if (x >= 1) return 1;
  const x1 = 0.22;
  const y1 = 1;
  const x2 = 0.36;
  const y2 = 1;
  let t = x;
  for (let i = 0; i < 4; i++) {
    const mt = 1 - t;
    const cx = 3 * mt * mt * t * x1 + 3 * mt * t * t * x2 + t * t * t - x;
    const dx = 3 * mt * mt * x1 + 6 * mt * t * (x2 - x1) + 3 * t * t * (1 - x2);
    if (Math.abs(dx) < 1e-5) break;
    t = Math.max(0, Math.min(1, t - cx / dx));
  }
  const mt = 1 - t;
  return 3 * mt * mt * t * y1 + 3 * mt * t * t * y2 + t * t * t;
}

function computeTourCardBox(
  sx: number,
  sy: number,
  w: number,
  h: number,
  estW: number,
  estH: number,
  avoidRect?: GlobeAvoidRect | null,
  labelRect?: GlobeAvoidRect | null,
  dotR = 8
): {
  left: number;
  top: number;
  side: GlobeFloatSide;
  originX: 'left' | 'right';
  originY: 'top' | 'bottom';
  ax: number;
  ay: number;
  startX: number;
  startY: number;
} {
  const placed = placeGlobeFloatingBox(sx, sy, w, h, estW, estH, avoidRect, {
    pad: 12,
    gapX: 12,
    gapY: 12,
    topSafe: 54, // 避让右上角控制按钮组
    topSafeRightWidth: 210,
    preferRightMaxRatio: 0.56,
    verticalAlignRatio: 0.36,
  });
  const { left, top, side, originX, originY } = placed;
  const avoid = avoidRect ?? { left: sx - dotR, top: sy - dotR, right: sx + dotR, bottom: sy + dotR };

  let ax: number;
  let ay: number;
  let startX = sx;
  let startY = sy;

  if (side === 'right') {
    ax = left;
    ay = Math.max(top + 14, Math.min(top + estH - 14, sy));
    const labelBlocksRight =
      labelRect != null
        ? labelRect.right > sx + dotR && sy >= labelRect.top - 2 && sy <= labelRect.bottom + 2
        : avoid.right > sx + dotR + 6;
    startX = Math.min(ax, labelBlocksRight ? avoid.right + 1.5 : sx + dotR);
    startY = sy;
  } else if (side === 'left') {
    ax = left + estW;
    ay = Math.max(top + 14, Math.min(top + estH - 14, sy));
    const labelBlocksLeft =
      labelRect != null
        ? labelRect.left < sx - dotR && sy >= labelRect.top - 2 && sy <= labelRect.bottom + 2
        : avoid.left < sx - dotR - 6;
    startX = Math.max(ax, labelBlocksLeft ? avoid.left - 1.5 : sx - dotR);
    startY = sy;
  } else if (side === 'bottom') {
    ax = Math.max(left + 18, Math.min(left + estW - 18, sx));
    ay = top;
    const labelBlocksBottom =
      labelRect != null
        ? labelRect.bottom > sy + dotR && sx >= labelRect.left - 2 && sx <= labelRect.right + 2
        : avoid.bottom > sy + dotR + 4;
    startX = sx;
    startY = Math.min(ay, labelBlocksBottom ? avoid.bottom + 1.5 : sy + dotR);
  } else {
    ax = Math.max(left + 18, Math.min(left + estW - 18, sx));
    ay = top + estH;
    const labelBlocksTop =
      labelRect != null
        ? labelRect.top < sy - dotR && sx >= labelRect.left - 2 && sx <= labelRect.right + 2
        : avoid.top < sy - dotR - 4;
    startX = sx;
    startY = Math.max(ay, labelBlocksTop ? avoid.top - 1.5 : sy - dotR);
  }

  return { left, top, side, originX, originY, ax, ay, startX, startY };
}

function distToSegmentSq(px: number, py: number, ax: number, ay: number, bx: number, by: number): number {
  const dx = bx - ax;
  const dy = by - ay;
  const lenSq = dx * dx + dy * dy;
  if (lenSq < 1e-6) {
    return (px - ax) * (px - ax) + (py - ay) * (py - ay);
  }
  const t = Math.max(0, Math.min(1, ((px - ax) * dx + (py - ay) * dy) / lenSq));
  const cx = ax + t * dx;
  const cy = ay + t * dy;
  return (px - cx) * (px - cx) + (py - cy) * (py - cy);
}

/** 将穿过 z=0 地平线的 3D 闭合陆地环精确裁剪并沿地球边缘圆弧平滑闭合（零临时数组分配 + 视口剔除 + 亚像素抽稀） */
function traceClippedRing(
  ctx: CanvasRenderingContext2D,
  ring: GlobeLandRing,
  basis: CameraBasis,
  cx: number,
  cy: number,
  R: number,
  viewW: number,
  viewH: number,
  minStepPx: number
): boolean {
  const n = ring.count;
  const xyz = ring.xyz;
  const { sinLon, cosLon, sinLat, cosLat } = basis;

  // 1. O(1) 包围球背面快速剔除（标量展开零对象分配）
  const crx = ring.cx * cosLon - ring.cz * sinLon;
  const crz1 = ring.cx * sinLon + ring.cz * cosLon;
  const crz = ring.cy * sinLat + crz1 * cosLat;
  if (crz < ring.cullDot) {
    return false;
  }

  // 2. O(1) 2D 视口矩形包围球剔除（放大局部视角时整环跳过画布外大陆）
  if (ring.sinRadius < 0.99) {
    const cry = ring.cy * cosLat - crz1 * sinLat;
    const csx = cx + crx * R;
    const csy = cy - cry * R;
    const pad = ring.sinRadius * R + 4;
    if (csx + pad < 0 || csx - pad > viewW || csy + pad < 0 || csy - pad > viewH) {
      return false;
    }
  }

  // 3. 查找第一个正面顶点，若全在背面直接跳过
  let firstFront = -1;
  for (let i = 0; i < n; i++) {
    const idx = i * 3;
    const rz1 = xyz[idx] * sinLon + xyz[idx + 2] * cosLon;
    const rz = xyz[idx + 1] * sinLat + rz1 * cosLat;
    if (rz >= 0) {
      firstFront = i;
      break;
    }
  }
  if (firstFront === -1) return false;

  const fIdx = firstFront * 3;
  const fx = xyz[fIdx];
  const fy = xyz[fIdx + 1];
  const fz = xyz[fIdx + 2];
  let prevX = fx * cosLon - fz * sinLon;
  const fz1 = fx * sinLon + fz * cosLon;
  let prevY = fy * cosLat - fz1 * sinLat;
  let prevZ = fy * sinLat + fz1 * cosLat;

  let lastSx = cx + prevX * R;
  let lastSy = cy - prevY * R;
  ctx.moveTo(lastSx, lastSy);

  let exitAngle: number | null = null;
  let hasDrawn = false;
  let curVert = firstFront;

  for (let step = 1; step <= n; step++) {
    curVert++;
    if (curVert === n) curVert = 0;
    const idx = curVert * 3;
    const x = xyz[idx];
    const y = xyz[idx + 1];
    const z = xyz[idx + 2];
    const curX = x * cosLon - z * sinLon;
    const rz1 = x * sinLon + z * cosLon;
    const curY = y * cosLat - rz1 * sinLat;
    const curZ = y * sinLat + rz1 * cosLat;

    if (prevZ >= 0 && curZ >= 0) {
      const sx = cx + curX * R;
      const sy = cy - curY * R;
      if (
        minStepPx <= 0 ||
        step === n ||
        Math.abs(sx - lastSx) + Math.abs(sy - lastSy) >= minStepPx
      ) {
        ctx.lineTo(sx, sy);
        lastSx = sx;
        lastSy = sy;
        hasDrawn = true;
      }
    } else if (prevZ >= 0 && curZ < 0) {
      // 离开正面，与地平线 z=0 求交并归一化到单位圆
      const t = prevZ / (prevZ - curZ || 1e-9);
      let ix = prevX + (curX - prevX) * t;
      let iy = prevY + (curY - prevY) * t;
      const iLen = Math.sqrt(ix * ix + iy * iy) || 1;
      ix /= iLen;
      iy /= iLen;
      lastSx = cx + ix * R;
      lastSy = cy - iy * R;
      ctx.lineTo(lastSx, lastSy);
      exitAngle = Math.atan2(-iy, ix);
      hasDrawn = true;
    } else if (prevZ < 0 && curZ >= 0) {
      // 回到正面，与地平线 z=0 求交并沿较短圆弧闭合
      const t = prevZ / (prevZ - curZ || 1e-9);
      let ix = prevX + (curX - prevX) * t;
      let iy = prevY + (curY - prevY) * t;
      const iLen = Math.sqrt(ix * ix + iy * iy) || 1;
      ix /= iLen;
      iy /= iLen;
      const enterAngle = Math.atan2(-iy, ix);
      if (exitAngle !== null) {
        let delta = enterAngle - exitAngle;
        while (delta > Math.PI) delta -= Math.PI * 2;
        while (delta < -Math.PI) delta += Math.PI * 2;
        ctx.arc(cx, cy, R, exitAngle, enterAngle, delta < 0);
        exitAngle = null;
      } else {
        ctx.lineTo(cx + ix * R, cy - iy * R);
      }
      lastSx = cx + curX * R;
      lastSy = cy - curY * R;
      ctx.lineTo(lastSx, lastSy);
      hasDrawn = true;
    }

    prevX = curX;
    prevY = curY;
    prevZ = curZ;
  }

  ctx.closePath();
  return hasDrawn;
}

function drawRoundedRect(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  r: number
) {
  const rad = Math.min(r, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + rad, y);
  ctx.arcTo(x + w, y, x + w, y + h, rad);
  ctx.arcTo(x + w, y + h, x, y + h, rad);
  ctx.arcTo(x, y + h, x, y, rad);
  ctx.arcTo(x, y, x + w, y, rad);
  ctx.closePath();
}

const Globe3DCanvasInner: React.FC<Globe3DCanvasProps> = ({
  arcs,
  nodes,
  cameraTarget,
  cameraResetKey = '',
  viewRegion,
  insetRegion,
  fitOverview = false,
  cameraLock: requestedLock = null,
  onPauseAutoRotate,
  onResumeAutoRotate,
  height,
  light,
  interactive,
  compact = false,
  showAutoRotateToggle = true,
  resumeTourLabel,
  autoTour = false,
  autoPlayTour = true,
  onAutoPreviewChange,
  previewBadgeLabel = '全球骨干',
  onFocusNodeChange,
  suppressTooltip = false,
  suspendAutoRotate = false,
  onHoverNode,
  onSelectNode,
  onSelectArc,
  onClickEmpty,
  extraTopRight,
  fullBleed = false,
  hintText,
  overlay,
  loading = false,
  loadingLabel,
  paused = false,
  flightArriveTarget,
  focusFlight,
  viewportInsetRight = 0,
  viewportInsetTop = 0,
  viewportInsetBottom = 0,
  controlsTopOffset,
}) => {
  // 按需精度 LOD：所有地球默认仅加载 110m（105KB / ~8.2k 顶点）秒出图；
  // 仅非 compact 桌面端且用户实际放大至 zoom >= 1.35 时才单次按需触发 50m 高清海岸线升级加载
  const { atlas, ready, failed, retry } = useWorldAtlas3D('110m');
  const isMobile = useIsMobile();
  const isCoarse = useCoarsePointer();
  const prefersReducedMotion = useMediaQuery('(prefers-reduced-motion: reduce)');
  const canStartTour = autoTour && autoPlayTour && !prefersReducedMotion;
  const allowHiResRef = useRef<boolean>(!compact && !isMobile && !isCoarse);
  allowHiResRef.current = !compact && !isMobile && !isCoarse;
  const hiResAtlasRef = useRef<GlobeAtlasData | null>(null);
  const hiResRequestedRef = useRef<boolean>(false);
  const aliveRef = useRef<boolean>(true);
  const triggerHiResAtlasIfNeeded = useCallback((nextZoom: number) => {
    if (!allowHiResRef.current) return;
    if (nextZoom < HIRES_ZOOM_THRESHOLD) return;
    if (hiResAtlasRef.current || hiResRequestedRef.current) return;
    hiResRequestedRef.current = true;
    ensureWorldAtlas3DLoaded('50m')
      .then((loaded) => {
        if (!aliveRef.current || !loaded) return;
        hiResAtlasRef.current = loaded;
        kickRenderRef.current?.();
      })
      .catch(() => {
        // 加载失败时维持 110m 底图，不重复请求
      });
  }, []);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const baseCanvasRef = useRef<HTMLCanvasElement | null>(null);
  const baseKeyRef = useRef<string>('');
  const staticBackCanvasRef = useRef<HTMLCanvasElement | null>(null);
  const staticFrontCanvasRef = useRef<HTMLCanvasElement | null>(null);
  const staticSceneKeyRef = useRef<string>('');
  const staticSceneArcsRef = useRef<PreparedArc[] | null>(null);
  const staticSceneNodesRef = useRef<PreparedNode[] | null>(null);
  const staticProjectedNodesRef = useRef<ProjectedNodeItem[]>([]);
  const staticDynamicArcsRef = useRef<PreparedArc[]>([]);
  const projectedNodesBufRef = useRef<ProjectedNodeItem[]>([]);
  const labelNodesBufRef = useRef<ProjectedNodeItem[]>([]);
  const placedBoxesBufRef = useRef<LabelBox[]>([]);
  const nodeLabelRectsRef = useRef<Map<string, StoredNodeLabelRect>>(new Map());
  const lastTourCardTransformRef = useRef<string>('');
  const lastTourCardOriginRef = useRef<string>('');
  const textWidthCacheRef = useRef<Map<string, number>>(new Map());
  const inViewRef = useRef<boolean>(
    typeof window === 'undefined' || typeof IntersectionObserver === 'undefined'
  );
  const docVisibleRef = useRef<boolean>(
    typeof document === 'undefined' ? true : !document.hidden
  );
  const pausedRef = useRef<boolean>(paused);
  pausedRef.current = paused;
  const suspendAutoRotateRef = useRef<boolean>(suspendAutoRotate);
  suspendAutoRotateRef.current = suspendAutoRotate;
  const tourCardSizeRef = useRef<{ w: number; h: number }>({ w: 296, h: 148 });
  const pendingHoverRef = useRef<{ x: number; y: number } | null>(null);
  const hoverRafRef = useRef<number>(0);
  const [boxSize, setBoxSize] = useState<{ w: number; h: number }>({
    w: 0,
    h: typeof height === 'number' ? height : 360,
  });

  const cameraLock = useMemo(() => {
    if (!requestedLock) return null;
    const view = requestedLock.destination
      ? fitObservationRoute(requestedLock, requestedLock.destination,
          Math.max(1, boxSize.w - viewportInsetRight), Math.max(1, boxSize.h - viewportInsetTop - viewportInsetBottom), compact)
      : resolveCameraLockTarget(requestedLock, compact);
    return { ...view, key: `${requestedLock.key}|${view.zoom.toFixed(3)}` };
  }, [requestedLock, boxSize, viewportInsetRight, viewportInsetTop, viewportInsetBottom, compact]);
  // 相机状态全部使用 ref 驱动 rAF 渲染，避免拖拽时触发 React 重渲染。
  const camRef = useRef<GlobeCamera>(
    { ...(cameraLock ?? cameraTarget) }
  );
  const constrainInset = useCallback(() => {
    if (!insetRegion) return;
    const cam = camRef.current;
    const next = constrainRegionCamera(insetRegion, cam);
    if (cam.lon !== next.lon) velRef.current.lon = 0;
    if (cam.lat !== next.lat) velRef.current.lat = 0;
    Object.assign(cam, next);
    // At the overview scale a one-finger swipe scrolls the page; a pinch can zoom in.
    if (canvasRef.current) canvasRef.current.style.touchAction = next.zoom <= cameraTarget.zoom ? 'pan-y' : 'none';
  }, [insetRegion, cameraTarget.zoom]);
  const targetCamRef = useRef<GlobeCamera | null>(null);
  const cameraFlightRef = useRef<CameraFlight | null>(null);
  const lockArriveRippleRef = useRef<{ vec: Vec3; startMs: number } | null>(null);
  const arcRevealRef = useRef<{ startMs: number; durationMs: number } | null>(null);
  const insetAnimRef = useRef<{
    curR: number;
    curT: number;
    curB: number;
    fromR: number;
    fromT: number;
    fromB: number;
    toR: number;
    toT: number;
    toB: number;
    startMs: number;
    durationMs: number;
    active: boolean;
  }>({
    curR: Math.max(0, viewportInsetRight),
    curT: Math.max(0, viewportInsetTop),
    curB: Math.max(0, viewportInsetBottom),
    fromR: Math.max(0, viewportInsetRight),
    fromT: Math.max(0, viewportInsetTop),
    fromB: Math.max(0, viewportInsetBottom),
    toR: Math.max(0, viewportInsetRight),
    toT: Math.max(0, viewportInsetTop),
    toB: Math.max(0, viewportInsetBottom),
    startMs: 0,
    durationMs: SPLIT_INSET_ANIM_MS,
    active: false,
  });

  useEffect(() => {
    const nextR = Math.max(0, viewportInsetRight);
    const nextT = Math.max(0, viewportInsetTop);
    const nextB = Math.max(0, viewportInsetBottom);
    const ia = insetAnimRef.current;
    if (
      Math.abs(ia.toR - nextR) < 0.5 &&
      Math.abs(ia.toT - nextT) < 0.5 &&
      Math.abs(ia.toB - nextB) < 0.5
    ) {
      return;
    }
    const horizontalDelta = Math.abs(ia.curR - nextR);
    if (compact || prefersReducedMotion) {
      ia.curR = ia.fromR = ia.toR = nextR;
      ia.curT = ia.fromT = ia.toT = nextT;
      ia.curB = ia.fromB = ia.toB = nextB;
      ia.active = false;
    } else {
      ia.fromR = ia.curR;
      ia.fromT = ia.curT;
      ia.fromB = ia.curB;
      ia.toR = nextR;
      ia.toT = nextT;
      ia.toB = nextB;
      ia.startMs = performance.now();
      ia.durationMs = horizontalDelta >= 8 ? SPLIT_INSET_ANIM_MS : 320;
      ia.active = true;
    }
    kickRenderRef.current?.();
  }, [viewportInsetRight, viewportInsetTop, viewportInsetBottom, compact, prefersReducedMotion]);
  const flightArriveTargetRef = useRef<{ lon: number; lat: number } | undefined>(flightArriveTarget);
  flightArriveTargetRef.current = flightArriveTarget;
  const velRef = useRef<{ lon: number; lat: number }>({ lon: 0, lat: 0 });
  const userRoamedRef = useRef(false);

  const cameraLockRef = useRef(cameraLock);
  cameraLockRef.current = cameraLock;
  const lastLockKeyRef = useRef<string | null>(cameraLock?.key ?? null);
  const resumingFromLockRef = useRef<boolean>(false);
  const onResumeAutoRotateRef = useRef(onResumeAutoRotate);
  onResumeAutoRotateRef.current = onResumeAutoRotate;

  const [hasRoamed, setHasRoamed] = useState(false);
  const [autoRotate, setAutoRotate] = useState<boolean>(
    () => canStartTour && !compact && !cameraLock
  );
  const autoRotateRef = useRef(autoRotate);
  autoRotateRef.current = autoRotate;
  const manualPlaybackRef = useRef(false);
  const userStoppedTourRef = useRef(Boolean(cameraLock));

  const [tourCard, setTourCard] = useState<TourCardState | null>(null);
  const tourCardRef = useRef<HTMLDivElement | null>(null);
  const tourMetaRef = useRef<{
    phase: TourPhase;
    stopIndex: number;
    elapsed: number;
    activeNodeId: string;
    activeArcId: string;
    cardOpen: boolean;
    anchorSx: number;
    anchorSy: number;
    cardAx: number;
    cardAy: number;
    cardAlpha: number;
    cruiseInit: boolean;
    fromLon: number;
    fromLat: number;
    fromZoom: number;
    goalLon: number;
    goalLat: number;
    goalZoom: number;
    cruiseDur: number;
    cruiseAngleDeg: number;
    driftSign: number;
  }>({
    phase: 'cruise',
    stopIndex: 0,
    elapsed: 0,
    activeNodeId: '',
    activeArcId: '',
    cardOpen: false,
    anchorSx: 0,
    anchorSy: 0,
    cardAx: 0,
    cardAy: 0,
    cardAlpha: 0,
    cruiseInit: false,
    fromLon: 0,
    fromLat: 0,
    fromZoom: 1.45,
    goalLon: 0,
    goalLat: 0,
    goalZoom: 1.65,
    cruiseDur: 1.4,
    cruiseAngleDeg: 0,
    driftSign: 1,
  });

  const [hover, setHover] = useState<HoverState | null>(null);
  const [hoverCardSize, setHoverCardSize] = useState<{ w: number; h: number } | null>(null);
  const hoverCardRef = useRef<HTMLDivElement | null>(null);
  const hoverIdRef = useRef<string>('');
  const resolveNodeAvoid = useCallback(
    (
      node: GlobeNodeItem,
      sx: number,
      sy: number,
      cx: number,
      globeR: number
    ): { avoidRect: GlobeAvoidRect; labelRect: GlobeAvoidRect | null; dotR: number } => {
      const dotR = Math.max(6, (node.size ?? 5) + (node.gateway ? 5 : 3));
      const stored = nodeLabelRectsRef.current.get(node.id);
      if (stored && Math.hypot(stored.sx - sx, stored.sy - sy) <= 36) {
        const dx = sx - stored.sx;
        const dy = sy - stored.sy;
        const labelRect: GlobeAvoidRect = {
          left: stored.left + dx,
          top: stored.top + dy,
          right: stored.right + dx,
          bottom: stored.bottom + dy,
        };
        return { avoidRect: mergeNodeAndLabelRect(sx, sy, dotR, labelRect), labelRect, dotR };
      }
      const avoidRect = estimateNodeAvoidRect(sx, sy, node.label, {
        labelPosition: node.labelPosition,
        hasMTR: showsMTRBadge(node),
        compact,
        nodeSize: node.size,
        isGateway: node.gateway,
        cx,
        globeR,
      });
      return { avoidRect, labelRect: null, dotR };
    },
    [compact]
  );
  const kickRenderRef = useRef<(() => void) | null>(null);
  const hitNodesRef = useRef<HitNode[]>([]);
  const sortedArcsRef = useRef<PreparedArc[]>([]);
  const arcSortCacheRef = useRef<{
    prepared: PreparedArc[] | null;
    hoverId: string;
    tourNodeId: string;
    tourArcId: string;
    sorted: PreparedArc[];
  }>({
    prepared: null,
    hoverId: '',
    tourNodeId: '',
    tourArcId: '',
    sorted: [],
  });
  const flowRuntimeRef = useRef<Map<string, FlowRuntime>>(new Map());
  const flowBudgetRef = useRef<Map<string, number>>(new Map());
  const budgetCacheKeyRef = useRef<{
    sorted: PreparedArc[] | null;
    hoverId: string;
    tourNodeId: string;
    tourArcId: string;
    isBackbonePreview: boolean;
    reducedMotion: boolean;
  }>({
    sorted: null,
    hoverId: '',
    tourNodeId: '',
    tourArcId: '',
    isBackbonePreview: false,
    reducedMotion: false,
  });
  const frameCounterRef = useRef<number>(0);

  // 拖拽 / 双指缩放状态
  const dragRef = useRef<{
    active: boolean;
    moved: boolean;
    pointerId: number;
    lastX: number;
    lastY: number;
    startX: number;
    startY: number;
    lastT: number;
  }>({
    active: false,
    moved: false,
    pointerId: -1,
    lastX: 0,
    lastY: 0,
    startX: 0,
    startY: 0,
    lastT: 0,
  });
  const pointersRef = useRef<Map<number, { x: number; y: number }>>(new Map());
  const pinchDistRef = useRef<number | null>(null);
  const initializedRef = useRef(false);
  const lastResetKeyRef = useRef(cameraResetKey);
  const lastRegionRef = useRef(viewRegion);

  // 预计算飞线 3D 大圆 SLERP 采样点、扁平 TypedArray 投影缓冲与 FlowParams（零帧内分配）
  const preparedArcs = useMemo<PreparedArc[]>(() => {
    const steps = compact ? 32 : 48;
    return arcs.map((item, idx) => {
      const pts = sampleGreatCircleArc(
        item.from,
        item.to,
        steps,
        item.altitude,
        item.lateralOffset || 0
      );
      const count = pts.length;
      const xyz = new Float32Array(count * 3);
      for (let i = 0; i < count; i++) {
        const p = pts[i];
        const o = i * 3;
        xyz[o] = p[0];
        xyz[o + 1] = p[1];
        xyz[o + 2] = p[2];
      }
      const segAngle = greatCircleAngle(item.from, item.to);
      const effectiveAngle =
        typeof item.totalArcAngleRad === 'number' &&
        Number.isFinite(item.totalArcAngleRad) &&
        item.totalArcAngleRad > 0
          ? item.totalArcAngleRad
          : segAngle;
      const flowKey = item.flowGroupId || item.id;
      const flowParams = computeArcFlowParams(item.flow, {
        arcAngleRad: effectiveAngle,
        light,
      });
      const continuous = Boolean(item.continuous && !item.dashed);
      return {
        item,
        xyz,
        count,
        phaseOffset:
          item.phaseOffset !== undefined ? ((item.phaseOffset % 1) + 1) % 1 : (idx * 0.19) % 1,
        arcAngleRad: effectiveAngle,
        idHash: hashString32(flowKey),
        flowKey,
        flowParams,
        continuous,
        showOutageMarker: continuous && flowParams.state === 'outage' && !flowParams.suppressAlertVisual,
        projX: new Float32Array(count),
        projY: new Float32Array(count),
        vis: new Uint8Array(count),
        hasVisibleSeg: false,
      };
    });
  }, [arcs, compact, light]);

  // 清理已移除弧线的相位运行时，避免长会话 Map 增长
  useEffect(() => {
    const rtMap = flowRuntimeRef.current;
    if (rtMap.size === 0) return;
    const alive = new Set<string>();
    for (const pa of preparedArcs) {
      if (!pa.flowParams.useLegacy) alive.add(pa.flowKey);
    }
    for (const key of rtMap.keys()) {
      if (!alive.has(key)) rtMap.delete(key);
    }
  }, [preparedArcs]);

  // 预计算节点 3D 单位球坐标
  const preparedNodes = useMemo<PreparedNode[]>(() => {
    return nodes.map((item) => ({
      item,
      vec: lonLatToVec3(item.lon, item.lat),
    }));
  }, [nodes]);

  // 通过 ref 向 rAF 渲染循环同步数据，避免轮询刷新拆毁重启渲染循环
  const preparedArcsRef = useRef<PreparedArc[]>(preparedArcs);
  preparedArcsRef.current = preparedArcs;
  const preparedNodesRef = useRef<PreparedNode[]>(preparedNodes);
  preparedNodesRef.current = preparedNodes;
  const autoTourRef = useRef<boolean>(autoTour);
  autoTourRef.current = autoTour;

  // 动态预览站点与最优路径规划（跳过 >=155° 空大洋改用区域优雅往返摆渡，并给出饱满近景 focusZoom）
  const showcaseState = useMemo(() => {
    if (compact) {
      return { stops: [] as TourStopEntry[], uniqueTotal: 0, focusZoom: cameraTarget.zoom };
    }
    const base = preparedNodes.filter(
      (pn) =>
        pn.item.labelTone !== 'source' &&
        !(pn.item.labelTone === undefined && pn.item.pulse) &&
        Boolean(pn.item.tooltipHtml)
    );
    if (base.length === 0) {
      return { stops: [] as TourStopEntry[], uniqueTotal: 0, focusZoom: cameraTarget.zoom };
    }
    const plan = planGlobeShowcaseRoute(base.map((b) => ({ lon: b.item.lon, lat: b.item.lat })));
    const rankMap = new Map<number, number>();
    let nextRank = 0;
    for (const idx of plan.order) {
      if (!rankMap.has(idx)) {
        rankMap.set(idx, nextRank++);
      }
    }
    const stops: TourStopEntry[] = plan.order.map((idx) => ({
      node: base[idx],
      uniqueIndex: rankMap.get(idx) ?? 0,
    }));
    return {
      stops,
      uniqueTotal: base.length,
      focusZoom: plan.focusZoom,
    };
  }, [preparedNodes, compact, cameraTarget.zoom]);

  const tourStops = showcaseState.stops;
  const tourStopsRef = useRef<TourStopEntry[]>(tourStops);
  const tourUniqueTotalRef = useRef<number>(showcaseState.uniqueTotal);
  tourUniqueTotalRef.current = showcaseState.uniqueTotal;
  const tourFocusZoomRef = useRef<number>(showcaseState.focusZoom);
  tourFocusZoomRef.current = showcaseState.focusZoom;

  // 退出自动预览并平滑收回浮窗（仅在点击「暂停」/「复位视野」或外部关闭 autoTour 时调用）
  const exitAutoTour = useCallback((markUserStopped = true) => {
    manualPlaybackRef.current = false;
    if (markUserStopped) {
      userStoppedTourRef.current = true;
    }
    const tm = tourMetaRef.current;
    const hadCard = tm.cardOpen || tm.activeNodeId !== '';
    tm.phase = 'cruise';
    tm.elapsed = 0;
    tm.cruiseInit = false;
    tm.activeNodeId = '';
    tm.activeArcId = '';
    tm.cardOpen = false;
    tm.cardAlpha = 0;
    if (hadCard) {
      setTourCard((prev) => (prev ? { ...prev, open: false } : null));
    }
    if (autoRotateRef.current) {
      autoRotateRef.current = false;
      setAutoRotate(false);
    }
  }, []);

  // 系统偏好只阻止自动开始的巡展。用户主动点击播放后，仍允许相机切换站点或自转。
  useEffect(() => {
    if (!prefersReducedMotion) return;
    if (!manualPlaybackRef.current) exitAutoTour(false);
    velRef.current = { lon: 0, lat: 0 };
    lockArriveRippleRef.current = null;
    arcRevealRef.current = null;
  }, [prefersReducedMotion, exitAutoTour]);

  const takeCameraControl = useCallback(() => {
    exitAutoTour(true);
    targetCamRef.current = null;
    cameraFlightRef.current = null;
    velRef.current = { lon: 0, lat: 0 };
    userRoamedRef.current = true;
    setHasRoamed(true);
    onPauseAutoRotate?.();
    kickRenderRef.current?.();
  }, [exitAutoTour, onPauseAutoRotate]);

  // 将实时自动预览状态同步给外层（用于无缝切换无源全球骨干 Mesh 与标准 SRC→目标视图）
  const isAutoPreviewActive = Boolean(autoRotate && autoTour && !compact && !cameraLock);
  const onAutoPreviewChangeRef = useRef(onAutoPreviewChange);
  onAutoPreviewChangeRef.current = onAutoPreviewChange;
  useEffect(() => {
    onAutoPreviewChangeRef.current?.(isAutoPreviewActive);
  }, [isAutoPreviewActive]);

  const onFocusNodeChangeRef = useRef(onFocusNodeChange);
  onFocusNodeChangeRef.current = onFocusNodeChange;
  const focusedNodeId = useMemo(() => {
    if (hover && nodes.some((n) => n.id === hover.id)) return hover.id;
    if (tourCard?.id && nodes.some((n) => n.id === tourCard.id)) return tourCard.id;
    return '';
  }, [hover, tourCard?.id, nodes]);
  useEffect(() => {
    if (!onFocusNodeChangeRef.current) return;
    const matched = focusedNodeId ? nodes.find((n) => n.id === focusedNodeId) || null : null;
    onFocusNodeChangeRef.current(matched);
  }, [focusedNodeId, nodes]);

  // 外部展开节点交互菜单时立即刹停惯性/飞行并冻结自动旋转与巡航；关闭菜单后平滑续转
  useEffect(() => {
    if (suspendAutoRotate) {
      velRef.current = { lon: 0, lat: 0 };
      targetCamRef.current = null;
      cameraFlightRef.current = null;
      const tm = tourMetaRef.current;
      tm.cruiseInit = false;
      tm.cardOpen = false;
      tm.cardAlpha = 0;
      setTourCard((prev) => (prev ? { ...prev, open: false } : null));
      setHover(null);
      hoverIdRef.current = '';
    }
    kickRenderRef.current?.();
  }, [suspendAutoRotate]);

  // 卡片完全收回后卸载 DOM（避免不可见元素残留）
  useEffect(() => {
    if (!tourCard || tourCard.open) return;
    const id = window.setTimeout(() => {
      setTourCard((prev) => (prev && !prev.open ? null : prev));
    }, TOUR_CARD_UNMOUNT_MS);
    return () => window.clearTimeout(id);
  }, [tourCard]);

  // 外部 autoTour 开关变化（例如切去子大区、锁定源或外部主动选中某节点）时同步预览状态
  const prevHasLockRef = useRef<boolean>(Boolean(cameraLock));
  const previousAutoTour = useRef(autoTour);
  useEffect(() => {
    const resumed = autoTour && !previousAutoTour.current && Boolean(onPauseAutoRotate);
    previousAutoTour.current = autoTour;
    const wasLocked = prevHasLockRef.current;
    const hasLock = Boolean(cameraLock);
    prevHasLockRef.current = hasLock;

    if (!hasLock) {
      resumingFromLockRef.current = false;
      if (wasLocked || resumed) {
        // 锁态由父级解除（含从全屏球点击「自转」同步回行内球）：允许恢复自动巡展
        userStoppedTourRef.current = false;
        userRoamedRef.current = false;
        setHasRoamed(false);
        cameraFlightRef.current = null;
      }
    }
    if (hasLock) {
      if (!resumingFromLockRef.current) {
        exitAutoTour(false);
      }
      return;
    }
    if (!autoTour || compact) {
      exitAutoTour(false);
      return;
    }
    if (canStartTour && !userStoppedTourRef.current && !userRoamedRef.current) {
      autoRotateRef.current = true;
      setAutoRotate(true);
      kickRenderRef.current?.();
    }
  }, [autoTour, canStartTour, compact, cameraLock, exitAutoTour, onPauseAutoRotate]);

  // 启动 cameraLock 平滑飞行（easeInOutCubic，600~1100ms，>120° 中段柔滑 zoom-out 至 1.35）
  const startLockFlight = useCallback(
    (dest: GlobeCamera, rippleOnArrive: boolean) => {
      targetCamRef.current = null;
      cameraFlightRef.current = null;
      velRef.current = { lon: 0, lat: 0 };
      if (prefersReducedMotion) {
        cameraFlightRef.current = null;
        camRef.current = { ...dest };
        lockArriveRippleRef.current = null;
        kickRenderRef.current?.();
        return;
      }
      const cur = camRef.current;
      const angleDeg =
        greatCircleAngle({ lon: cur.lon, lat: cur.lat }, { lon: dest.lon, lat: dest.lat }) *
        (180 / Math.PI);
      const zoomDiff = Math.abs(dest.zoom - cur.zoom);
      if (angleDeg < 0.25 && zoomDiff < 0.01) {
        cameraFlightRef.current = null;
        camRef.current = { ...dest };
        if (rippleOnArrive) {
          lockArriveRippleRef.current = {
            vec: lonLatToVec3(dest.lon, dest.lat),
            startMs: performance.now(),
          };
        }
        kickRenderRef.current?.();
        return;
      }
      cameraFlightRef.current = {
        fromLon: cur.lon,
        fromLat: cur.lat,
        fromZoom: cur.zoom,
        toLon: dest.lon,
        toLat: dest.lat,
        toZoom: dest.zoom,
        startMs: performance.now(),
        durationMs: Math.round(computeCameraFlightDurationMs(angleDeg) * GLOBE_DURATION_SCALE),
        angleDeg,
        rippleOnArrive,
      };
      kickRenderRef.current?.();
    },
    [prefersReducedMotion]
  );

  // 手动切源 cameraLock.key 变化时：立即退出自转/巡展，平滑飞向源地区中心并锁定（同 key 数据刷新不触发）
  const lockKey = cameraLock?.key ?? null;
  useEffect(() => {
    if (!lockKey || !cameraLock) {
      lastLockKeyRef.current = null;
      return;
    }
    if (lastLockKeyRef.current === lockKey && initializedRef.current) {
      return;
    }
    lastLockKeyRef.current = lockKey;
    resumingFromLockRef.current = false;
    userRoamedRef.current = false;
    setHasRoamed(false);
    exitAutoTour(true);
    setTourCard(null);
    if (!initializedRef.current) {
      initializedRef.current = true;
      camRef.current = { ...cameraLock };
      targetCamRef.current = null;
      cameraFlightRef.current = null;
      kickRenderRef.current?.();
      return;
    }
    startLockFlight(cameraLock, true);
  }, [lockKey, cameraLock, compact, exitAutoTour, startLockFlight]);

  // 过滤点位会重排站点。飞行和停留都按节点 ID 续接，目的地消失时从下一处可见点重新起飞。
  useLayoutEffect(() => {
    const stops = tourStops;
    const uniqueTotal = tourUniqueTotalRef.current;
    const tm = tourMetaRef.current;
    const destination = tm.activeNodeId || (tm.cruiseInit && tourStopsRef.current[tm.stopIndex]?.node.item.id);
    tourStopsRef.current = stops;
    if (destination && stops[tm.stopIndex]?.node.item.id !== destination) {
      tm.stopIndex = stops.findIndex(s => s.node.item.id === destination);
    }
    const current = stops[tm.stopIndex];
    if (!current) {
      tm.stopIndex = 0;
      tm.phase = 'cruise';
      tm.elapsed = 0;
      tm.cruiseInit = false;
      tm.activeNodeId = '';
      tm.activeArcId = '';
      tm.cardOpen = false;
      tm.cardAlpha = 0;
      setTourCard(null);
    } else if (tm.activeNodeId) {
      const item = current.node.item;
      tm.activeArcId = item.arcId || '';
      setTourCard(prev => prev?.id === item.id ? {
        ...prev,
        arcId: item.arcId,
        html: item.tooltipHtml!,
        label: item.label || '',
        color: item.color,
        index: current.uniqueIndex,
        total: uniqueTotal,
      } : prev);
    }

    const hid = hoverIdRef.current;
    if (hid) {
      const matchedNode = preparedNodes.find((pn) => pn.item.id === hid && Boolean(pn.item.tooltipHtml));
      if (matchedNode?.item.tooltipHtml) {
        setHover((prev) =>
          prev && prev.id === hid && prev.html !== matchedNode.item.tooltipHtml
            ? { ...prev, html: matchedNode.item.tooltipHtml! }
            : prev
        );
      } else {
        const matchedArc = preparedArcs.find((pa) => pa.item.id === hid && Boolean(pa.item.tooltipHtml));
        if (matchedArc?.item.tooltipHtml) {
          setHover((prev) =>
            prev && prev.id === hid && prev.html !== matchedArc.item.tooltipHtml
              ? { ...prev, html: matchedArc.item.tooltipHtml! }
              : prev
          );
        } else {
          hoverIdRef.current = '';
          setHover(null);
        }
      }
    }
  }, [tourStops, preparedNodes, preparedArcs]);

  // 容器尺寸监听
  useEffect(() => {
    const el = wrapRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const sync = () => {
      const w = Math.round(el.clientWidth);
      const h = Math.round(el.clientHeight) || (typeof height === 'number' ? height : 360);
      if (w > 0 && h > 0) {
        setBoxSize((prev) => (prev.w === w && prev.h === h ? prev : { w, h }));
      }
    };
    sync();
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, [height]);

  const lastFocusFlightKeyRef = useRef<string>('');
  useEffect(() => {
    if (!focusFlight || !focusFlight.key || focusFlight.key === lastFocusFlightKeyRef.current) return;
    lastFocusFlightKeyRef.current = focusFlight.key;
    if (!Number.isFinite(focusFlight.lat) || !Number.isFinite(focusFlight.lon)) return;
    const destLon = normalizeLon(focusFlight.lon);
    const destLat = clampLat(focusFlight.lat, 70);
    const destZoom =
      typeof focusFlight.zoom === 'number' && Number.isFinite(focusFlight.zoom)
        ? Math.max(1.1, Math.min(3.5, focusFlight.zoom))
        : Math.max(1.65, camRef.current.zoom);
    targetCamRef.current = null;
    velRef.current = { lon: 0, lat: 0 };
    const rippleVec = focusFlight.ripple ? lonLatToVec3(destLon, destLat) : undefined;
    if (prefersReducedMotion) {
      cameraFlightRef.current = null;
      camRef.current = { lon: destLon, lat: destLat, zoom: destZoom };
      lockArriveRippleRef.current = null;
      kickRenderRef.current?.();
      return;
    }
    const cur = camRef.current;
    const angleDeg =
      greatCircleAngle({ lon: cur.lon, lat: cur.lat }, { lon: destLon, lat: destLat }) *
      (180 / Math.PI);
    const zoomDiff = Math.abs(destZoom - cur.zoom);
    const nowTs = performance.now();
    if (angleDeg < 0.35 && zoomDiff < 0.02) {
      cameraFlightRef.current = null;
      camRef.current = { lon: destLon, lat: destLat, zoom: destZoom };
      if (rippleVec) {
        lockArriveRippleRef.current = { vec: rippleVec, startMs: nowTs };
      }
    } else {
      cameraFlightRef.current = {
        fromLon: cur.lon,
        fromLat: cur.lat,
        fromZoom: cur.zoom,
        toLon: destLon,
        toLat: destLat,
        toZoom: destZoom,
        startMs: nowTs,
        durationMs: Math.round(computeCameraFlightDurationMs(angleDeg) * GLOBE_DURATION_SCALE),
        angleDeg,
        rippleOnArrive: Boolean(rippleVec),
        rippleVec,
      };
    }
    kickRenderRef.current?.();
  }, [focusFlight, prefersReducedMotion]);

  // 外部关注大区或观测源切换时平滑缓动飞向目标视角（cameraLock 激活时绝不重启 autoTour）
  useEffect(() => {
    const keyChanged = lastResetKeyRef.current !== cameraResetKey;
    lastResetKeyRef.current = cameraResetKey;
    const regionChanged = lastRegionRef.current !== viewRegion;
    lastRegionRef.current = viewRegion;
    if (!initializedRef.current) {
      camRef.current = cameraLockRef.current
        ? { ...cameraLockRef.current }
        : { ...cameraTarget };
      targetCamRef.current = null;
      initializedRef.current = true;
      return;
    }
    if (cameraLockRef.current) {
      // 视角锁定期间：数据轮询或 resetKey 变更一律不重启自转、不覆盖锁源飞行
      if (keyChanged && autoRotateRef.current && !resumingFromLockRef.current) {
        exitAutoTour(true);
        setTourCard(null);
      }
      return;
    }
    if (keyChanged && !regionChanged && onPauseAutoRotate && userStoppedTourRef.current && userRoamedRef.current) return;
    if (keyChanged) {
      userRoamedRef.current = false;
      setHasRoamed(false);
      cameraFlightRef.current = null;
      velRef.current = { lon: 0, lat: 0 };
      const tm = tourMetaRef.current;
      tm.phase = 'cruise';
      tm.elapsed = 0;
      tm.cruiseInit = false;
      tm.activeNodeId = '';
      tm.activeArcId = '';
      tm.cardOpen = false;
      tm.cardAlpha = 0;
      setTourCard(null);
      if ((canStartTour || (autoTour && manualPlaybackRef.current)) && !compact && !userStoppedTourRef.current) {
        // 选择距当前相机球面角距最近的站点作为起点，转向最短最自然
        const stops = tourStopsRef.current;
        if (stops.length > 0) {
          let bestIdx = 0;
          let bestDist = Infinity;
          for (let i = 0; i < stops.length; i++) {
            const d = greatCircleAngle(
              { lon: cameraTarget.lon, lat: cameraTarget.lat },
              { lon: stops[i].node.item.lon, lat: stops[i].node.item.lat }
            );
            if (d < bestDist) {
              bestDist = d;
              bestIdx = i;
            }
          }
          tm.stopIndex = bestIdx;
        }
        autoRotateRef.current = true;
        setAutoRotate(true);
        targetCamRef.current = null;
      } else {
        autoRotateRef.current = false;
        manualPlaybackRef.current = false;
        setAutoRotate(false);
        const arriveTarget = flightArriveTargetRef.current;
        const arriveVec =
          arriveTarget && Number.isFinite(arriveTarget.lat) && Number.isFinite(arriveTarget.lon) && (arriveTarget.lat !== 0 || arriveTarget.lon !== 0)
            ? lonLatToVec3(arriveTarget.lon, arriveTarget.lat)
            : undefined;
        if (!compact && !prefersReducedMotion) {
          const cur = camRef.current;
          const dest = { ...cameraTarget };
          const angleDeg =
            greatCircleAngle({ lon: cur.lon, lat: cur.lat }, { lon: dest.lon, lat: dest.lat }) *
            (180 / Math.PI);
          const zoomDiff = Math.abs(cur.zoom - dest.zoom);
          const nowTs = performance.now();
          // 切源飞线柔和渐显（消除路由弧线硬切换）
          arcRevealRef.current = { startMs: nowTs, durationMs: 460 };
          if (angleDeg >= 0.5 || zoomDiff >= 0.025) {
            targetCamRef.current = null;
            cameraFlightRef.current = {
              fromLon: cur.lon,
              fromLat: cur.lat,
              fromZoom: cur.zoom,
              toLon: dest.lon,
              toLat: dest.lat,
              toZoom: dest.zoom,
              startMs: nowTs,
              durationMs: Math.round(computeCameraFlightDurationMs(angleDeg) * GLOBE_DURATION_SCALE),
              angleDeg,
              rippleOnArrive: Boolean(arriveVec),
              rippleVec: arriveVec,
            };
          } else {
            // 同城节点切换（如 FRA.Grit → FRA.Starter）：保持视角平稳并在源点泛开轻柔涟漪
            targetCamRef.current = dest;
            if (arriveVec) {
              lockArriveRippleRef.current = { vec: arriveVec, startMs: nowTs };
            }
          }
        } else {
          arcRevealRef.current = null;
          targetCamRef.current = { ...cameraTarget };
        }
      }
      kickRenderRef.current?.();
    } else if (!userRoamedRef.current && !autoRotateRef.current) {
      targetCamRef.current = { ...cameraTarget };
      kickRenderRef.current?.();
    }
  }, [cameraTarget.lon, cameraTarget.lat, cameraTarget.zoom, cameraResetKey, viewRegion, autoTour, canStartTour, compact, exitAutoTour, onPauseAutoRotate, prefersReducedMotion]);

  const handleResetView = useCallback(() => {
    userRoamedRef.current = false;
    setHasRoamed(false);
    exitAutoTour(true);
    onPauseAutoRotate?.();
    velRef.current = { lon: 0, lat: 0 };
    if (cameraLockRef.current) {
      // 锁定期间「复位视野」飞回当前锁定的源中心，绝不重启自转
      startLockFlight(cameraLockRef.current, false);
      return;
    }
    cameraFlightRef.current = null;
    targetCamRef.current = { ...cameraTarget };
    kickRenderRef.current?.();
  }, [cameraTarget, exitAutoTour, onPauseAutoRotate, startLockFlight]);

  const handleAdvanceTourStop = useCallback(() => {
    const stops = tourStopsRef.current;
    if (stops.length === 0) return;
    const tm = tourMetaRef.current;
    tm.stopIndex = (tm.stopIndex + 1) % stops.length;
    tm.phase = 'cruise';
    tm.elapsed = 0;
    tm.cruiseInit = false;
    tm.activeNodeId = '';
    tm.activeArcId = '';
    tm.cardOpen = false;
    setTourCard((prev) => (prev ? { ...prev, open: false } : null));
    kickRenderRef.current?.();
  }, []);

  // 离屏 Canvas 卸载释放 + 可见性/后台标签/全屏显式暂停自动停绘（零后台 CPU/GPU 空转）
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      if (hoverRafRef.current) {
        cancelAnimationFrame(hoverRafRef.current);
        hoverRafRef.current = 0;
      }
      if (baseCanvasRef.current) {
        baseCanvasRef.current.width = 0;
        baseCanvasRef.current.height = 0;
        baseCanvasRef.current = null;
        baseKeyRef.current = '';
      }
      if (staticBackCanvasRef.current) {
        staticBackCanvasRef.current.width = 0;
        staticBackCanvasRef.current.height = 0;
        staticBackCanvasRef.current = null;
      }
      if (staticFrontCanvasRef.current) {
        staticFrontCanvasRef.current.width = 0;
        staticFrontCanvasRef.current.height = 0;
        staticFrontCanvasRef.current = null;
      }
      staticSceneKeyRef.current = '';
      staticSceneArcsRef.current = null;
      staticSceneNodesRef.current = null;
      staticProjectedNodesRef.current.length = 0;
      staticDynamicArcsRef.current.length = 0;
    };
  }, []);

  useEffect(() => {
    const el = wrapRef.current;
    if (!el || typeof IntersectionObserver === 'undefined') return;
    const io = new IntersectionObserver(
      (entries) => {
        const last = entries[entries.length - 1];
        const next = Boolean(last?.isIntersecting);
        if (inViewRef.current !== next) {
          inViewRef.current = next;
          if (next) kickRenderRef.current?.();
        }
      },
      { rootMargin: '100px 0px', threshold: 0 }
    );
    io.observe(el);
    return () => io.disconnect();
  }, []);

  useEffect(() => {
    if (typeof document === 'undefined') return;
    const onVis = () => {
      const next = !document.hidden;
      docVisibleRef.current = next;
      if (next) kickRenderRef.current?.();
    };
    document.addEventListener('visibilitychange', onVis);
    return () => document.removeEventListener('visibilitychange', onVis);
  }, []);

  useEffect(() => {
    if (!paused) {
      kickRenderRef.current?.();
    }
  }, [paused]);

  // 缓存自动预览浮窗尺寸，彻底避免在 60fps rAF 内读 offsetWidth/offsetHeight 触发同步回流
  useEffect(() => {
    const el = tourCardRef.current;
    if (!el) return;
    const update = () => {
      const rw = el.offsetWidth;
      const rh = el.offsetHeight;
      if (rw > 0 && rh > 0) {
        const prev = tourCardSizeRef.current;
        if (Math.abs(prev.w - rw) > 1 || Math.abs(prev.h - rh) > 1) {
          tourCardSizeRef.current = { w: rw, h: rh };
          kickRenderRef.current?.();
        }
      }
    };
    update();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(update);
    ro.observe(el);
    return () => ro.disconnect();
  }, [tourCard?.id, tourCard?.html, Boolean(hover)]);

  // 轻量追踪手动悬停卡实测尺寸（仅差值 > 10px 时同步，避免多节点高卡越出底边或误判侧向）
  useEffect(() => {
    const el = hoverCardRef.current;
    if (!el || !hover) {
      setHoverCardSize(null);
      return;
    }
    const sync = () => {
      const rw = el.offsetWidth;
      const rh = el.offsetHeight;
      if (rw <= 0 || rh <= 0) return;
      setHoverCardSize((prev) =>
        prev && Math.abs(prev.w - rw) <= 10 && Math.abs(prev.h - rh) <= 10
          ? prev
          : { w: rw, h: rh }
      );
    };
    sync();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, [hover?.id, hover?.html]);

  // 数据或交互模式变化时仅唤醒单帧重绘，不拆毁重启主 rAF effect
  useEffect(() => {
    kickRenderRef.current?.();
  }, [preparedArcs, preparedNodes, autoRotate, autoTour, hasRoamed, cameraTarget.zoom]);

  // 主 3D 球面渲染循环（真 60fps + 连续超时自适应保护 + 锁定 DPR + 静止态双层离屏缓存 + 0.75x 动画调速）
  useEffect(() => {
    if (!ready || !atlas || boxSize.w <= 0 || boxSize.h <= 0) return;
    const canvas = canvasRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext('2d', { alpha: false }) ?? canvas.getContext('2d');
    if (!ctx) return;

    let rafId = 0;
    let lastTs = performance.now();
    let lastDrawTs = 0;
    let forceNextFrame = true;
    let adaptiveLowFps = false;
    let slowFrameStreak = 0;
    let fastFrameStreak = 0;
    let lastTourCardEl: HTMLDivElement | null = null;
    lastTourCardTransformRef.current = '';
    lastTourCardOriginRef.current = '';

    // 常规四向位置，较宽的 IATA + MTR 组合还可尝试四个对角位置和悬停前的位置。
    const candBx = new Float64Array(9);
    const candBy = new Float64Array(9);
    const candPos: Array<'right' | 'left' | 'top' | 'bottom'> = ['right', 'top', 'bottom', 'left'];
    // 记录静态缓存中哪些可见弧需要动态层补画主线（保持含呼吸热晕弧的严格 Z-order）
    const dynamicMainLineSet = new Set<PreparedArc>();
    staticSceneKeyRef.current = ''; // 重新创建渲染循环时同步重建动态主线集合。
    // 只在投影中心或半径改变时重建光照。主题和窗口变化会重新进入本 effect。
    let globeFill: { cx: number; cy: number; radius: number; sea: CanvasGradient; land: CanvasGradient } | undefined;

    const canRun = () => inViewRef.current && docVisibleRef.current && !pausedRef.current;

    const renderFrame = (now: number) => {
      if (!canRun()) {
        rafId = 0;
        return;
      }

      const minIntervalMs = adaptiveLowFps ? GLOBE_ADAPTIVE_FPS30_MIN_MS : GLOBE_FPS60_MIN_MS;
      if (!forceNextFrame && lastDrawTs > 0 && now - lastDrawTs < minIntervalMs) {
        rafId = requestAnimationFrame(renderFrame);
        return;
      }
      forceNextFrame = false;
      lastDrawTs = now;
      const frameStart = performance.now();

      const dt = Math.min(0.08, Math.max(0.001, (now - lastTs) / 1000));
      const animDt = dt * GLOBE_ANIM_SPEED;
      lastTs = now;

      const curAutoTour = autoTourRef.current;
      const cam = camRef.current;
      // 1. 相机平滑飞向目标（优先处理 cameraLock 的 easeInOutCubic 精确时长飞行）
      if (cameraFlightRef.current && !dragRef.current.active) {
        const fl = cameraFlightRef.current;
        const elapsedMs = Math.max(0, now - fl.startMs);
        const p = prefersReducedMotion ? 1 : Math.min(1, elapsedMs / Math.max(1, fl.durationMs));
        const e = easeInOutCubic(p);
        const dLonTotal = shortestLonDelta(fl.fromLon, fl.toLon);
        cam.lon = normalizeLon(fl.fromLon + dLonTotal * e);
        cam.lat = clampLat(fl.fromLat + (fl.toLat - fl.fromLat) * e, 90);
        cam.zoom = computeCameraFlightZoom(fl.fromZoom, fl.toZoom, p, fl.angleDeg);
        if (p >= 1) {
          cam.lon = normalizeLon(fl.toLon);
          cam.lat = clampLat(fl.toLat, 90);
          cam.zoom = fl.toZoom;
          cameraFlightRef.current = null;
          if (!prefersReducedMotion && fl.rippleOnArrive) {
            const rv =
              fl.rippleVec ||
              (cameraLockRef.current
                ? lonLatToVec3(cameraLockRef.current.lon, cameraLockRef.current.lat)
                : null);
            if (rv) {
              lockArriveRippleRef.current = {
                vec: rv,
                startMs: now,
              };
            }
          }
        }
      } else if (targetCamRef.current && !dragRef.current.active) {
        const tgt = targetCamRef.current;
        const dLon = shortestLonDelta(cam.lon, tgt.lon);
        const dLat = tgt.lat - cam.lat;
        const dZoom = tgt.zoom - cam.zoom;
        const k = 1 - Math.exp(-7.5 * animDt);
        if (prefersReducedMotion || (Math.abs(dLon) < 0.06 && Math.abs(dLat) < 0.06 && Math.abs(dZoom) < 0.004)) {
          cam.lon = normalizeLon(tgt.lon);
          cam.lat = clampLat(tgt.lat);
          cam.zoom = tgt.zoom;
          targetCamRef.current = null;
        } else {
          cam.lon = normalizeLon(cam.lon + dLon * k);
          cam.lat = clampLat(cam.lat + dLat * k);
          cam.zoom += dZoom * k;
        }
      } else if (!dragRef.current.active) {
        // 2. 惯性旋转衰减（保持手势拖拽跟手感）
        const vel = velRef.current;
        if (Math.abs(vel.lon) > 0.02 || Math.abs(vel.lat) > 0.02) {
          cam.lon = normalizeLon(cam.lon + vel.lon * dt);
          cam.lat = clampLat(cam.lat + vel.lat * dt);
          constrainInset();
          const damping = Math.exp(-5.2 * dt);
          vel.lon *= damping;
          vel.lat *= damping;
        } else {
          vel.lon = 0;
          vel.lat = 0;
          // 3. 自动慢转 + 地区轮番优雅展开/收回（0.75x 整体放慢，S-curve 球面插值 + 区域摆渡防空大洋 + 呼吸拉远）
          if (autoRotateRef.current && !suspendAutoRotateRef.current) {
            const stops = tourStopsRef.current;
            const uniqueTotal = tourUniqueTotalRef.current;
            const tm = tourMetaRef.current;
            if (curAutoTour && !compact && stops.length > 0) {
              const safeIdx = tm.stopIndex % stops.length;
              tm.stopIndex = safeIdx;
              const entry = stops[safeIdx];
              const stop = entry.node;
              const nextEntry = stops[(safeIdx + 1) % stops.length];
              tm.elapsed += dt;

              if (tm.phase === 'cruise') {
                if (!tm.cruiseInit) {
                  const nextDelta = nextEntry
                    ? shortestLonDelta(stop.item.lon, nextEntry.node.item.lon)
                    : 1;
                  const driftSign = nextDelta < -0.5 ? -1 : 1;
                  // 顺势微偏经度（±6°），为展开浮窗留出舒适呼吸空间且不与运动方向拧巴
                  const goalLon = normalizeLon(stop.item.lon + 6 * driftSign);
                  const goalLat = clampLat(Math.max(-30, Math.min(40, stop.item.lat * 0.72)));
                  const goalZoom = fitOverview ? 1 : Math.max(1.25, Math.min(2.35, tourFocusZoomRef.current));
                  const angDeg =
                    greatCircleAngle({ lon: cam.lon, lat: cam.lat }, { lon: goalLon, lat: goalLat }) *
                    (180 / Math.PI);
                  tm.fromLon = cam.lon;
                  tm.fromLat = cam.lat;
                  tm.fromZoom = cam.zoom;
                  tm.goalLon = goalLon;
                  tm.goalLat = goalLat;
                  tm.goalZoom = goalZoom;
                  tm.cruiseAngleDeg = angDeg;
                  tm.driftSign = driftSign;
                  tm.cruiseDur =
                    angDeg < 8 && Math.abs(goalZoom - cam.zoom) < 0.15
                      ? 0.55 * GLOBE_DURATION_SCALE
                      : Math.max(
                          TOUR_MIN_CRUISE_SEC,
                          Math.min(
                            TOUR_MAX_CRUISE_SEC,
                            (1.15 + angDeg * 0.015) * GLOBE_DURATION_SCALE
                          )
                        );
                  tm.elapsed = 0;
                  tm.cruiseInit = true;
                }

                const p = prefersReducedMotion ? 1 : Math.min(1, tm.elapsed / Math.max(0.2, tm.cruiseDur));
                const e = easeInOutCubic(p);
                const dLonTotal = shortestLonDelta(tm.fromLon, tm.goalLon);
                // 长距跨洋飞行中段轻微呼吸拉远（最多 -0.14），俯瞰骨干弧线再优雅推近落点
                const breatheAmp =
                  tm.cruiseAngleDeg > 22
                    ? Math.min(0.14, ((tm.cruiseAngleDeg - 22) / 95) * 0.14)
                    : 0;
                const breathe = -breatheAmp * Math.sin(Math.PI * p);

                cam.lon = normalizeLon(tm.fromLon + dLonTotal * e);
                cam.lat = clampLat(tm.fromLat + (tm.goalLat - tm.fromLat) * e);
                cam.zoom = Math.max(0.95, tm.fromZoom + (tm.goalZoom - tm.fromZoom) * e + breathe);
                tm.cardAlpha = Math.max(0, tm.cardAlpha - animDt * 3.4);

                if (p >= 1 && stop.item.tooltipHtml) {
                  tm.phase = 'dwell';
                  tm.elapsed = 0;
                  tm.cruiseInit = false;
                  tm.activeNodeId = stop.item.id;
                  tm.activeArcId = stop.item.arcId || '';
                  tm.cardOpen = true;
                  const bNow = makeCameraBasis(cam.lon, cam.lat);
                  const [rx, ry] = rotateVec3(stop.vec[0], stop.vec[1], stop.vec[2], bNow);
                  const w0 = boxSize.w;
                  const h0 = boxSize.h;
                  const r0 = calcGlobeBaseRadius(w0, h0, compact) * cam.zoom;
                  const sx0 = w0 * 0.5 + rx * r0;
                  const sy0 = h0 * 0.5 - ry * r0;
                  const initW =
                    w0 > 0 && w0 < 460
                      ? Math.min(244, Math.max(172, w0 - 24))
                      : tourCardSizeRef.current.w || 312;
                  const initH =
                    w0 > 0 && w0 < 460 ? 108 : tourCardSizeRef.current.h || 148;
                  const { avoidRect, labelRect, dotR } = resolveNodeAvoid(
                    stop.item,
                    sx0,
                    sy0,
                    w0 * 0.5,
                    r0
                  );
                  const placed = computeTourCardBox(
                    sx0,
                    sy0,
                    w0,
                    h0,
                    initW,
                    initH,
                    avoidRect,
                    labelRect,
                    dotR
                  );
                  setTourCard({
                    id: stop.item.id,
                    arcId: stop.item.arcId,
                    label: stop.item.label || '',
                    color: stop.item.color,
                    html: stop.item.tooltipHtml,
                    index: entry.uniqueIndex,
                    total: uniqueTotal,
                    open: true,
                    x: placed.left,
                    y: placed.top,
                    originX: placed.originX,
                    originY: placed.originY,
                  });
                }
              } else if (tm.phase === 'dwell') {
                // 展开停留期间停止微移 cam.lon，保持视角稳定聚焦当前线路，命中双层离屏静态缓存
                tm.cardAlpha = prefersReducedMotion ? 1 : Math.min(1, tm.cardAlpha + animDt * 3.0);
                if (tm.elapsed >= TOUR_DWELL_SEC && stops.length > 1) {
                  tm.phase = 'collapse';
                  tm.elapsed = 0;
                  tm.cardOpen = false;
                  setTourCard((prev) => (prev ? { ...prev, open: false } : null));
                }
              } else {
                // 收回阶段顺势轻推，无缝衔接下一站 S-curve 运镜
                if (!prefersReducedMotion) cam.lon = normalizeLon(cam.lon + 3.2 * tm.driftSign * animDt);
                tm.cardAlpha = prefersReducedMotion ? 0 : Math.max(0, tm.cardAlpha - animDt * 3.2);
                if (prefersReducedMotion || tm.elapsed >= TOUR_COLLAPSE_SEC) {
                  tm.phase = 'cruise';
                  tm.elapsed = 0;
                  tm.cruiseInit = false;
                  tm.activeNodeId = '';
                  tm.activeArcId = '';
                  tm.stopIndex = (safeIdx + 1) % stops.length;
                }
              }
            } else {
              cam.lon = normalizeLon(cam.lon + 5.2 * animDt);
            }
          }
        }
      }

      const w = boxSize.w;
      const h = boxSize.h;

      // 精确判断相机本帧是否处于运动态（autoTour 的 dwell 停留阶段与弹窗挂起态已停转，归类为静止以命中离屏缓存）
      const autoRotActive = autoRotateRef.current && !suspendAutoRotateRef.current;
      const isTourNow =
        autoRotActive && curAutoTour && !compact && tourStopsRef.current.length > 0;
      const isTourMoving = isTourNow && tourMetaRef.current.phase !== 'dwell';
      const isSlowSpinning = autoRotActive && !isTourNow;
      // 计算切源飞线柔和渐显系数（0.18 -> 1.0，播完即清空恢复静态离屏缓存）
      let arcRevealMul = 1;
      if (arcRevealRef.current && !prefersReducedMotion) {
        const rv = arcRevealRef.current;
        const rp = Math.min(1, Math.max(0, (now - rv.startMs) / Math.max(1, rv.durationMs)));
        if (rp >= 1) {
          arcRevealRef.current = null;
        } else {
          arcRevealMul = 0.18 + 0.82 * easeInOutCubic(rp);
        }
      } else {
        arcRevealRef.current = null;
      }

      const ia = insetAnimRef.current;
      if (ia.active) {
        const ip = prefersReducedMotion ? 1 : (now - ia.startMs) / Math.max(1, ia.durationMs);
        if (ip >= 1) {
          ia.curR = ia.toR;
          ia.curT = ia.toT;
          ia.curB = ia.toB;
          ia.active = false;
        } else if (ip >= 0) {
          const ie = easeSplitBezier(ip);
          ia.curR = ia.fromR + (ia.toR - ia.fromR) * ie;
          ia.curT = ia.fromT + (ia.toT - ia.fromT) * ie;
          ia.curB = ia.fromB + (ia.toB - ia.fromB) * ie;
        }
      }
      const curInsetR = Math.min(Math.max(0, w - 220), Math.max(0, ia.curR));
      // Small landscape stages can have less than 160px left between the floating controls.
      const maxVerticalInset = Math.max(0, h - 40);
      const curInsetT = Math.min(maxVerticalInset, Math.max(0, ia.curT));
      const curInsetB = Math.min(maxVerticalInset - curInsetT, Math.max(0, ia.curB));
      const availW = w - curInsetR;
      const availH = h - curInsetT - curInsetB;
      const hasCustomInset = curInsetR > 0.5 || curInsetT > 0.5 || curInsetB > 0.5;
      const isInsetMoving = ia.active;

      const isCamMoving =
        dragRef.current.active ||
        cameraFlightRef.current !== null ||
        arcRevealRef.current !== null ||
        targetCamRef.current !== null ||
        isInsetMoving ||
        Math.abs(velRef.current.lon) > 0.02 ||
        Math.abs(velRef.current.lat) > 0.02 ||
        isTourMoving ||
        isSlowSpinning;

      // 锁定稳定 DPR：运动与静止永不切换 canvas.width，彻底消除 GPU Backing Store 反复重建与闪烁
      const rawDpr = window.devicePixelRatio || 1;
      const dpr = w * h > 820_000 ? Math.min(1.5, rawDpr) : Math.min(2, rawDpr);
      const targetPW = Math.round(w * dpr);
      const targetPH = Math.round(h * dpr);
      if (canvas.width !== targetPW || canvas.height !== targetPH) {
        canvas.width = targetPW;
        canvas.height = targetPH;
        staticSceneKeyRef.current = '';
      }
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

      // 按需 LOD：仅非 compact 桌面端在用户实际放大至 zoom >= 1.35 且完成 50m 加载后，
      // 于高倍率静止帧切换 50m 高精海岸线（运动/旋转或低倍率期间始终使用 110m 保障 60fps）
      const activeAtlas =
        allowHiResRef.current &&
        !isCamMoving &&
        !autoRotActive &&
        cam.zoom >= HIRES_ZOOM_THRESHOLD &&
        hiResAtlasRef.current
          ? hiResAtlasRef.current
          : atlas;

      // 地球基准半径与中心：若存在沉浸分屏或上下悬浮浮岛预留区，则动态居中缩放于有效可视区内
      const baseR = calcGlobeBaseRadius(availW, availH, compact);
      const R = baseR * cam.zoom;
      const cx = availW * 0.5;
      const cy = curInsetT + availH * 0.5 + (compact ? 2 : 0);
      const basis = makeCameraBasis(cam.lon, cam.lat);
      const { sinLon: aSinLon, cosLon: aCosLon, sinLat: aSinLat, cosLat: aCosLat } = basis;

      // A~D. 静态底图绘制函数（背景 + 海洋 + 经纬网 + 陆地 + 南极洲 + 球体轮廓）
      const drawGlobeBaseLayer = (
        tctx: CanvasRenderingContext2D,
        layerAtlas: GlobeAtlasData,
        minStepPx: number,
        gratStepPx: number
      ) => {
        tctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        tctx.globalAlpha = 1;
        tctx.setLineDash(EMPTY_DASH);

        // A. 不透明画布底色，与外层页面的背景一致
        tctx.fillStyle = light ? '#F3F6FA' : '#091523';
        tctx.fillRect(0, 0, w, h);

        // B. 海陆共用左上方的光源，随球面弧度收暗。直接填充原路径，不叠加滤镜或额外图层。
        if (!globeFill || globeFill.cx !== cx || globeFill.cy !== cy || globeFill.radius !== R) {
          const sx = cx - R * 0.28;
          const sy = cy - R * 0.36;
          const sea = tctx.createRadialGradient(sx, sy, 0, cx, cy, R);
          sea.addColorStop(0, light ? '#E6F3FA' : '#173957');
          sea.addColorStop(0.74, light ? '#D9EAF6' : '#102C47');
          sea.addColorStop(1, light ? '#C5DCEC' : '#0B1E34');
          const land = tctx.createRadialGradient(sx, sy, 0, cx, cy, R);
          land.addColorStop(0, light ? '#FFFFFF' : '#345877');
          land.addColorStop(0.74, light ? '#FAFDFF' : '#264764');
          land.addColorStop(1, light ? '#EAF2F9' : '#193550');
          globeFill = { cx, cy, radius: R, sea, land };
        }
        tctx.save();
        tctx.beginPath();
        tctx.arc(cx, cy, R, 0, Math.PI * 2);
        tctx.fillStyle = globeFill.sea;
        tctx.fill();
        tctx.clip();

        // C. 极细 30° 制图经纬网（标量展开 + 运动态亚像素抽稀）
        tctx.beginPath();
        for (let gi = 0; gi < layerAtlas.graticules.length; gi++) {
          const line = layerAtlas.graticules[gi];
          const count = line.length / 3;
          let penDown = false;
          let lastGx = 0;
          let lastGy = 0;
          for (let i = 0; i < count; i++) {
            const li = i * 3;
            const lx = line[li];
            const ly = line[li + 1];
            const lz = line[li + 2];
            const rz1 = lx * aSinLon + lz * aCosLon;
            const rz = ly * aSinLat + rz1 * aCosLat;
            if (rz >= 0) {
              const rx = lx * aCosLon - lz * aSinLon;
              const ry = ly * aCosLat - rz1 * aSinLat;
              const sx = cx + rx * R;
              const sy = cy - ry * R;
              if (!penDown) {
                tctx.moveTo(sx, sy);
                lastGx = sx;
                lastGy = sy;
                penDown = true;
              } else if (
                gratStepPx <= 0 ||
                i === count - 1 ||
                Math.abs(sx - lastGx) + Math.abs(sy - lastGy) >= gratStepPx
              ) {
                tctx.lineTo(sx, sy);
                lastGx = sx;
                lastGy = sy;
              }
            } else {
              penDown = false;
            }
          }
        }
        tctx.strokeStyle = light ? 'rgba(43, 96, 137, 0.18)' : 'rgba(137, 200, 235, 0.15)';
        tctx.lineWidth = 0.7;
        tctx.stroke();

        // D. 矢量国家陆地多边形（零 GC 分配 + 视口包围球剔除 + 亚像素抽稀 + bevel 拐角降三角扇开销）
        tctx.beginPath();
        for (let ri = 0; ri < layerAtlas.rings.length; ri++) {
          const ring = layerAtlas.rings[ri];
          if (ring.isAntarctica) continue;
          traceClippedRing(tctx, ring, basis, cx, cy, R, w, h, minStepPx);
        }
        tctx.fillStyle = globeFill.land;
        tctx.fill();
        tctx.strokeStyle = light ? 'rgba(49, 95, 136, 0.36)' : 'rgba(161, 207, 232, 0.30)';
        tctx.lineWidth = compact ? 0.5 : 0.65;
        tctx.lineJoin = 'bevel';
        tctx.stroke();

        // 南极洲（仅柔和填充，避免 50m TopoJSON 极点切缝描边）
        tctx.beginPath();
        let hasAnt = false;
        for (let ri = 0; ri < layerAtlas.rings.length; ri++) {
          const ring = layerAtlas.rings[ri];
          if (!ring.isAntarctica) continue;
          if (traceClippedRing(tctx, ring, basis, cx, cy, R, w, h, minStepPx)) hasAnt = true;
        }
        if (hasAnt) {
          tctx.fillStyle = globeFill.land;
          tctx.globalAlpha = light ? 0.85 : 0.62;
          tctx.fill();
        }

        tctx.restore();

        // 球体边缘与画布分离，避免高亮描边干扰飞线。
        tctx.beginPath();
        tctx.arc(cx, cy, R, 0, Math.PI * 2);
        tctx.strokeStyle = light ? 'rgba(49, 95, 136, 0.24)' : 'rgba(140, 205, 244, 0.36)';
        tctx.lineWidth = 1;
        tctx.stroke();
      };

      const ensureBaseCanvas = (baseKey: string): HTMLCanvasElement => {
        let baseCanvas = baseCanvasRef.current;
        if (!baseCanvas) {
          baseCanvas = document.createElement('canvas');
          baseCanvasRef.current = baseCanvas;
        }
        if (
          baseKeyRef.current !== baseKey ||
          baseCanvas.width !== targetPW ||
          baseCanvas.height !== targetPH
        ) {
          if (baseCanvas.width !== targetPW || baseCanvas.height !== targetPH) {
            baseCanvas.width = targetPW;
            baseCanvas.height = targetPH;
          }
          const bctx = baseCanvas.getContext('2d', { alpha: false }) ?? baseCanvas.getContext('2d');
          if (bctx) {
            drawGlobeBaseLayer(bctx, activeAtlas, compact ? 0.9 : 0.65, 0);
            baseKeyRef.current = baseKey;
          }
        }
        return baseCanvas;
      };

      const curPreparedArcs = preparedArcsRef.current;
      const curPreparedNodes = preparedNodesRef.current;

      // H. 3D 抬升大圆飞线弧与节点状态准备（0.75x 统一动画时钟）
      const frameId = ++frameCounterRef.current;
      const animSec = now * 0.001 * GLOBE_ANIM_SPEED;
      const pulsePhase = (now * 0.00028 * GLOBE_ANIM_SPEED) % 1;
      const curHoverId = hoverIdRef.current;
      const tmCur = tourMetaRef.current;
      const curTourNodeId = autoRotateRef.current && tmCur.cardAlpha > 0.02 ? tmCur.activeNodeId : '';
      const curTourArcId = autoRotateRef.current && tmCur.cardAlpha > 0.02 ? tmCur.activeArcId : '';
      const isTourConnectedArc = (item: GlobeArcItem): boolean =>
        Boolean(
          (curTourArcId && item.id === curTourArcId) ||
            (curTourNodeId &&
              item.endpoints &&
              (item.endpoints[0] === curTourNodeId || item.endpoints[1] === curTourNodeId))
        );
      let hasTourArcFocus = false;
      if (curTourNodeId) {
        for (let i = 0; i < curPreparedArcs.length; i++) {
          if (isTourConnectedArc(curPreparedArcs[i].item)) {
            hasTourArcFocus = true;
            break;
          }
        }
      }
      const tourDimMix = hasTourArcFocus ? tmCur.cardAlpha : 0;

      // 缓存排序结果：仅在 preparedArcs / hover / tour 焦点变化时重排（不每帧 slice().sort()）
      const sortCache = arcSortCacheRef.current;
      let sortedArcs = sortCache.sorted;
      if (
        sortCache.prepared !== curPreparedArcs ||
        sortCache.hoverId !== curHoverId ||
        sortCache.tourNodeId !== curTourNodeId ||
        sortCache.tourArcId !== curTourArcId
      ) {
        sortedArcs = curPreparedArcs.slice().sort((a, b) => {
          const aSup = Boolean(a.item.flow?.suppressAlertVisual || a.flowParams.suppressAlertVisual);
          const bSup = Boolean(b.item.flow?.suppressAlertVisual || b.flowParams.suppressAlertVisual);
          const aSev = aSup
            ? 0
            : a.flowParams.state === 'critical'
              ? 1.5
              : a.flowParams.state === 'lossy' || a.flowParams.state === 'degraded'
                ? 1
                : 0;
          const bSev = bSup
            ? 0
            : b.flowParams.state === 'critical'
              ? 1.5
              : b.flowParams.state === 'lossy' || b.flowParams.state === 'degraded'
                ? 1
                : 0;
          const aw =
            aSev +
            (a.item.highlighted ? 2 : 0) +
            (isTourConnectedArc(a.item) ? 3 : 0) +
            (a.item.id === curHoverId ? 4 : 0);
          const bw =
            bSev +
            (b.item.highlighted ? 2 : 0) +
            (isTourConnectedArc(b.item) ? 3 : 0) +
            (b.item.id === curHoverId ? 4 : 0);
          return aw - bw;
        });
        sortCache.prepared = curPreparedArcs;
        sortCache.hoverId = curHoverId;
        sortCache.tourNodeId = curTourNodeId;
        sortCache.tourArcId = curTourArcId;
        sortCache.sorted = sortedArcs;
      }
      sortedArcsRef.current = sortedArcs;

      // 缓存全局在途光点预算（上限 48）：仅当排序数组/焦点/预览模式变化时重算
      const isBackbonePreview = Boolean(
        autoRotateRef.current && curAutoTour && !compact && !cameraLockRef.current
      );
      const budgetMap = flowBudgetRef.current;
      const bk = budgetCacheKeyRef.current;
      if (
        bk.sorted !== sortedArcs ||
        bk.hoverId !== curHoverId ||
        bk.tourNodeId !== curTourNodeId ||
        bk.tourArcId !== curTourArcId ||
        bk.isBackbonePreview !== isBackbonePreview ||
        bk.reducedMotion !== prefersReducedMotion
      ) {
        budgetMap.clear();
        if (!prefersReducedMotion) {
          const manyArcs = sortedArcs.length > 24;
          let remainingBudget = GLOBAL_PACKET_BUDGET;
          for (let i = sortedArcs.length - 1; i >= 0; i--) {
            const pa = sortedArcs[i];
            if (pa.item.animated === false || pa.showOutageMarker) continue;
            const fp = pa.flowParams;
            if (pa.item.dashed && fp.state !== 'outage') continue;
            if (budgetMap.has(pa.flowKey)) continue;
            const isHov = pa.item.id === curHoverId;
            const isTourArc = isTourConnectedArc(pa.item);
            const isHi = Boolean(pa.item.highlighted || isHov || isTourArc);
            let desired = fp.useLegacy ? 1 : fp.packets;
            if (!fp.useLegacy && !isHi) {
              if (manyArcs) {
                desired = 1;
              } else if (isBackbonePreview && desired > 1) {
                desired = Math.max(1, Math.floor(desired * 0.5));
              }
            }
            const granted = remainingBudget > 0 ? Math.min(desired, remainingBudget) : 0;
            budgetMap.set(pa.flowKey, granted);
            remainingBudget -= granted;
          }
        }
        bk.sorted = sortedArcs;
        bk.hoverId = curHoverId;
        bk.tourNodeId = curTourNodeId;
        bk.tourArcId = curTourArcId;
        bk.isBackbonePreview = isBackbonePreview;
        bk.reducedMotion = prefersReducedMotion;
      }

      const flowRtMap = flowRuntimeRef.current;
      const defaultHeadCoreFill = light ? '#ffffff' : '#0b111d';
      const neutralProbeCol = light ? '#8E8E93' : '#98989D';

      const projectArc = (pa: PreparedArc): boolean => {
        const xyz = pa.xyz;
        const count = pa.count;
        const projX = pa.projX;
        const projY = pa.projY;
        const vis = pa.vis;
        let runLen = 0;
        let hasVisible = false;
        for (let i = 0; i < count; i++) {
          const o = i * 3;
          const x = xyz[o];
          const y = xyz[o + 1];
          const z = xyz[o + 2];
          const rx = x * aCosLon - z * aSinLon;
          const rz1 = x * aSinLon + z * aCosLon;
          const ry = y * aCosLat - rz1 * aSinLat;
          const rz = y * aSinLat + rz1 * aCosLat;
          const v = !isOccludedByGlobe(rx, ry, rz) ? 1 : 0;
          vis[i] = v;
          projX[i] = cx + rx * R;
          projY[i] = cy - ry * R;
          if (v) {
            runLen++;
            if (runLen >= 2) hasVisible = true;
          } else {
            runLen = 0;
          }
        }
        pa.hasVisibleSeg = hasVisible;
        return hasVisible;
      };

      const projectNodesInto = (out: ProjectedNodeItem[]): number => {
        let len = 0;
        for (let i = 0; i < curPreparedNodes.length; i++) {
          const pn = curPreparedNodes[i];
          const vx = pn.vec[0];
          const vy = pn.vec[1];
          const vz = pn.vec[2];
          const rz1 = vx * aSinLon + vz * aCosLon;
          const rz = vy * aSinLat + rz1 * aCosLat;
          if (rz < -0.02) continue;
          const rx = vx * aCosLon - vz * aSinLon;
          const ry = vy * aCosLat - rz1 * aSinLat;
          const edgeFade = rz < 0.08 ? Math.max(0.25, (rz + 0.02) / 0.1) : 1;
          const isHov = pn.item.id === curHoverId;
          const isTourFocus = Boolean(curTourNodeId && pn.item.id === curTourNodeId);
          const baseRadius =
            (pn.item.size ?? (compact ? 4.2 : 5)) +
            (isHov ? 1.8 : isTourFocus ? 1.7 * tmCur.cardAlpha : 0);
          const sx = cx + rx * R;
          const sy = cy - ry * R;
          const slot = out[len];
          if (slot) {
            slot.item = pn.item;
            slot.sx = sx;
            slot.sy = sy;
            slot.rz = rz;
            slot.edgeFade = edgeFade;
            slot.baseRadius = baseRadius;
            slot.isHov = isHov;
            slot.isTourFocus = isTourFocus;
          } else {
            out.push({ item: pn.item, sx, sy, rz, edgeFade, baseRadius, isHov, isTourFocus });
          }
          len++;
        }
        out.length = len;
        out.sort((a, b) => a.rz - b.rz);
        return len;
      };

      // 续帧依据当前投影中可见的动效。按整条弧线判断，光点短暂飞到背面时也能继续运动。
      let hasActiveAnim = false;
      const drawArcMainAndFlow = (
        tctx: CanvasRenderingContext2D,
        arcsList: PreparedArc[],
        opts: {
          project: boolean;
          drawStatic: boolean;
          drawDynamic: boolean;
          recordDynamic: boolean;
        }
      ) => {
        tctx.lineCap = 'round';
        tctx.lineJoin = 'round';
        let curDash: number[] = EMPTY_DASH;
        tctx.setLineDash(EMPTY_DASH);
        const setDash = (d: number[]) => {
          if (curDash !== d) {
            tctx.setLineDash(d);
            curDash = d;
          }
        };

        let seenPulseHalo = false;
        const dynOut = staticDynamicArcsRef.current;
        if (opts.recordDynamic) {
          dynOut.length = 0;
          dynamicMainLineSet.clear();
        }

        for (let arcIndex = 0; arcIndex < arcsList.length; arcIndex++) {
          const pa = arcsList[arcIndex];
          if (opts.project) {
            if (!projectArc(pa)) continue;
          } else if (!pa.hasVisibleSeg) {
            continue;
          }

          const fp = pa.flowParams;
          const isOutage = fp.state === 'outage';
          const isHov = pa.item.id === curHoverId;
          const isTourArc = isTourConnectedArc(pa.item);
          const itemBaseAlpha = pa.item.opacity ?? (light ? 0.86 : 0.84);
          const baseAlpha = !fp.useLegacy
            ? Math.min(itemBaseAlpha, fp.lineAlpha)
            : itemBaseAlpha;
          const lineWidth =
            (pa.item.width ?? (compact ? 1.4 : 1.85)) +
            (isHov ? 0.9 : isTourArc ? 0.82 * tourDimMix : 0);
          const rawAlpha = isHov
            ? isOutage
              ? 0.72
              : 1
            : isTourArc
              ? Math.min(
                  isOutage ? 0.68 : 1,
                  baseAlpha + ((isOutage ? 0.68 : 1) - baseAlpha) * tourDimMix
                )
              : tourDimMix > 0
                ? Math.max(0.14, baseAlpha * (1 - 0.66 * tourDimMix))
                : baseAlpha;
          const alpha = rawAlpha * arcRevealMul;

          const count = pa.count;
          const projX = pa.projX;
          const projY = pa.projY;
          const vis = pa.vis;

          const isSuppressed = Boolean(pa.item.flow?.suppressAlertVisual || fp.suppressAlertVisual);
          const arcBaseColor =
            isSuppressed && isAlertRedHex(pa.item.color) ? neutralProbeCol : pa.item.color;
          const hasHalo =
            !fp.useLegacy && !isSuppressed && Boolean(fp.haloColor) && fp.haloAlphaMax > 0 && alpha >= 0.16;
          const hasPulseHalo = hasHalo && !prefersReducedMotion && fp.haloPulseHz > 0;
          const minAlphaForFlow = isOutage ? 0.2 : 0.32;
          const canDrawFlow =
            pa.item.animated !== false &&
            !pa.showOutageMarker &&
            (!pa.item.dashed || isOutage) &&
            alpha >= minAlphaForFlow &&
            count >= 2;
          const granted = !prefersReducedMotion && canDrawFlow ? (budgetMap.get(pa.flowKey) ?? 0) : 0;
          const hasDynFlow =
            !prefersReducedMotion &&
            canDrawFlow &&
            granted > 0 &&
            (!fp.useLegacy || alpha >= 0.36);
          if (hasPulseHalo || hasDynFlow) hasActiveAnim = true;

          if (opts.recordDynamic) {
            if (hasPulseHalo) seenPulseHalo = true;
            if (seenPulseHalo) {
              // 该弧及之后的弧延后到动态层绘制主线，保证呼吸热晕严格位于主线之下且 Z-order 100% 一致
              dynamicMainLineSet.add(pa);
              dynOut.push(pa);
              continue;
            }
            if (hasDynFlow) {
              dynOut.push(pa);
            }
          }

          const shouldDrawMainLine =
            opts.drawStatic || (opts.drawDynamic && dynamicMainLineSet.has(pa));

          // 1. 线体底层克制热晕（仅未抑制的 degraded / critical，画在主线之下）
          if (hasHalo && shouldDrawMainLine) {
            let haloAlpha = fp.haloAlphaMin;
            if (prefersReducedMotion) {
              haloAlpha = fp.state === 'critical' ? 0.16 : fp.haloAlphaMin;
            } else if (fp.haloPulseHz > 0) {
              const wave = 0.5 + 0.5 * Math.sin(animSec * fp.haloPulseHz * Math.PI * 2);
              haloAlpha = fp.haloAlphaMin + (fp.haloAlphaMax - fp.haloAlphaMin) * wave;
            }
            const dimScale = tourDimMix > 0 && !isTourArc && !isHov ? 1 - 0.65 * tourDimMix : 1;
            setDash(EMPTY_DASH);
            tctx.strokeStyle = fp.haloColor!;
            tctx.globalAlpha = Math.max(0, Math.min(0.45, haloAlpha * dimScale));
            tctx.lineWidth = lineWidth + 3;
            strokeVisibleArc(tctx, projX, projY, vis, count);
          }

          // 2. 主线描边（线色 = Tier / 延迟色；抑制态严禁绘制异常红线）
          if (shouldDrawMainLine) {
            tctx.strokeStyle = arcBaseColor;
            tctx.globalAlpha = alpha;
            tctx.lineWidth = lineWidth;
            if (pa.item.dashed) {
              setDash(DASH_4_4);
            } else if (!pa.continuous && !fp.useLegacy && fp.lineDash) {
              setDash(fp.lineDash as number[]);
            } else {
              setDash(EMPTY_DASH);
            }
            strokeVisibleArc(tctx, projX, projY, vis, count);
            if (pa.showOutageMarker) {
              tctx.globalAlpha = Math.min(1, rawAlpha / fp.lineAlpha) * arcRevealMul;
              drawOutageMarker(tctx, pa, compact, light);
            }
          }

          // 3. 光点渲染（reduced-motion 静态头点随静态层绘制；动态光点随动态层绘制）
          if (!canDrawFlow) continue;
          const range = pa.item.segmentRange;
          const r0 = range ? range[0] : 0;
          const r1 = range ? range[1] : 1;
          const rSpan = Math.max(1e-4, r1 - r0);
          const headRadiusBase =
            Math.max(1.85, lineWidth * 0.92) +
            (fp.useLegacy || isSuppressed ? 0 : fp.headRadiusBonus);
          const headCoreFill = pa.continuous ? arcBaseColor : defaultHeadCoreFill;
          const headRingColor = pa.continuous
            ? arcBaseColor
            : isSuppressed && isOutage
              ? neutralProbeCol
              : !isSuppressed && !fp.useLegacy && fp.headColor
                ? fp.headColor
                : arcBaseColor;

          if (prefersReducedMotion) {
            if (opts.drawStatic && !fp.useLegacy) {
              const staticGlobalT = isOutage ? 0.55 : 0.7;
              if (staticGlobalT >= r0 && staticGlobalT <= r1) {
                const localT = (staticGlobalT - r0) / rSpan;
                const fIdx = localT * (count - 1);
                const i0 = Math.floor(fIdx);
                const i1 = Math.min(count - 1, i0 + 1);
                if (vis[i0] && vis[i1]) {
                  const frac = fIdx - i0;
                  const gx = projX[i0] + (projX[i1] - projX[i0]) * frac;
                  const gy = projY[i0] + (projY[i1] - projY[i0]) * frac;
                  setDash(EMPTY_DASH);
                  tctx.globalAlpha = Math.min(1, isOutage ? 0.78 : alpha + 0.12);
                  tctx.fillStyle = headCoreFill;
                  tctx.beginPath();
                  tctx.arc(gx, gy, headRadiusBase, 0, Math.PI * 2);
                  tctx.fill();
                  tctx.strokeStyle = headRingColor;
                  tctx.lineWidth = 1.45;
                  tctx.stroke();
                }
              }
            }
            continue;
          }

          if (!opts.drawDynamic || !hasDynFlow) continue;

          if (fp.useLegacy) {
            const globalT = (pulsePhase + pa.phaseOffset) % 1;
            if (!range || (globalT >= r0 && globalT <= r1)) {
              const localT = range ? (globalT - r0) / rSpan : globalT;
              const fIdx = localT * (count - 1);
              const i0 = Math.floor(fIdx);
              const i1 = Math.min(count - 1, i0 + 1);
              if (vis[i0] && vis[i1]) {
                const frac = fIdx - i0;
                const gx = projX[i0] + (projX[i1] - projX[i0]) * frac;
                const gy = projY[i0] + (projY[i1] - projY[i0]) * frac;
                setDash(EMPTY_DASH);
                if (pa.item.trail) {
                  drawSteppedTrail(
                    tctx,
                    projX,
                    projY,
                    vis,
                    count,
                    localT,
                    0.16,
                    arcBaseColor,
                    alpha,
                    lineWidth
                  );
                }
                tctx.globalAlpha = Math.min(1, alpha + 0.12);
                tctx.fillStyle = headCoreFill;
                tctx.beginPath();
                tctx.arc(gx, gy, headRadiusBase, 0, Math.PI * 2);
                tctx.fill();
                tctx.strokeStyle = arcBaseColor;
                tctx.lineWidth = 1.45;
                tctx.stroke();
              }
            }
          } else {
            // 通道分离链路感知物理动效（0.75x 统一放慢）
            let rt = flowRtMap.get(pa.flowKey);
            if (!rt) {
              rt = {
                pktPhases: new Float64Array(MAX_PACKETS_PER_ARC),
                lastArrivalMs: new Float64Array(MAX_PACKETS_PER_ARC),
                lastFrameId: -1,
                lastPackets: fp.packets,
                lastClustered: fp.clustered,
                smoothTraverseSec: fp.traverseSec,
              };
              initPacketOffsets(rt.pktPhases, fp.packets, fp.clustered, pa.phaseOffset);
              flowRtMap.set(pa.flowKey, rt);
            } else if (rt.lastPackets !== fp.packets || rt.lastClustered !== fp.clustered) {
              const anchor = rt.pktPhases[0] % 1;
              initPacketOffsets(rt.pktPhases, fp.packets, fp.clustered, anchor);
              rt.lastPackets = fp.packets;
              rt.lastClustered = fp.clustered;
            }

            if (rt.lastFrameId !== frameId) {
              rt.lastFrameId = frameId;
              rt.smoothTraverseSec +=
                (fp.traverseSec - rt.smoothTraverseSec) * Math.min(1, animDt * 3.0);
              const baseDp = animDt / Math.max(0.4, rt.smoothTraverseSec);
              const jitterAmp = fp.jitterAmp;
              const hashBase = (pa.idHash & 0xff) * 0.025;
              for (let pi = 0; pi < fp.packets; pi++) {
                let v = 1;
                if (jitterAmp > 0) {
                  const phi = pi * GOLDEN_ANGLE + hashBase;
                  v = Math.max(
                    0.25,
                    1 +
                      jitterAmp *
                        Math.sin(2.3 * animSec + phi) *
                        Math.sin(0.71 * animSec + 2 * phi)
                  );
                }
                const prevP = rt.pktPhases[pi];
                const nextP = prevP + baseDp * v;
                rt.pktPhases[pi] = nextP;
                const prevTrip = Math.floor(prevP);
                const nextTrip = Math.floor(nextP);
                if (nextTrip > prevTrip && fp.arrivalRipple) {
                  let dropped = false;
                  if (fp.probeDissolveAt !== null) {
                    dropped = true;
                  } else if (fp.dropP > 0) {
                    const h = hash32(pa.idHash ^ Math.imul(prevTrip, 0x9e3779b1) ^ pi);
                    dropped = h / 4294967296 < fp.dropP;
                  }
                  if (!dropped) {
                    rt.lastArrivalMs[pi] = now;
                  }
                }
              }
            }

            setDash(EMPTY_DASH);
            const drawCount = Math.min(granted, fp.packets);
            const showTrail = pa.item.trail !== false && fp.tailFrac > 0;
            const segTailFrac = range ? Math.min(0.95, fp.tailFrac / rSpan) : fp.tailFrac;

            for (let pi = 0; pi < drawCount; pi++) {
              const pktP = rt.pktPhases[pi];
              const trip = Math.floor(pktP);
              const globalT = pktP - trip;

              let dropU = -1;
              if (fp.probeDissolveAt !== null) {
                dropU = fp.probeDissolveAt;
              } else if (fp.dropP > 0) {
                const h = hash32(pa.idHash ^ Math.imul(trip, 0x9e3779b1) ^ pi);
                if (h / 4294967296 < fp.dropP) {
                  const hPos = hash32(h ^ 0x517cc1b7);
                  dropU = 0.35 + (hPos / 4294967296) * 0.45;
                }
              }

              let pktAlphaMul = 1;
              let pktRadiusMul = 1;
              let pktTailScale = 1;
              if (dropU >= 0) {
                if (globalT >= dropU + DISSOLVE_SPAN) continue;
                if (globalT > dropU) {
                  const dProg = (globalT - dropU) / DISSOLVE_SPAN;
                  pktAlphaMul = 1 - dProg;
                  pktRadiusMul = 1 + 0.8 * dProg;
                  pktTailScale = 1 - dProg;
                }
              }

              if (range && (globalT < r0 || globalT > r1)) continue;
              const localT = range ? (globalT - r0) / rSpan : globalT;
              const fIdx = localT * (count - 1);
              const i0 = Math.floor(fIdx);
              const i1 = Math.min(count - 1, i0 + 1);
              if (!vis[i0] || !vis[i1]) continue;

              const frac = fIdx - i0;
              const gx = projX[i0] + (projX[i1] - projX[i0]) * frac;
              const gy = projY[i0] + (projY[i1] - projY[i0]) * frac;

              if (showTrail && pktTailScale > 0.05) {
                drawSteppedTrail(
                  tctx,
                  projX,
                  projY,
                  vis,
                  count,
                  localT,
                  segTailFrac * pktTailScale,
                  arcBaseColor,
                  alpha * pktAlphaMul,
                  lineWidth
                );
              }

              const headAlpha = Math.min(1, isOutage ? 0.86 : alpha + 0.14) * pktAlphaMul;
              if (headAlpha <= 0.02) continue;
              const rHead = headRadiusBase * pktRadiusMul;
              tctx.globalAlpha = headAlpha;
              tctx.fillStyle = headCoreFill;
              tctx.beginPath();
              tctx.arc(gx, gy, rHead, 0, Math.PI * 2);
              tctx.fill();
              tctx.strokeStyle = headRingColor;
              tctx.lineWidth = isOutage ? 1.35 : 1.45;
              tctx.stroke();
            }

            // healthy / elevated / recovering 高亮弧：光点抵达目标时 320ms 小涟漪（0.75x 调速）
            const isTerminalSeg = !range || r1 >= 0.999;
            if (
              fp.arrivalRipple &&
              isTerminalSeg &&
              (pa.item.highlighted || isHov || isTourArc) &&
              vis[count - 1]
            ) {
              const ex = projX[count - 1];
              const ey = projY[count - 1];
              for (let pi = 0; pi < drawCount; pi++) {
                const arrAt = rt.lastArrivalMs[pi];
                if (arrAt <= 0) continue;
                const age = now - arrAt;
                if (age >= 0 && age < ARRIVAL_RIPPLE_MS) {
                  const ap = age / ARRIVAL_RIPPLE_MS;
                  tctx.beginPath();
                  tctx.arc(ex, ey, 2 + ap * 4, 0, Math.PI * 2);
                  tctx.strokeStyle = headRingColor;
                  tctx.globalAlpha = 0.32 * (1 - ap);
                  tctx.lineWidth = 1.1;
                  tctx.stroke();
                }
              }
            }
          }
        }
        setDash(EMPTY_DASH);
        tctx.globalAlpha = 1;
      };

      const drawDynamicNodeEffects = (
        tctx: CanvasRenderingContext2D,
        pNodes: ProjectedNodeItem[]
      ) => {
        const ripple = (now * 0.00075 * GLOBE_ANIM_SPEED) % 1;
        let curDash: number[] = EMPTY_DASH;
        for (let i = 0; i < pNodes.length; i++) {
          const pn = pNodes[i];
          if (!prefersReducedMotion && (pn.item.pulse || pn.isTourFocus)) {
            hasActiveAnim = true;
            const nodeRipple =
              pn.item.pulseHz && pn.item.pulseHz > 0
                ? (now * 0.001 * pn.item.pulseHz * GLOBE_ANIM_SPEED) % 1
                : ripple;
            const r1 = pn.baseRadius + 2.5 + nodeRipple * (compact ? 7 : 12);
            const focusScale = pn.item.pulse ? 1 : tmCur.cardAlpha;
            const a1 = (1 - nodeRipple) * (light ? 0.34 : 0.42) * pn.edgeFade * focusScale;
            if (curDash !== EMPTY_DASH) {
              tctx.setLineDash(EMPTY_DASH);
              curDash = EMPTY_DASH;
            }
            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, r1, 0, Math.PI * 2);
            tctx.strokeStyle = pn.item.statusRingColor || pn.item.color;
            tctx.globalAlpha = a1;
            tctx.lineWidth = pn.isTourFocus ? 1.3 : 1.1;
            tctx.stroke();
          }

          // 实时同步预览展开卡片的球面投影位置（差量写 DOM，静止帧零 style mutation）
          if (pn.isTourFocus && tourCardRef.current) {
            const cardEl = tourCardRef.current;
            const cw = tourCardSizeRef.current.w || (w < 460 ? Math.min(244, Math.max(172, w - 24)) : 312);
            const ch = tourCardSizeRef.current.h || (w < 460 ? 108 : 148);
            const { avoidRect, labelRect, dotR } = resolveNodeAvoid(pn.item, pn.sx, pn.sy, cx, R);
            const placed = computeTourCardBox(pn.sx, pn.sy, w, h, cw, ch, avoidRect, labelRect, dotR);
            const nextTransform = `translate3d(${placed.left.toFixed(1)}px, ${placed.top.toFixed(1)}px, 0)`;
            const nextOrigin = `${placed.originX} ${placed.originY}`;
            if (lastTourCardEl !== cardEl || lastTourCardTransformRef.current !== nextTransform) {
              cardEl.style.transform = nextTransform;
              lastTourCardTransformRef.current = nextTransform;
            }
            if (lastTourCardEl !== cardEl || lastTourCardOriginRef.current !== nextOrigin) {
              const inner = cardEl.firstElementChild as HTMLElement | null;
              if (inner) {
                inner.style.transformOrigin = nextOrigin;
              }
              lastTourCardOriginRef.current = nextOrigin;
            }
            lastTourCardEl = cardEl;
            tmCur.anchorSx = pn.sx;
            tmCur.anchorSy = pn.sy;
            tmCur.cardAx = placed.ax;
            tmCur.cardAy = placed.ay;

            const leaderLenSq =
              (placed.ax - placed.startX) * (placed.ax - placed.startX) +
              (placed.ay - placed.startY) * (placed.ay - placed.startY);
            if (pn.rz > 0.06 && tmCur.cardAlpha > 0.05 && leaderLenSq >= 9) {
              tctx.beginPath();
              tctx.moveTo(placed.startX, placed.startY);
              tctx.lineTo(placed.ax, placed.ay);
              tctx.strokeStyle = pn.item.color;
              tctx.globalAlpha = 0.42 * tmCur.cardAlpha * pn.edgeFade;
              tctx.lineWidth = 1.1;
              if (curDash !== DASH_25_25) {
                tctx.setLineDash(DASH_25_25);
                curDash = DASH_25_25;
              }
              tctx.stroke();
              tctx.setLineDash(EMPTY_DASH);
              curDash = EMPTY_DASH;
              tctx.beginPath();
              tctx.arc(placed.ax, placed.ay, 2.2, 0, Math.PI * 2);
              tctx.fillStyle = pn.item.color;
              tctx.globalAlpha = 0.72 * tmCur.cardAlpha * pn.edgeFade;
              tctx.fill();
            }
          }
        }
        if (curDash !== EMPTY_DASH) {
          tctx.setLineDash(EMPTY_DASH);
        }
        tctx.globalAlpha = 1;
      };

      const drawStaticNodesAndLabels = (
        tctx: CanvasRenderingContext2D,
        pNodes: ProjectedNodeItem[]
      ) => {
        const hitNodes = hitNodesRef.current;
        hitNodes.length = 0;
        let curDash: number[] = EMPTY_DASH;
        tctx.setLineDash(EMPTY_DASH);

        for (let i = 0; i < pNodes.length; i++) {
          const pn = pNodes[i];
          const edgeFade = pn.edgeFade;
          const baseRadius = pn.baseRadius;
          const isHov = pn.isHov;

          // 节点外围静态健康状态环（critical / outage 红环等；healthy 零新增）
          if (pn.item.statusRingColor) {
            const ringR = pn.item.gateway ? baseRadius + 5.6 : baseRadius + 2.9;
            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, ringR, 0, Math.PI * 2);
            tctx.strokeStyle = pn.item.statusRingColor;
            tctx.globalAlpha = edgeFade * 0.88;
            tctx.lineWidth = 1.45;
            tctx.stroke();
          }

          // 扁平节点填充与细描边（零 save/restore）
          tctx.globalAlpha = edgeFade;
          tctx.fillStyle = pn.item.color;

          if (pn.item.hollow) {
            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, baseRadius + 1.35, 0, Math.PI * 2);
            tctx.fillStyle = light ? 'rgba(248, 250, 252, 0.92)' : 'rgba(11, 17, 29, 0.90)';
            tctx.fill();

            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, baseRadius, 0, Math.PI * 2);
            tctx.fillStyle = light ? '#ffffff' : '#0d1526';
            tctx.fill();
            tctx.strokeStyle = pn.item.color;
            tctx.lineWidth = pn.item.borderWidth ?? (isHov || pn.item.highlighted ? 2.15 : 1.85);
            tctx.stroke();

            if (isHov) {
              tctx.beginPath();
              tctx.arc(pn.sx, pn.sy, baseRadius + 3.0, 0, Math.PI * 2);
              tctx.strokeStyle = pn.item.color;
              tctx.globalAlpha = edgeFade * 0.42;
              tctx.lineWidth = 1.1;
              tctx.stroke();
            }
          } else if (pn.item.gateway) {
            const outerR = baseRadius + 3.4;
            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, outerR + 1.5, 0, Math.PI * 2);
            tctx.fillStyle = light ? 'rgba(248, 250, 252, 0.94)' : 'rgba(11, 17, 29, 0.92)';
            tctx.fill();

            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, outerR, 0, Math.PI * 2);
            tctx.fillStyle = light ? '#ffffff' : '#0f172a';
            tctx.fill();
            tctx.strokeStyle = pn.item.color;
            tctx.lineWidth = isHov ? 2.3 : 1.95;
            tctx.stroke();

            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, Math.max(3.6, baseRadius - 0.6), 0, Math.PI * 2);
            tctx.fillStyle = pn.item.color;
            tctx.fill();

            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, 1.45, 0, Math.PI * 2);
            tctx.fillStyle = light ? '#ffffff' : '#0b111d';
            tctx.fill();
          } else if (pn.item.shape === 'diamond') {
            const d = baseRadius * 1.22;
            tctx.beginPath();
            tctx.moveTo(pn.sx, pn.sy - d);
            tctx.lineTo(pn.sx + d, pn.sy);
            tctx.lineTo(pn.sx, pn.sy + d);
            tctx.lineTo(pn.sx - d, pn.sy);
            tctx.closePath();
            tctx.fill();
            tctx.strokeStyle = pn.item.borderColor || (light ? '#ffffff' : '#0e1422');
            tctx.lineWidth = pn.item.borderWidth ?? 1.5;
            tctx.stroke();
          } else {
            tctx.beginPath();
            tctx.arc(pn.sx, pn.sy, baseRadius, 0, Math.PI * 2);
            tctx.fill();
            tctx.strokeStyle = pn.item.borderColor || (light ? '#ffffff' : '#0e1422');
            tctx.lineWidth = pn.item.borderWidth ?? (pn.item.highlighted || isHov ? 2 : 1.5);
            tctx.stroke();
            if (isHov && !pn.item.pulse) {
              tctx.beginPath();
              tctx.arc(pn.sx, pn.sy, baseRadius + 2.5, 0, Math.PI * 2);
              tctx.strokeStyle = pn.item.color;
              tctx.globalAlpha = edgeFade * 0.45;
              tctx.lineWidth = 1;
              tctx.stroke();
            }
          }

          hitNodes.push({
            item: pn.item,
            sx: pn.sx,
            sy: pn.sy,
            radius: Math.max(10, baseRadius + 6),
            rz: pn.rz,
          });
        }

        // J. 智能防重叠节点标签（复用缓冲 + 追踪 curFont/curDash，零 save/restore）
        const labelNodes = labelNodesBufRef.current;
        labelNodes.length = 0;
        for (let i = 0; i < pNodes.length; i++) {
          const pn = pNodes[i];
          if (pn.item.label && pn.rz >= 0.04) {
            labelNodes.push(pn);
          }
        }
        labelNodes.sort((a, b) => {
          const pa =
            (a.item.id === curHoverId ? 100 : 0) +
            (a.item.id === curTourNodeId ? 85 : 0) +
            (a.item.priority ?? 0) +
            (a.item.highlighted ? 20 : 0);
          const pb =
            (b.item.id === curHoverId ? 100 : 0) +
            (b.item.id === curTourNodeId ? 85 : 0) +
            (b.item.priority ?? 0) +
            (b.item.highlighted ? 20 : 0);
          if (pa !== pb) return pb - pa;
          return b.rz - a.rz;
        });

        const placedBoxes = placedBoxesBufRef.current;
        const nodeLabelRects = nodeLabelRectsRef.current;
        const hoveredRect = nodeLabelRects.get(curHoverId);
        nodeLabelRects.clear();
        let placedLen = 0;
        const fontSize = compact ? 9.5 : 10.5;
        const fontRegular = `600 ${fontSize}px ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace`;
        const fontGateway = `700 ${fontSize}px ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace`;
        const fontWaypoint = `600 ${Math.max(8.5, fontSize - 1)}px ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace`;
        const fontMTR = `700 ${compact ? 8.5 : 9}px ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace`;
        const mtrGap = compact ? 2 : 3;
        const mtrWidth = globeMTRLabelWidth(compact);
        let curFont = fontRegular;
        tctx.font = curFont;
        tctx.textBaseline = 'middle';
        const twCache = textWidthCacheRef.current;

        for (let i = 0; i < labelNodes.length; i++) {
          const pn = labelNodes[i];
          const text = pn.item.label!;
          const isSrc =
            pn.item.labelTone === 'source' ||
            (pn.item.labelTone === undefined && Boolean(pn.item.pulse));
          const isGatewayTag = pn.item.labelTone === 'gateway';
          const isWaypointTag = pn.item.labelTone === 'waypoint';
          const isHi = Boolean(
            pn.item.highlighted ||
              pn.item.id === curHoverId ||
              pn.item.id === curTourNodeId ||
              isSrc ||
              isGatewayTag
          );
          const fontStr = isWaypointTag
            ? fontWaypoint
            : isGatewayTag
              ? fontGateway
              : fontRegular;
          if (curFont !== fontStr) {
            tctx.font = fontStr;
            curFont = fontStr;
          }
          const twKey = `${fontStr}|${text}`;
          let textW = twCache.get(twKey);
          if (textW === undefined) {
            textW = tctx.measureText(text).width;
            if (twCache.size > 512) twCache.clear();
            twCache.set(twKey, textW);
          }
          const padX = isWaypointTag ? 4 : isGatewayTag ? 6 : compact ? 4 : 5;
          const hasMTR = showsMTRBadge(pn.item);
          const labelW = textW + padX * 2;
          const boxW = labelW + (hasMTR ? mtrWidth : 0);
          const boxH = isWaypointTag ? 15 : isGatewayTag ? 18 : compact ? 15 : 17;
          const r = (pn.item.size ?? 5) + (pn.item.gateway ? 8 : 5);

          const pref = pn.item.labelPosition || (pn.sx > cx + R * 0.52 ? 'left' : 'right');
          let cn = 0;
          candPos[cn++] = pref;
          if (pref !== 'top') candPos[cn++] = 'top';
          if (pref !== 'bottom') candPos[cn++] = 'bottom';
          if (pref !== 'right') candPos[cn++] = 'right';
          if (pref !== 'left') candPos[cn++] = 'left';
          for (let ci = 0; ci < cn; ci++) {
            const pos = candPos[ci];
            if (pos === 'right') {
              candBx[ci] = pn.sx + r;
              candBy[ci] = pn.sy - boxH * 0.5;
            } else if (pos === 'left') {
              candBx[ci] = pn.sx - r - boxW;
              candBy[ci] = pn.sy - boxH * 0.5;
            } else if (pos === 'top') {
              candBx[ci] = pn.sx - boxW * 0.5;
              candBy[ci] = pn.sy - r - boxH;
            } else {
              candBx[ci] = pn.sx - boxW * 0.5;
              candBy[ci] = pn.sy + r;
            }
          }
          if (hasMTR) {
            const offset = r * 0.75;
            candBx[cn] = candBx[cn + 1] = pn.sx + offset;
            candBx[cn + 2] = candBx[cn + 3] = pn.sx - offset - boxW;
            candBy[cn] = candBy[cn + 2] = pn.sy - offset - boxH;
            candBy[cn + 1] = candBy[cn + 3] = pn.sy + offset;
            cn += 4;
            // 悬停会提高绘制优先级。先尝试原位置，避免标签突然跳离指针导致点击落空。
            if (pn.isHov && hoveredRect && Math.abs(hoveredRect.right - hoveredRect.left - boxW) < 0.5) {
              candBx[cn] = candBx[0];
              candBy[cn] = candBy[0];
              cn++;
              candBx[0] = pn.sx + hoveredRect.left - hoveredRect.sx;
              candBy[0] = pn.sy + hoveredRect.top - hoveredRect.sy;
            }
          }

          let chosenBx = 0;
          let chosenBy = 0;
          let found = false;
          const labelMaxX = availW - 4;
          const labelMinY = curInsetT > 24 ? Math.max(4, curInsetT - 8) : 4;
          const labelMaxY = curInsetB > 24 ? Math.min(h - 4, h - curInsetB + 8) : h - 4;
          for (let ci = 0; ci < cn; ci++) {
            const bx = candBx[ci];
            const by = candBy[ci];
            if (bx < 4 || bx + boxW > labelMaxX || by < labelMinY || by + boxH > labelMaxY) continue;
            let overlaps = false;
            for (let bi = 0; bi < placedLen; bi++) {
              const b = placedBoxes[bi];
              if (!(bx + boxW + 2 < b.x1 || bx - 2 > b.x2 || by + boxH + 1 < b.y1 || by - 1 > b.y2)) {
                overlaps = true;
                break;
              }
            }
            if (hasMTR && !overlaps) {
              // 组合标签有独立点击热区，优先避开邻近节点的圆点。
              for (let ni = 0; ni < pNodes.length; ni++) {
                const other = pNodes[ni];
                if (other === pn) continue;
                const clearance = other.baseRadius + 2;
                if (other.sx + clearance >= bx && other.sx - clearance <= bx + boxW &&
                    other.sy + clearance >= by && other.sy - clearance <= by + boxH) {
                  overlaps = true;
                  break;
                }
              }
            }
            if (!overlaps) {
              chosenBx = bx;
              chosenBy = by;
              found = true;
              break;
            }
          }
          if (!found && isHi) {
            chosenBx = Math.max(4, Math.min(Math.max(4, labelMaxX - boxW), candBx[0]));
            chosenBy = Math.max(labelMinY, Math.min(Math.max(labelMinY, labelMaxY - boxH), candBy[0]));
            found = true;
          }
          if (!found) continue;

          const bSlot = placedBoxes[placedLen];
          if (bSlot) {
            bSlot.x1 = chosenBx;
            bSlot.y1 = chosenBy;
            bSlot.x2 = chosenBx + boxW;
            bSlot.y2 = chosenBy + boxH;
          } else {
            placedBoxes.push({
              x1: chosenBx,
              y1: chosenBy,
              x2: chosenBx + boxW,
              y2: chosenBy + boxH,
            });
          }
          placedLen++;
          nodeLabelRects.set(pn.item.id, {
            left: chosenBx,
            top: chosenBy,
            right: chosenBx + boxW,
            bottom: chosenBy + boxH,
            sx: pn.sx,
            sy: pn.sy,
          });

          const fade = pn.rz < 0.14 ? Math.max(0.35, (pn.rz - 0.04) / 0.1) : 1;
          tctx.globalAlpha = fade;
          drawRoundedRect(tctx, chosenBx, chosenBy, labelW, boxH, 4);
          if (isSrc) {
            tctx.fillStyle = light ? '#7c3aed' : '#8b5cf6';
            tctx.fill();
            tctx.fillStyle = '#ffffff';
          } else if (isGatewayTag) {
            const cLower = pn.item.color.toLowerCase();
            tctx.fillStyle = light && cLower === '#d97706' ? '#b45309' : pn.item.color;
            tctx.fill();
            if (curDash !== EMPTY_DASH) {
              tctx.setLineDash(EMPTY_DASH);
              curDash = EMPTY_DASH;
            }
            tctx.strokeStyle = light ? 'rgba(255, 255, 255, 0.85)' : 'rgba(11, 17, 29, 0.72)';
            tctx.lineWidth = 1;
            tctx.stroke();
            tctx.fillStyle = light ? '#ffffff' : '#0b111d';
          } else if (isWaypointTag) {
            tctx.fillStyle = light ? 'rgba(255, 255, 255, 0.92)' : 'rgba(14, 33, 57, 0.92)';
            tctx.fill();
            tctx.strokeStyle = isHi
              ? pn.item.color
              : light
                ? 'rgba(48, 82, 117, 0.25)'
                : 'rgba(163, 195, 226, 0.36)';
            tctx.lineWidth = isHi ? 0.95 : 0.7;
            if (curDash !== DASH_2_15) {
              tctx.setLineDash(DASH_2_15);
              curDash = DASH_2_15;
            }
            tctx.stroke();
            tctx.fillStyle = light ? '#324961' : '#C7D7E8';
          } else {
            tctx.fillStyle = light ? 'rgba(255, 255, 255, 0.97)' : 'rgba(9, 21, 35, 0.94)';
            tctx.fill();
            if (curDash !== EMPTY_DASH) {
              tctx.setLineDash(EMPTY_DASH);
              curDash = EMPTY_DASH;
            }
            tctx.strokeStyle = isHi
              ? pn.item.color
              : light
                ? 'rgba(48, 82, 117, 0.19)'
                : 'rgba(163, 195, 226, 0.32)';
            tctx.lineWidth = isHi ? 1.1 : 0.75;
            tctx.stroke();
            tctx.fillStyle = light ? '#0E2139' : '#EFF4FC';
          }
          tctx.fillText(text, chosenBx + padX, chosenBy + boxH * 0.5 + 0.5);
          if (hasMTR) {
            const badgeX = chosenBx + labelW + mtrGap;
            const badgeW = mtrWidth - mtrGap;
            drawRoundedRect(tctx, badgeX, chosenBy + 1.5, badgeW, boxH - 3, 3.5);
            tctx.fillStyle = light ? '#176994' : '#91d4fa';
            tctx.fill();
            tctx.fillStyle = light ? '#ffffff' : '#0d2b42';
            tctx.font = curFont = fontMTR;
            tctx.textAlign = 'center';
            tctx.fillText('MTR', badgeX + badgeW * 0.5, chosenBy + boxH * 0.5 + 0.5, badgeW - 4);
            tctx.textAlign = 'start';
          }
        }
        if (curDash !== EMPTY_DASH) {
          tctx.setLineDash(EMPTY_DASH);
        }
        tctx.globalAlpha = 1;
      };

      const isTourFading = Boolean(
        curTourNodeId && tmCur.cardAlpha > 0.005 && tmCur.cardAlpha < 0.995
      );
      const canUseStaticCache = !isCamMoving && !isTourFading;

      if (canUseStaticCache) {
        // 静止稳态（回国地球 / 暂停自转 / 锁源 / dwell 停留）：双层离屏静态场景缓存
        // staticBackCanvas(底图+静态弧线) + 每帧动态层(光点/尾迹/脉冲/引导虚线) + staticFrontCanvas(静态节点+标签)
        const baseKey = `${cam.lon.toFixed(4)}|${cam.lat.toFixed(4)}|${cam.zoom.toFixed(4)}|${targetPW}|${targetPH}|${light ? 1 : 0}|${compact ? 1 : 0}|${activeAtlas.detail}${hasCustomInset ? `|i${Math.round(curInsetR)},${Math.round(curInsetT)},${Math.round(curInsetB)}` : ''}|s`;
        const alphaBucket = curTourNodeId ? (tmCur.cardAlpha >= 0.995 ? 1 : 0) : 0;
        const sceneKey = `${baseKey}|${curHoverId}|${curTourNodeId}|${curTourArcId}|${alphaBucket}|${isBackbonePreview ? 1 : 0}|${prefersReducedMotion ? 1 : 0}`;

        let sbCanvas = staticBackCanvasRef.current;
        if (!sbCanvas) {
          sbCanvas = document.createElement('canvas');
          staticBackCanvasRef.current = sbCanvas;
        }
        let sfCanvas = staticFrontCanvasRef.current;
        if (!sfCanvas) {
          sfCanvas = document.createElement('canvas');
          staticFrontCanvasRef.current = sfCanvas;
        }

        const cacheHit =
          staticSceneKeyRef.current === sceneKey &&
          staticSceneArcsRef.current === curPreparedArcs &&
          staticSceneNodesRef.current === curPreparedNodes &&
          sbCanvas.width === targetPW &&
          sbCanvas.height === targetPH &&
          sfCanvas.width === targetPW &&
          sfCanvas.height === targetPH;

        if (!cacheHit) {
          const baseCanvas = ensureBaseCanvas(baseKey);
          if (sbCanvas.width !== targetPW || sbCanvas.height !== targetPH) {
            sbCanvas.width = targetPW;
            sbCanvas.height = targetPH;
          }
          if (sfCanvas.width !== targetPW || sfCanvas.height !== targetPH) {
            sfCanvas.width = targetPW;
            sfCanvas.height = targetPH;
          }
          const sbctx = sbCanvas.getContext('2d', { alpha: false }) ?? sbCanvas.getContext('2d');
          const sfctx = sfCanvas.getContext('2d');
          if (sbctx && sfctx) {
            sbctx.setTransform(1, 0, 0, 1, 0, 0);
            sbctx.drawImage(baseCanvas, 0, 0);
            sbctx.setTransform(dpr, 0, 0, dpr, 0, 0);
            drawArcMainAndFlow(sbctx, sortedArcs, {
              project: true,
              drawStatic: true,
              drawDynamic: false,
              recordDynamic: true,
            });

            sfctx.setTransform(1, 0, 0, 1, 0, 0);
            sfctx.clearRect(0, 0, targetPW, targetPH);
            sfctx.setTransform(dpr, 0, 0, dpr, 0, 0);
            projectNodesInto(staticProjectedNodesRef.current);
            drawStaticNodesAndLabels(sfctx, staticProjectedNodesRef.current);

            staticSceneKeyRef.current = sceneKey;
            staticSceneArcsRef.current = curPreparedArcs;
            staticSceneNodesRef.current = curPreparedNodes;
          }
        }

        // 1) Blit 静态底图 + 静态弧线
        ctx.setTransform(1, 0, 0, 1, 0, 0);
        ctx.globalAlpha = 1;
        ctx.drawImage(sbCanvas, 0, 0);
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

        // 2) 仅绘制动态弧线（呼吸热晕/流动光点/4段尾迹/抵达涟漪）与节点脉冲/tour 引导虚线
        if (staticDynamicArcsRef.current.length > 0) {
          drawArcMainAndFlow(ctx, staticDynamicArcsRef.current, {
            project: false,
            drawStatic: false,
            drawDynamic: true,
            recordDynamic: false,
          });
        }
        drawDynamicNodeEffects(ctx, staticProjectedNodesRef.current);

        // 3) Blit 静态节点本体 + 防重叠标签胶囊与 fillText
        ctx.setTransform(1, 0, 0, 1, 0, 0);
        ctx.globalAlpha = 1;
        ctx.drawImage(sfCanvas, 0, 0);
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      } else {
        // 运动帧直绘 110m 矢量底图；静止但 tourCard 淡入淡出过渡帧复用 baseCanvas
        if (isCamMoving) {
          drawGlobeBaseLayer(ctx, atlas, compact ? 1.15 : 1.85, compact ? 3.5 : 4.5);
        } else {
          const baseKey = `${cam.lon.toFixed(4)}|${cam.lat.toFixed(4)}|${cam.zoom.toFixed(4)}|${targetPW}|${targetPH}|${light ? 1 : 0}|${compact ? 1 : 0}|${activeAtlas.detail}${hasCustomInset ? `|i${Math.round(curInsetR)},${Math.round(curInsetT)},${Math.round(curInsetB)}` : ''}|s`;
          const baseCanvas = ensureBaseCanvas(baseKey);
          ctx.setTransform(1, 0, 0, 1, 0, 0);
          ctx.globalAlpha = 1;
          ctx.drawImage(baseCanvas, 0, 0);
          ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        }
        // 运动/过渡帧：全量投影直绘到主 canvas（跳过离屏 staticBack/Front 二次 blit）
        // 同时使静止缓存 key 失效，确保后续切回静止（哪怕精确回到同一经纬度）必重新投影 pa.projX/projY、hitNodes 与 dynamicMainLineSet
        staticSceneKeyRef.current = '';
        dynamicMainLineSet.clear();
        drawArcMainAndFlow(ctx, sortedArcs, {
          project: true,
          drawStatic: true,
          drawDynamic: true,
          recordDynamic: false,
        });
        const pNodes = projectedNodesBufRef.current;
        projectNodesInto(pNodes);
        drawDynamicNodeEffects(ctx, pNodes);
        drawStaticNodesAndLabels(ctx, pNodes);
      }

      // 手动切源飞行抵达后的 800ms 克制确认涟漪（0.75x 调速）
      if (lockArriveRippleRef.current) {
        const lr = lockArriveRippleRef.current;
        const age = now - lr.startMs;
        if (age >= LOCK_ARRIVE_RIPPLE_MS || prefersReducedMotion) {
          lockArriveRippleRef.current = null;
        } else if (age >= 0) {
          const lvx = lr.vec[0];
          const lvy = lr.vec[1];
          const lvz = lr.vec[2];
          const lrz1 = lvx * aSinLon + lvz * aCosLon;
          const lrz = lvy * aSinLat + lrz1 * aCosLat;
          if (lrz >= -0.02) {
            const lrx = lvx * aCosLon - lvz * aSinLon;
            const lry = lvy * aCosLat - lrz1 * aSinLat;
            const lp = age / LOCK_ARRIVE_RIPPLE_MS;
            const le = 1 - Math.pow(1 - lp, 3);
            ctx.beginPath();
            ctx.arc(cx + lrx * R, cy - lry * R, 7 + le * 20, 0, Math.PI * 2);
            ctx.strokeStyle = light ? '#7c3aed' : '#a855f7';
            ctx.globalAlpha = (1 - lp) * (light ? 0.48 : 0.56);
            ctx.lineWidth = 1.6;
            ctx.stroke();
            ctx.globalAlpha = 1;
          }
        }
      }

      // 连续超时自适应保护：常规设备始终真 60fps，仅连续多帧超时才临时降 30fps，恢复后自动回升
      const drawCost = performance.now() - frameStart;
      if (!adaptiveLowFps) {
        if (drawCost > ADAPTIVE_SLOW_COST_MS) {
          slowFrameStreak++;
          if (slowFrameStreak >= ADAPTIVE_SLOW_STREAK) {
            adaptiveLowFps = true;
            slowFrameStreak = 0;
            fastFrameStreak = 0;
          }
        } else {
          slowFrameStreak = 0;
        }
      } else if (drawCost < ADAPTIVE_FAST_COST_MS) {
        fastFrameStreak++;
        if (fastFrameStreak >= ADAPTIVE_FAST_STREAK) {
          adaptiveLowFps = false;
          fastFrameStreak = 0;
          slowFrameStreak = 0;
        }
      } else {
        fastFrameStreak = 0;
      }

      // 按住不动时没有新的相机位置，移动和松开均由指针事件唤醒绘制。
      const hasInertia = !dragRef.current.active &&
        (Math.abs(velRef.current.lon) > 0.02 || Math.abs(velRef.current.lat) > 0.02);
      rafId = 0;
      if (
        canRun() &&
        (hasActiveAnim ||
          cameraFlightRef.current !== null ||
          arcRevealRef.current !== null ||
          lockArriveRippleRef.current !== null ||
          targetCamRef.current !== null ||
          insetAnimRef.current.active ||
          hasInertia ||
          autoRotActive)
      ) {
        rafId = requestAnimationFrame(renderFrame);
      }
    };

    const kick = () => {
      forceNextFrame = true;
      slowFrameStreak = 0;
      if (rafId === 0 && canRun()) {
        lastTs = performance.now();
        rafId = requestAnimationFrame(renderFrame);
      }
    };
    kickRenderRef.current = kick;
    kick();
    return () => {
      kickRenderRef.current = null;
      if (rafId !== 0) cancelAnimationFrame(rafId);
    };
  }, [ready, atlas, boxSize.w, boxSize.h, light, compact, constrainInset, fitOverview, prefersReducedMotion]);

  // 命中检测（节点优先于飞线）
  const pickAt = useCallback(
    (x: number, y: number): { node?: GlobeNodeItem; nodeSx?: number; nodeSy?: number; arc?: GlobeArcItem } => {
      let bestNode: HitNode | null = null;
      let bestDistSq = Infinity;
      for (const hn of hitNodesRef.current) {
        if (showsMTRBadge(hn.item)) {
          const rect = nodeLabelRectsRef.current.get(hn.item.id);
          if (rect && x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom) {
            return { node: hn.item, nodeSx: hn.sx, nodeSy: hn.sy };
          }
        }
        const dSq = (x - hn.sx) * (x - hn.sx) + (y - hn.sy) * (y - hn.sy);
        if (dSq <= hn.radius * hn.radius && (dSq < bestDistSq || (bestNode && hn.rz > bestNode.rz && dSq < 64))) {
          bestNode = hn;
          bestDistSq = dSq;
        }
      }
      if (bestNode) return { node: bestNode.item, nodeSx: bestNode.sx, nodeSy: bestNode.sy };

    const arcHitRadiusSq = 8 * 8;
    let bestArc: GlobeArcItem | null = null;
    let bestArcSq = arcHitRadiusSq;
    const arcsSorted = sortedArcsRef.current;
    for (let arcIndex = 0; arcIndex < arcsSorted.length; arcIndex++) {
      const pa = arcsSorted[arcIndex];
      if (!pa.hasVisibleSeg) continue;
      const projX = pa.projX;
      const projY = pa.projY;
      const vis = pa.vis;
      const count = pa.count;
      for (let i = 1; i < count; i++) {
        if (!vis[i - 1] || !vis[i]) continue;
        const dSq = distToSegmentSq(x, y, projX[i - 1], projY[i - 1], projX[i], projY[i]);
        if (dSq < bestArcSq) {
          bestArcSq = dSq;
          bestArc = pa.item;
        }
      }
    }
    if (bestArc) return { arc: bestArc };
    return {};
  }, []);

  const handlePointerDown = useCallback(
    (e: React.PointerEvent<HTMLCanvasElement>) => {
      takeCameraControl();
      const rect = e.currentTarget.getBoundingClientRect();
      const x = e.clientX - rect.left;
      const y = e.clientY - rect.top;

      if (!interactive) {
        dragRef.current = {
          active: false,
          moved: false,
          pointerId: e.pointerId,
          lastX: x,
          lastY: y,
          startX: x,
          startY: y,
          lastT: performance.now(),
        };
        return;
      }

      e.currentTarget.setPointerCapture(e.pointerId);
      pointersRef.current.set(e.pointerId, { x: e.clientX, y: e.clientY });

      if (pointersRef.current.size === 2) {
        const [p1, p2] = Array.from(pointersRef.current.values());
        pinchDistRef.current = Math.hypot(p2.x - p1.x, p2.y - p1.y);
        dragRef.current.moved = true;
        dragRef.current.active = false;
        targetCamRef.current = null;
        cameraFlightRef.current = null;
        return;
      }

      targetCamRef.current = null;
      cameraFlightRef.current = null;
      velRef.current = { lon: 0, lat: 0 };
      dragRef.current = {
        active: true,
        moved: false,
        pointerId: e.pointerId,
        lastX: x,
        lastY: y,
        startX: x,
        startY: y,
        lastT: performance.now(),
      };
    },
    [interactive, takeCameraControl]
  );

  const handlePointerMove = useCallback(
    (e: React.PointerEvent<HTMLCanvasElement>) => {
      const rect = e.currentTarget.getBoundingClientRect();
      const x = e.clientX - rect.left;
      const y = e.clientY - rect.top;

      if (interactive && pointersRef.current.has(e.pointerId)) {
        pointersRef.current.set(e.pointerId, { x: e.clientX, y: e.clientY });
        if (pointersRef.current.size === 2) {
          const [p1, p2] = Array.from(pointersRef.current.values());
          const d = Math.hypot(p2.x - p1.x, p2.y - p1.y);
          if (pinchDistRef.current && pinchDistRef.current > 0) {
            const factor = d / pinchDistRef.current;
            const prevZoom = camRef.current.zoom;
            const nextZoom = Math.max(0.75, Math.min(6.5, prevZoom * factor));
            camRef.current.zoom = nextZoom;
            constrainInset();
            if (nextZoom > prevZoom) {
              triggerHiResAtlasIfNeeded(nextZoom);
            }
            kickRenderRef.current?.();
          }
          pinchDistRef.current = d;
          return;
        }
      }

      if (interactive && dragRef.current.active && dragRef.current.pointerId === e.pointerId) {
        const dx = x - dragRef.current.lastX;
        const dy = y - dragRef.current.lastY;
        const totalDist = Math.hypot(x - dragRef.current.startX, y - dragRef.current.startY);
        if (totalDist > 3) {
          if (!dragRef.current.moved) onHoverNode?.(null);
          dragRef.current.moved = true;
          setHover(null);
          hoverIdRef.current = '';
        }
        const now = performance.now();
        const dt = Math.max(0.008, (now - dragRef.current.lastT) / 1000);
        const sens = 0.28 / Math.max(0.7, camRef.current.zoom);
        const dLon = -dx * sens;
        const dLat = dy * sens;
        camRef.current.lon = normalizeLon(camRef.current.lon + dLon);
        camRef.current.lat = clampLat(camRef.current.lat + dLat);
        if (!prefersReducedMotion) {
          velRef.current = {
            lon: Math.max(-140, Math.min(140, dLon / dt * 0.45)),
            lat: Math.max(-90, Math.min(90, dLat / dt * 0.45)),
          };
        }
        constrainInset();
        dragRef.current.lastX = x;
        dragRef.current.lastY = y;
        dragRef.current.lastT = now;
        kickRenderRef.current?.();
        return;
      }

      // 悬停命中检测（仅鼠标/触控笔；rAF 合并高频 pointermove，命中节点或线路后停留以便查看）
      if (e.pointerType === 'touch') return;
      pendingHoverRef.current = { x, y };
      if (hoverRafRef.current === 0) {
        hoverRafRef.current = requestAnimationFrame(() => {
          hoverRafRef.current = 0;
          const pos = pendingHoverRef.current;
          pendingHoverRef.current = null;
          if (!pos || dragRef.current.active) return;
          const hit = pickAt(pos.x, pos.y);
          if (autoRotateRef.current && (hit.node?.tooltipHtml || hit.arc?.tooltipHtml)) takeCameraControl();
          const customPanel = onHoverNode?.(hit.node ?? null, hit.node ? {
            x: hit.nodeSx ?? pos.x, y: hit.nodeSy ?? pos.y, boxW: rect.width, boxH: rect.height,
          } : undefined);
          if (hit.node && (hit.node.tooltipHtml || customPanel)) {
            const changed = hoverIdRef.current !== hit.node.id;
            hoverIdRef.current = hit.node.id;
            const nextHtml = hit.node.tooltipHtml ?? '';
            const nextPtr = Boolean(onSelectNode);
            const nextId = hit.node.id;
            const anchorX = hit.nodeSx ?? pos.x;
            const anchorY = hit.nodeSy ?? pos.y;
            const curW = wrapRef.current?.clientWidth || boxSize.w;
            const curH = wrapRef.current?.clientHeight || boxSize.h;
            const curR = calcGlobeBaseRadius(curW, curH, compact) * camRef.current.zoom;
            const { avoidRect } = resolveNodeAvoid(hit.node, anchorX, anchorY, curW * 0.5, curR);
            setHover((prev) =>
              prev &&
              prev.kind === 'node' && prev.customPanel === customPanel &&
              prev.id === nextId &&
              prev.html === nextHtml &&
              prev.cursorPointer === nextPtr &&
              prev.avoidRect &&
              Math.abs(prev.avoidRect.left - avoidRect.left) < 1.5 &&
              Math.abs(prev.avoidRect.top - avoidRect.top) < 1.5 &&
              Math.abs(prev.avoidRect.right - avoidRect.right) < 1.5 &&
              Math.abs(prev.avoidRect.bottom - avoidRect.bottom) < 1.5
                ? prev
                : {
                    kind: 'node',
                    customPanel,
                    x: pos.x,
                    y: pos.y,
                    anchorX,
                    anchorY,
                    avoidRect,
                    html: nextHtml,
                    cursorPointer: nextPtr,
                    id: nextId,
                  }
            );
            if (changed) kickRenderRef.current?.();
          } else if (hit.arc?.tooltipHtml) {
            const changed = hoverIdRef.current !== hit.arc.id;
            hoverIdRef.current = hit.arc.id;
            const nextHtml = hit.arc.tooltipHtml;
            const nextPtr = Boolean(onSelectArc);
            const nextId = hit.arc.id;
            setHover((prev) =>
              prev &&
              prev.kind === 'arc' &&
              prev.id === nextId &&
              prev.html === nextHtml &&
              prev.cursorPointer === nextPtr &&
              Math.abs(prev.x - pos.x) < 2 &&
              Math.abs(prev.y - pos.y) < 2
                ? prev
                : { kind: 'arc', x: pos.x, y: pos.y, html: nextHtml, cursorPointer: nextPtr, id: nextId }
            );
            if (changed) kickRenderRef.current?.();
          } else if (hoverIdRef.current) {
            hoverIdRef.current = '';
            setHover(null);
            kickRenderRef.current?.();
          }
        });
      }
    },
    [interactive, pickAt, onHoverNode, onSelectNode, onSelectArc, resolveNodeAvoid, boxSize.w, boxSize.h, compact, triggerHiResAtlasIfNeeded, takeCameraControl, constrainInset, prefersReducedMotion]
  );

  const handlePointerUp = useCallback(
    (e: React.PointerEvent<HTMLCanvasElement>) => {
      pointersRef.current.delete(e.pointerId);
      if (pointersRef.current.size < 2) {
        pinchDistRef.current = null;
      }
      const wasMoved = dragRef.current.moved;
      if (dragRef.current.pointerId === e.pointerId) {
        dragRef.current.active = false;
        kickRenderRef.current?.();
      }
      if (wasMoved) velRef.current = { lon: 0, lat: 0 };
      if (!wasMoved && e.type !== 'pointercancel') {
        const rect = e.currentTarget.getBoundingClientRect();
        const clickX = e.clientX - rect.left;
        const clickY = e.clientY - rect.top;
        if (Math.hypot(clickX - dragRef.current.startX, clickY - dragRef.current.startY) > 8) return;
        const hit = pickAt(clickX, clickY);
        if (hit.node && onSelectNode) {
          let anchorRect: GlobeSelectAnchorRect | undefined;
          const wrapRect = wrapRef.current?.getBoundingClientRect() || rect;
          const readAnchor = (el: HTMLElement | null): GlobeSelectAnchorRect | undefined => {
            if (!el) return undefined;
            const r = el.getBoundingClientRect();
            if (r.width <= 0 || r.height <= 0) return undefined;
            return {
              left: r.left - wrapRect.left,
              top: r.top - wrapRect.top,
              width: r.width,
              height: r.height,
            };
          };
          if (hoverIdRef.current === hit.node.id && hoverCardRef.current) {
            anchorRect = readAnchor(hoverCardRef.current);
          } else if (
            tourMetaRef.current.activeNodeId === hit.node.id &&
            tourMetaRef.current.cardOpen &&
            tourCardRef.current
          ) {
            anchorRect = readAnchor(tourCardRef.current);
          }
          const nodeSx = hit.nodeSx ?? clickX;
          const nodeSy = hit.nodeSy ?? clickY;
          const curR = calcGlobeBaseRadius(wrapRect.width, wrapRect.height, compact) * camRef.current.zoom;
          const { avoidRect } = resolveNodeAvoid(hit.node, nodeSx, nodeSy, wrapRect.width * 0.5, curR);
          onSelectNode(hit.node, {
            x: nodeSx,
            y: nodeSy,
            boxW: wrapRect.width,
            boxH: wrapRect.height,
            anchorRect,
            avoidRect,
          });
        } else if (hit.arc && onSelectArc) {
          onSelectArc(hit.arc, { x: clickX, y: clickY, boxW: rect.width, boxH: rect.height });
        } else {
          onClickEmpty?.();
        }
      }
    },
    [pickAt, onSelectNode, onSelectArc, onClickEmpty, compact, resolveNodeAvoid]
  );

  const handlePointerLeave = useCallback(() => {
    onHoverNode?.(null);
    pendingHoverRef.current = null;
    if (hoverRafRef.current) {
      cancelAnimationFrame(hoverRafRef.current);
      hoverRafRef.current = 0;
    }
    if (!dragRef.current.active && hoverIdRef.current) {
      hoverIdRef.current = '';
      setHover(null);
      kickRenderRef.current?.();
    }
  }, [onHoverNode]);

  // 滚轮缩放立即接管镜头。
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas || !interactive) return;
    const onWheel = (e: WheelEvent) => {
      takeCameraControl();
      e.preventDefault();
      const delta = -e.deltaY * 0.0014;
      const prevZoom = camRef.current.zoom;
      const nextZoom = Math.max(0.75, Math.min(6.5, prevZoom * Math.exp(delta)));
      camRef.current.zoom = nextZoom;
      constrainInset();
      if (nextZoom > prevZoom) {
        triggerHiResAtlasIfNeeded(nextZoom);
      }
      kickRenderRef.current?.();
    };
    canvas.addEventListener('wheel', onWheel, { passive: false });
    return () => canvas.removeEventListener('wheel', onWheel);
  }, [interactive, ready, triggerHiResAtlasIfNeeded, takeCameraControl, constrainInset]);

  // Tooltip 位置防越界与标签避让（节点悬停严格避开节点圆点及 IATA 小标签；宽屏分屏时限制在左侧可视地球区内防钻入右侧面板）
  const effTipBoxW =
    viewportInsetRight > 0 && boxSize.w > 0
      ? Math.max(220, boxSize.w - viewportInsetRight)
      : boxSize.w;
  const isNarrowTip = compact || (effTipBoxW > 0 && effTipBoxW < 460);
  const tooltipStyle = useMemo<React.CSSProperties | undefined>(() => {
    if (!hover) return undefined;
    const pad = isNarrowTip ? 8 : 10;
    const maxWBase = Math.max(132, effTipBoxW - pad * 2);
    const tipTopSafe = compact ? pad : Math.max(52, viewportInsetTop + 8);

    if (hover.kind === 'node' && hover.avoidRect) {
      const defaultW = isNarrowTip
        ? Math.min(compact ? 216 : 244, Math.max(144, effTipBoxW - 16))
        : Math.min(352, Math.max(252, effTipBoxW - 20));
      const defaultH = isNarrowTip
        ? Math.min(compact ? 84 : 102, Math.max(52, boxSize.h - 16))
        : Math.min(168, Math.max(96, boxSize.h - 20));
      const estW = hoverCardSize ? Math.min(maxWBase, hoverCardSize.w) : defaultW;
      const estH = hoverCardSize ? Math.min(Math.max(48, boxSize.h - pad * 2), hoverCardSize.h) : defaultH;
      const placed = placeGlobeFloatingBox(
        hover.anchorX ?? hover.x,
        hover.anchorY ?? hover.y,
        effTipBoxW,
        Math.max(180, boxSize.h - viewportInsetBottom * 0.85),
        estW,
        estH,
        hover.avoidRect,
        {
          pad,
          gapX: compact ? 8 : 12,
          gapY: compact ? 8 : 12,
          topSafe: tipTopSafe,
          topSafeRightWidth: compact ? 0 : 196,
          preferRightMaxRatio: 0.56,
          verticalAlignRatio: 0.28,
        }
      );

      if (placed.fallbackOverlap) {
        return { left: placed.left, top: placed.top, maxWidth: maxWBase };
      }
      if (placed.side === 'right') {
        return {
          left: placed.left,
          top: placed.top,
          maxWidth: Math.min(isNarrowTip ? maxWBase : 384, Math.max(132, effTipBoxW - placed.left - pad)),
        };
      }
      if (placed.side === 'left') {
        const rightEdge = placed.left + estW;
        return {
          right: Math.max(pad, boxSize.w - rightEdge),
          top: placed.top,
          maxWidth: Math.min(isNarrowTip ? maxWBase : 384, Math.max(132, rightEdge - pad)),
        };
      }
      if (placed.side === 'top') {
        const bottomEdge = placed.top + estH;
        return {
          left: placed.left,
          bottom: Math.max(pad, boxSize.h - bottomEdge),
          maxWidth: isNarrowTip ? maxWBase : Math.min(384, maxWBase),
        };
      }
      return {
        left: placed.left,
        top: placed.top,
        maxWidth: isNarrowTip ? maxWBase : Math.min(384, maxWBase),
      };
    }

    if (isNarrowTip) {
      const estW = Math.min(compact ? 224 : 244, Math.max(148, effTipBoxW - 16));
      const estH = Math.min(compact ? 96 : 104, Math.max(54, boxSize.h - 16));
      const rawLeft = hover.x + 10 + estW <= effTipBoxW - 8 ? hover.x + 10 : hover.x - estW - 8;
      const rawTop = hover.y + 8 + estH <= boxSize.h - 8 ? hover.y + 8 : hover.y - estH - 6;
      return {
        left: Math.max(8, Math.min(Math.max(8, effTipBoxW - estW - 8), rawLeft)),
        top: Math.max(8, Math.min(Math.max(8, boxSize.h - estH - 8), rawTop)),
        maxWidth: maxWBase,
      };
    }
    const estW = hoverCardSize?.w ?? 264;
    const estH = hoverCardSize?.h ?? 132;
    const left = hover.x + 14 + estW > effTipBoxW - pad ? Math.max(pad, hover.x - estW - 10) : hover.x + 14;
    const top = hover.y + 12 + estH > boxSize.h - pad ? Math.max(pad, hover.y - estH + 12) : hover.y + 12;
    return { left, top };
  }, [hover, hoverCardSize, boxSize.w, boxSize.h, effTipBoxW, viewportInsetTop, viewportInsetBottom, isNarrowTip, compact]);

  const isTourMode = Boolean(autoTour && !compact && tourStops.length > 0 && !cameraLock);
  const showRotateBtn = showAutoRotateToggle && !compact && (interactive || isTourMode || Boolean(cameraLock) || Boolean(onPauseAutoRotate));
  const showResetBtn = interactive && hasRoamed && !autoRotate;

  const toggleAutoRotate = () => {
    if (autoRotateRef.current) {
      takeCameraControl();
      return;
    }
    cameraFlightRef.current = null;
    lockArriveRippleRef.current = null;
    if (cameraLockRef.current) {
      resumingFromLockRef.current = true;
    }
    onResumeAutoRotateRef.current?.();
    manualPlaybackRef.current = true;
    userStoppedTourRef.current = false;
    userRoamedRef.current = false;
    setHasRoamed(false);
    setHover(null);
    hoverIdRef.current = '';
    targetCamRef.current = null;
    velRef.current = { lon: 0, lat: 0 };
    const tm = tourMetaRef.current;
    tm.phase = 'cruise';
    tm.elapsed = 0;
    tm.cruiseInit = false;
    tm.activeNodeId = '';
    tm.activeArcId = '';
    tm.cardOpen = false;
    tm.cardAlpha = 0;
    setTourCard(null);
    autoRotateRef.current = true;
    setAutoRotate(true);
    kickRenderRef.current?.();
  };

  const resumeTitle = resumeTourLabel || (cameraLock
    ? '解除源视角锁定并恢复自动巡展'
    : isTourMode
      ? '开启全球骨干动态预览'
      : '开启地球缓慢自转');
  const rotateTitle = autoRotate
    ? isTourMode
      ? '暂停自动预览与自转'
      : '暂停地球自转'
    : resumeTitle;
  const resetViewTitle = cameraLock ? requestedLock?.destination ? '复位至观测路径' : '复位至当前观测源视角' : '复位地球视角';

  return (
    <div
      ref={wrapRef}
      style={typeof height === 'number' ? { height } : { height }}
      className={`relative overflow-hidden select-none ${
        fullBleed
          ? 'flex-1 min-h-0 w-full h-full'
          : `${typeof height === 'string' ? 'flex-1 min-h-0 w-full h-full ' : ''}rounded-[16px] border border-[var(--hm-border)]`
      }`}
    >
      {ready ? (
        <>
          <canvas
            ref={canvasRef}
            onPointerDown={handlePointerDown}
            onPointerMove={handlePointerMove}
            onPointerUp={handlePointerUp}
            onPointerCancel={handlePointerUp}
            onPointerLeave={handlePointerLeave}
            style={{
              transform: 'translateZ(0)',
              touchAction: interactive && (!insetRegion || camRef.current.zoom > cameraTarget.zoom) ? 'none' : 'pan-y',
              cursor: dragRef.current.active
                ? 'grabbing'
                : hover?.cursorPointer
                  ? 'pointer'
                  : interactive
                    ? 'grab'
                    : 'default',
            }}
            className="block w-full h-full"
          />

          {/* 拓扑数据加载态：顶缘 2px 细流光条 + 扁平加载胶囊（无数据时居中，有数据时左上角克制提示） */}
          {loading && (
            <>
              <TopLoadingBar className="absolute top-0 inset-x-0 z-10" />
              {nodes.length === 0 && arcs.length === 0 ? (
                <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center">
                  <LoadingPill
                    compact={compact}
                    label={loadingLabel || (compact ? '加载中' : '正在加载拓扑数据...')}
                  />
                </div>
              ) : !compact ? (
                <div className="pointer-events-none absolute top-2.5 left-2.5 z-10">
                  <LoadingPill compact label={loadingLabel || '更新中...'} />
                </div>
              ) : null}
            </>
          )}

          {/* 右上角控制按钮组随分屏时的左侧可视区移动 */}
          <div
            style={
              viewportInsetRight > 0 || controlsTopOffset !== undefined
                ? {
                    top: controlsTopOffset ?? 10,
                    right: 12 + viewportInsetRight,
                    transition: prefersReducedMotion ? 'none' :
                      'right 540ms cubic-bezier(0.22, 1, 0.36, 1), top 320ms cubic-bezier(0.22, 1, 0.36, 1)',
                  }
                : undefined
            }
            className="absolute top-2.5 right-2.5 z-10 flex items-center gap-2"
          >
            {showRotateBtn && (
              <GlobePlaybackButton playing={autoRotate} onClick={toggleAutoRotate} label={rotateTitle} />
            )}
            {showResetBtn && (
              <GlassButton size="sm" icon={<RotateCcw />} iconPosition="start" onClick={handleResetView}
                title={resetViewTitle} aria-label="复位视野" className="!px-3 text-[11.5px]">
                复位视野
              </GlassButton>
            )}
            {extraTopRight}
          </div>

          {/* 左下角：自动预览进度微胶囊 或 可选自定义提示 */}
          {!compact && autoRotate && isTourMode ? (
            <button
              type="button"
              onClick={handleAdvanceTourStop}
              title="切换至下一个地区节点"
              className="absolute bottom-2.5 left-3 z-10 inline-flex items-center gap-2 px-2.5 py-1.5 rounded-lg text-[11px] font-medium hm-control hover:border-hm-gold transition-colors cursor-pointer tabular-nums"
            >
              <span
                className="size-1.5 rounded-full motion-safe:animate-pulse shrink-0"
                style={{
                  backgroundColor: tourCard?.color || 'var(--hm-gold)',
                  animationDuration: `${TOUR_BADGE_PULSE_MS}ms`,
                }}
              />
              <span>{previewBadgeLabel}</span>
              {tourCard?.label && (
                <>
                  <span className="opacity-35">·</span>
                  <span className="font-mono font-semibold text-[var(--hm-text)]">{tourCard.label}</span>
                  <span className="font-mono text-[var(--hm-muted)]">
                    {tourCard.index + 1}/{tourCard.total}
                  </span>
                </>
              )}
            </button>
          ) : !compact && hintText ? (
            <div className="pointer-events-none absolute bottom-2.5 left-3 z-10 px-2.5 py-1.5 rounded-lg text-[11px] border border-[var(--hm-border)] bg-[var(--hm-surface-solid)] text-[var(--hm-text-secondary)] shadow-[var(--hm-shadow)]">
              {hintText}
            </div>
          ) : null}

          {/* 自动预览轮番展开/收回浮层（外层 translate3d 零重排跟随 + 内层优雅缓动缩放；支持直接点击原地展开交互浮窗） */}
          {tourCard && !hover && !suppressTooltip && (
            <div
              ref={tourCardRef}
              style={{
                left: 0,
                top: 0,
                transform: `translate3d(${tourCard.x.toFixed(1)}px, ${tourCard.y.toFixed(1)}px, 0)`,
              }}
              className={`${onSelectNode && tourCard.open ? 'pointer-events-auto' : 'pointer-events-none'} absolute z-20 will-change-transform`}
              onPointerDown={
                onSelectNode && tourCard.open
                  ? (e) => {
                      e.stopPropagation();
                    }
                  : undefined
              }
              onClick={
                onSelectNode && tourCard.open
                  ? (e) => {
                      e.stopPropagation();
                      const wrapEl = wrapRef.current;
                      const cardEl = tourCardRef.current;
                      const matched = preparedNodes.find((pn) => pn.item.id === tourCard.id);
                      if (!matched || !wrapEl) return;
                      const wrapRect = wrapEl.getBoundingClientRect();
                      const cardRect = cardEl?.getBoundingClientRect();
                      const anchorRect =
                        cardRect && cardRect.width > 0 && cardRect.height > 0
                          ? {
                              left: cardRect.left - wrapRect.left,
                              top: cardRect.top - wrapRect.top,
                              width: cardRect.width,
                              height: cardRect.height,
                            }
                          : undefined;
                      const tm = tourMetaRef.current;
                      const nodeSx = tm.anchorSx || e.clientX - wrapRect.left;
                      const nodeSy = tm.anchorSy || e.clientY - wrapRect.top;
                      const curR =
                        calcGlobeBaseRadius(wrapRect.width, wrapRect.height, compact) * camRef.current.zoom;
                      const { avoidRect } = resolveNodeAvoid(
                        matched.item,
                        nodeSx,
                        nodeSy,
                        wrapRect.width * 0.5,
                        curR
                      );
                      takeCameraControl();
                      onSelectNode(matched.item, {
                        x: nodeSx,
                        y: nodeSy,
                        boxW: wrapRect.width,
                        boxH: wrapRect.height,
                        anchorRect,
                        avoidRect,
                      });
                    }
                  : undefined
              }
            >
              <div
                role={onSelectNode && tourCard.open ? 'button' : undefined}
                tabIndex={onSelectNode && tourCard.open ? 0 : undefined}
                aria-label={onSelectNode && tourCard.open ? `展开 ${tourCard.label || '当前节点'} 详情与操作` : undefined}
                onKeyDown={
                  onSelectNode && tourCard.open
                    ? (e) => {
                        if (e.key === 'Enter' || e.key === ' ') {
                          e.preventDefault();
                          (e.currentTarget.parentElement as HTMLElement | null)?.click();
                        }
                      }
                    : undefined
                }
                style={{
                  transformOrigin: `${tourCard.originX} ${tourCard.originY}`,
                  opacity: tourCard.open ? 1 : 0,
                  transform: tourCard.open ? 'scale(1) translateY(0px)' : 'scale(0.9) translateY(7px)',
                  transition: prefersReducedMotion ? 'none' :
                    `opacity ${TOUR_CARD_OPACITY_MS}ms cubic-bezier(0.22, 1, 0.36, 1), transform ${TOUR_CARD_TRANSFORM_MS}ms cubic-bezier(0.22, 1, 0.36, 1), border-color 180ms ease, box-shadow 180ms ease`,
                }}
                className={`${
                  isNarrowTip
                    ? 'min-w-[172px] max-w-[min(248px,calc(100vw-48px))] px-2.5 py-1.5 rounded-[12px] text-[10px]'
                    : 'min-w-[260px] max-w-[384px] px-3 py-2.5 rounded-[16px] text-xs'
                } border border-[var(--hm-border-strong)] bg-[var(--hm-surface-solid)] text-[var(--hm-text)] tabular-nums shadow-[var(--hm-shadow-float)] will-change-transform ${
                  onSelectNode && tourCard.open
                    ? 'cursor-pointer hover:border-hm-gold focus-visible:outline-2 focus-visible:outline-hm-focus'
                    : ''
                }`}
                dangerouslySetInnerHTML={{ __html: tourCard.html }}
              />
            </div>
          )}

          {/* 手动悬停浮层 Tooltip（全部内容均由调用方经 escapeHtml 转义；compact 小地图采用紧凑简版高 z-index 防裁切/防穿透） */}
          {hover && !hover.customPanel && tooltipStyle && !suppressTooltip && (
            <div
              ref={hoverCardRef}
              style={tooltipStyle}
              className={`pointer-events-none absolute border border-[var(--hm-border-strong)] bg-[var(--hm-surface-solid)] text-[var(--hm-text)] tabular-nums shadow-[var(--hm-shadow-float)] ${
                isNarrowTip
                  ? 'z-30 min-w-[144px] px-2.5 py-1.5 rounded-[11px] text-[10px] overflow-hidden'
                  : 'z-20 min-w-[252px] max-w-[384px] px-3 py-2.5 rounded-2xl text-xs'
              }`}
              dangerouslySetInnerHTML={{ __html: hover.html }}
            />
          )}

          {overlay}
        </>
      ) : failed ? (
        <div
          style={typeof height === 'number' ? { height } : undefined}
          className="w-full h-full flex flex-col items-center justify-center gap-3 text-xs text-[var(--hm-muted)]"
        >
          <span>3D 地球矢量数据加载失败，请检查网络连接</span>
          <GlassButton size="sm" onClick={retry}>
            重试加载
          </GlassButton>
        </div>
      ) : (
        <GlobeLoadingPlaceholder
          height="100%"
          compact={compact}
          fullBleed
          label={loadingLabel || (compact ? '加载中' : '正在加载地图...')}
        />
      )}
    </div>
  );
};

export const Globe3DCanvas = React.memo(Globe3DCanvasInner);
Globe3DCanvas.displayName = 'Globe3DCanvas';
