import { GLOBE_SPLIT_MIN_WIDTH, ViewportGlobeFrame } from './ViewportGlobeFrame';
import { GlobeMainWindow } from './GlobeMainWindow';
import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Check, Download, Loader2, Maximize2, Minimize2 } from 'lucide-react';
import { exportTrendChartsToPng } from '../utils/exportTrendPng';
import { useOverlayStackEntry } from './ui/Sheet';

export interface ChinaISPTrendExportButtonProps {
  title: string;
  filenamePrefix?: string;
}

/** 一键将当前趋势面板内全部图表（含超出滚动区的多张图）导出为高清 PNG */
export const ChinaISPTrendExportButton: React.FC<ChinaISPTrendExportButtonProps> = ({
  title,
  filenamePrefix = 'hostmoon-china-trend',
}) => {
  const [status, setStatus] = useState<'idle' | 'busy' | 'done'>('idle');
  const timerRef = useRef<number | null>(null);

  useEffect(
    () => () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    },
    [],
  );

  const handleExport = useCallback(
    async (e: React.MouseEvent<HTMLButtonElement>) => {
      if (status === 'busy') return;
      const root = e.currentTarget.closest<HTMLElement>('[data-export-trend-root]');
      if (!root) return;
      setStatus('busy');
      try {
        const res = await exportTrendChartsToPng({ container: root, title, filenamePrefix });
        if (res.exported) {
          setStatus('done');
          if (timerRef.current !== null) window.clearTimeout(timerRef.current);
          timerRef.current = window.setTimeout(() => {
            timerRef.current = null;
            setStatus('idle');
          }, 1500);
        } else {
          setStatus('idle');
        }
      } catch {
        setStatus('idle');
      }
    },
    [filenamePrefix, status, title],
  );

  return (
    <button
      type="button"
      onClick={(e) => void handleExport(e)}
      disabled={status === 'busy'}
      title={status === 'done' ? '已导出 PNG' : '下载当前完整图表 PNG'}
      aria-label="下载当前完整图表 PNG"
      className={`size-7 rounded-full inline-flex items-center justify-center border transition-colors cursor-pointer shrink-0 disabled:opacity-60 ${
        status === 'done'
          ? 'border-hm-positive/35 bg-hm-positive/12 text-hm-ok'
          : 'border-black/[0.08] dark:border-white/[0.13] bg-black/[0.03] dark:bg-white/[0.07] text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:bg-black/[0.07] dark:hover:bg-white/[0.14]'
      }`}
    >
      {status === 'busy' ? (
        <Loader2 className="size-3.5 animate-spin" />
      ) : status === 'done' ? (
        <Check className="size-3.5" />
      ) : (
        <Download className="size-3.5" />
      )}
    </button>
  );
};

interface SplitControls {
  expanded: boolean;
  toggleExpanded: () => void;
}

export type ChinaISPStageTrendPanelContext =
  | ({ compact: false } & SplitControls)
  | { compact: true; onCollapse?: () => void };

export type ChinaISPStageTrendPanelProp =
  | React.ReactNode
  | ((ctx: ChinaISPStageTrendPanelContext) => React.ReactNode);

/** 分屏趋势面板顶栏横向展开/还原按钮（管理端与游客端共享统一样式） */
export const ChinaISPTrendExpandButton: React.FC<SplitControls> = ({
  expanded,
  toggleExpanded,
}) => (
  <button
    type="button"
    onClick={toggleExpanded}
    aria-pressed={expanded}
    title={expanded ? '还原分屏视图 (Esc)' : '横向展开趋势面板'}
    aria-label={expanded ? '还原分屏视图' : '横向展开趋势面板'}
    className={`size-7 rounded-full inline-flex items-center justify-center border transition-colors cursor-pointer shrink-0 ${
      expanded
        ? 'border-hm-accent/40 bg-hm-accent/14 text-hm-accent hover:bg-hm-accent/20'
        : 'border-black/[0.08] dark:border-white/[0.13] bg-black/[0.03] dark:bg-white/[0.07] text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:bg-black/[0.07] dark:hover:bg-white/[0.14]'
    }`}
  >
    {expanded ? <Minimize2 className="size-3.5" /> : <Maximize2 className="size-3.5" />}
  </button>
);

export interface ChinaISPStageGlobeLayout {
  insetRight: number;
  insetTop: number;
  insetBottom: number;
  controlsTopOffset: number;
  legendBottomOffset: number;
  hideLegend: boolean;
  stageWidth: number;
  stageHeight: number;
  splitOpen: boolean;
  canSplit: boolean;
}

export interface ChinaISPStageProps {
  /** 是否存在待展示的延迟趋势曲线（宽屏 >=1140px 时触发左侧地图缩放平移 + 右侧趋势面板滑入） */
  splitActive: boolean;
  variant?: 'china' | 'global';
  /** 底部悬浮矩阵当前是否展开为完整 4 行（展开时仅向上轻覆地球下半区，保持地球缩放稳定并淡隐图例） */
  matrixExpanded?: boolean;
  /** 悬浮于地球顶部的液态玻璃控制浮岛（内部交互元素请保持 pointer-events-auto） */
  topOverlay: React.ReactNode | ((ctx: { splitOpen: boolean; leftWidth: number }) => React.ReactNode);
  /** 悬浮于地球底部的运营商延迟矩阵浮岛 */
  bottomOverlay: React.ReactNode;
  /** 底部浮岛切源过渡动画类名 */
  bottomFadeClassName?: string;
  /** 底层全幅 3D 回国路由地球渲染函数 */
  renderGlobe: (layout: ChinaISPStageGlobeLayout) => React.ReactNode;
  /** 宽屏在右侧分屏显示，窄屏或矮窗口在地球窗口内覆盖显示。 */
  splitTrendPanel?: ChinaISPStageTrendPanelProp;
  /** 临时收起详情，保留四网已选线路。 */
  onCollapse?: () => void;
  /** 宽屏分屏可用状态变化回调 */
  onCanSplitChange?: (canSplit: boolean) => void;
  className?: string;
}

const SPLIT_EASE_CSS = 'cubic-bezier(0.22, 1, 0.36, 1)';
const SPLIT_ENTER_MS = 540;
const SPLIT_EXIT_MS = 380;
const SPLIT_MIN_HEIGHT = 340;

/**
 * 计算宽屏分屏右侧趋势面板的目标宽度：
 * - 右侧预留 55%~57%（至少 540px，至多 1120px）让单列整行 SmokePing / 散点 / 叠加折线舒展清晰；
 * - 左侧至少保底 480px 呈现完整 3D 回国路由地球与上下悬浮浮岛。
 */
export function computeChinaSplitPanelWidth(stageWidth: number): number {
  if (!Number.isFinite(stageWidth) || stageWidth < GLOBE_SPLIT_MIN_WIDTH) return 0;
  const maxAllowed = Math.max(540, stageWidth - 480);
  const preferred = Math.round(stageWidth * 0.56);
  return Math.max(540, Math.min(1120, maxAllowed, preferred));
}

/**
 * 中国四网沉浸式全幅悬浮舞台（管理端与游客端共享）：
 * - 3D 地球底层始终铺满 100% 舞台，上方控制/节点选择与下方运营商延迟以磨砂玻璃浮岛悬浮于地图之上；
 * - 宽屏选中延迟链路时，右侧液态玻璃趋势面板以 GPU transform 恒宽滑入（ECharts 首帧零重排），
 *   同时通过 insetRight 与 Globe3DCanvas 内部同频 cubic-bezier(0.22, 1, 0.36, 1) 动画将地球与上下浮岛同步缩放移至左侧；
 * - 窄屏和矮窗口复用同一详情面板，覆盖地球，始终不增加页面高度。
 */
export function ChinaISPStage(props: ChinaISPStageProps) {
  const global = props.variant === 'global';
  return (
    <ViewportGlobeFrame>
      <GlobeMainWindow title={global ? '全球网络' : '中国四网'} className={`min-w-0 ${props.className ?? ''}`}>
        <GlobeStageContent {...props} />
      </GlobeMainWindow>
    </ViewportGlobeFrame>
  );
}

const GlobeStageContent: React.FC<ChinaISPStageProps> = ({
  splitActive,
  variant = 'china',
  matrixExpanded = false,
  topOverlay,
  bottomOverlay,
  bottomFadeClassName = '',
  renderGlobe,
  splitTrendPanel,
  onCollapse,
  onCanSplitChange,
}) => {
  const stageRef = useRef<HTMLDivElement | null>(null);
  const topOverlayRef = useRef<HTMLDivElement | null>(null);
  const bottomOverlayRef = useRef<HTMLDivElement | null>(null);

  const [stageSize, setStageSize] = useState<{ w: number; h: number }>(() => ({
    w: typeof window !== 'undefined' ? Math.max(960, window.innerWidth - 48) : 1440,
    h: typeof window !== 'undefined' ? Math.max(600, Math.min(960, window.innerHeight - 156)) : 740,
  }));
  const [topH, setTopH] = useState<number>(64);
  const [bottomH, setBottomH] = useState<number>(96);

  useEffect(() => {
    const el = stageRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const sync = () => {
      const w = Math.round(el.clientWidth);
      const h = Math.round(el.clientHeight);
      if (w > 0 && h > 0) {
        setStageSize((prev) =>
          Math.abs(prev.w - w) < 2 && Math.abs(prev.h - h) < 2 ? prev : { w, h }
        );
      }
    };
    sync();
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  useEffect(() => {
    const el = topOverlayRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const sync = () => {
      const h = Math.round(el.getBoundingClientRect().height);
      if (h > 0) {
        setTopH((prev) => (Math.abs(prev - h) < 2 ? prev : h));
      }
    };
    sync();
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  // 实时追踪底部悬浮矩阵真实高度（无论折叠单行还是展开完整 4 行），驱动地球同步上抬微缩避免遮挡主要路径
  useEffect(() => {
    const el = bottomOverlayRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const sync = () => {
      const h = Math.round(el.getBoundingClientRect().height);
      if (h > 36) {
        setBottomH((prev) => (Math.abs(prev - h) < 2 ? prev : h));
      }
    };
    sync();
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, [matrixExpanded]);

  const global = variant === 'global';
  const splitWidth = computeChinaSplitPanelWidth(stageSize.w);
  const rightPanelW = global ? Math.min(840, splitWidth) : splitWidth;
  const short = stageSize.h < SPLIT_MIN_HEIGHT;
  const canSplit = rightPanelW > 0 && !short;
  const detailsOpen = splitActive && Boolean(splitTrendPanel);
  const splitOpen = canSplit && detailsOpen;
  const overlayOpen = !canSplit && detailsOpen;
  const insetRight = splitOpen ? rightPanelW + 12 : 0;
  const leftWidth = Math.max(320, stageSize.w - insetRight - 24);

  useEffect(() => {
    onCanSplitChange?.(canSplit);
  }, [canSplit, onCanSplitChange]);

  const [panelExpanded, setPanelExpanded] = useState<boolean>(false);
  const togglePanelExpanded = useCallback(() => {
    setPanelExpanded((v) => !v);
  }, []);

  useEffect(() => {
    if (!splitOpen && panelExpanded) {
      setPanelExpanded(false);
    }
  }, [splitOpen, panelExpanded]);

  // Esc 只处理最上层的菜单、设置或展开的面板。
  useOverlayStackEntry({ open: panelExpanded && splitOpen, onClose: () => setPanelExpanded(false) });

  const resolvedPanel =
    detailsOpen && splitTrendPanel
      ? typeof splitTrendPanel === 'function'
        ? splitTrendPanel(canSplit
          ? { compact: false, expanded: panelExpanded, toggleExpanded: togglePanelExpanded }
          : { compact: true, onCollapse })
        : splitTrendPanel
      : null;

  // 退场期间保留上一帧面板内容，让向右淡出收回过渡完整不闪空框
  const lastPanelRef = useRef<React.ReactNode>(null);
  if (splitOpen && resolvedPanel) {
    lastPanelRef.current = resolvedPanel;
  }

  const [panelMounted, setPanelMounted] = useState<boolean>(splitOpen);
  const [panelVisible, setPanelVisible] = useState<boolean>(splitOpen);
  const exitTimerRef = useRef<number | null>(null);
  const raf1Ref = useRef<number>(0);
  const raf2Ref = useRef<number>(0);

  useEffect(() => {
    if (exitTimerRef.current !== null) {
      window.clearTimeout(exitTimerRef.current);
      exitTimerRef.current = null;
    }
    if (raf1Ref.current) {
      cancelAnimationFrame(raf1Ref.current);
      raf1Ref.current = 0;
    }
    if (raf2Ref.current) {
      cancelAnimationFrame(raf2Ref.current);
      raf2Ref.current = 0;
    }

    const reduced =
      typeof window !== 'undefined' &&
      Boolean(window.matchMedia?.('(prefers-reduced-motion: reduce)').matches);

    if (splitOpen) {
      setPanelMounted(true);
      if (reduced) {
        setPanelVisible(true);
        return;
      }
      raf1Ref.current = requestAnimationFrame(() => {
        raf1Ref.current = 0;
        raf2Ref.current = requestAnimationFrame(() => {
          raf2Ref.current = 0;
          setPanelVisible(true);
        });
      });
    } else if (panelMounted) {
      setPanelVisible(false);
      if (reduced) {
        setPanelMounted(false);
        lastPanelRef.current = null;
        return;
      }
      exitTimerRef.current = window.setTimeout(() => {
        exitTimerRef.current = null;
        setPanelMounted(false);
        lastPanelRef.current = null;
      }, SPLIT_EXIT_MS);
    }

    return () => {
      if (exitTimerRef.current !== null) window.clearTimeout(exitTimerRef.current);
      if (raf1Ref.current) cancelAnimationFrame(raf1Ref.current);
      if (raf2Ref.current) cancelAnimationFrame(raf2Ref.current);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [splitOpen]);

  // 极矮窗口只滚动工具栏第一行，节点分组菜单仍能悬浮在矩阵上方。
  const edge = short ? 6 : 12;
  const innerHeight = stageSize.h - 2 * edge;
  const toolbarBottom = edge + topH;
  const availableHeight = innerHeight - topH;
  const matrixMaxHeight = Math.max(48, availableHeight - Math.min(120, stageSize.h * 0.22));
  const matrixInset = global ? 0 : edge + bottomH;
  const remainingMidH = Math.max(0, stageSize.h - toolbarBottom - matrixInset);
  const controlsTopOffset = toolbarBottom + 6;
  const legendBottomOffset = matrixInset + 6;
  const hideLegend = remainingMidH < 215;
  const insetTop = toolbarBottom + Math.min(30, remainingMidH * 0.07);
  const insetBottom = matrixInset + Math.min(22, remainingMidH * 0.05);

  const sideTrackStyle: React.CSSProperties = {
    right: 12 + insetRight,
    transition: `right ${SPLIT_ENTER_MS}ms ${SPLIT_EASE_CSS}`,
  };

  const renderedTop =
    typeof topOverlay === 'function' ? topOverlay({ splitOpen, leftWidth }) : topOverlay;
  const panelNode = resolvedPanel ?? lastPanelRef.current;
  const activePanelW =
    panelExpanded && splitOpen ? Math.max(rightPanelW, stageSize.w - 24) : rightPanelW;

  return (
    <>
      <div
        ref={stageRef}
        className={`${global ? 'hm-global-globe-stage' : 'hm-china-globe-stage'} relative w-full overflow-hidden rounded-[var(--hm-radius)] border border-[var(--hm-border-strong)] bg-[var(--hm-bg)] shadow-[var(--hm-shadow)]`}
      >
        {/* 底层 100% 全幅 3D 地球（分屏时通过 insetRight 内部 60fps 缩放平移，零 canvas 重建） */}
        <div inert={overlayOpen} className="absolute inset-0">
          {renderGlobe({
            insetRight,
            insetTop,
            insetBottom,
            controlsTopOffset,
            legendBottomOffset,
            hideLegend,
            stageWidth: stageSize.w,
            stageHeight: stageSize.h,
            splitOpen,
            canSplit,
          })}
        </div>

        {!global && <>
          {/* 顶/底极轻柔渐层空气托底，增强浅色/深色地图上磨砂玻璃浮岛的边缘层次 */}
          <div
            aria-hidden="true"
            className="pointer-events-none absolute top-0 inset-x-0 h-20 bg-gradient-to-b from-white/42 via-white/14 to-transparent dark:from-[#070c17]/52 dark:via-[#070c17]/18 dark:to-transparent z-[5]"
          />
          <div
            aria-hidden="true"
            className="pointer-events-none absolute bottom-0 inset-x-0 h-24 bg-gradient-to-t from-white/44 via-white/14 to-transparent dark:from-[#070c17]/58 dark:via-[#070c17]/20 dark:to-transparent z-[5]"
          />

        </>}
        {/* 顶部悬浮控制与节点选择浮岛（空白缝隙 pointer-events-none，透传拖拽交互） */}
        <div
          inert={overlayOpen}
          style={{
            ...sideTrackStyle,
            ...(panelExpanded && { right: 12 }),
            top: edge,
            '--hm-source-menu-height': `${Math.max(0, availableHeight)}px`,
            '--hm-toolbar-max-height': `${Math.max(70, innerHeight - 72)}px`,
          } as React.CSSProperties}
          className="pointer-events-none absolute left-3 z-40 min-w-0"
        >
          <div ref={topOverlayRef} className={`min-w-0 ${short
            ? '[&>.hm-globe-toolbar]:flex [&>.hm-globe-toolbar]:flex-col [&>.hm-globe-toolbar]:max-h-[var(--hm-toolbar-max-height)] [&>.hm-globe-toolbar>.hm-globe-strip:first-child]:overflow-y-auto [&>.hm-globe-toolbar>.hm-globe-strip:first-child]:overscroll-y-none'
            : ''}`}>
            {renderedTop}
          </div>
        </div>

        {/* 底部悬浮运营商延迟矩阵浮岛（默认单行轻盈浮停，点击可向上展开完整 4 行矩阵） */}
        {!global && (
          <div
            inert={overlayOpen}
            style={{
              ...sideTrackStyle,
              bottom: edge,
              '--hm-matrix-max-height': `${matrixMaxHeight}px`,
              '--hm-matrix-footer-position': matrixMaxHeight < 140 ? 'static' : 'sticky',
            } as React.CSSProperties}
            className="pointer-events-none absolute left-3 z-20 min-w-0"
          >
            <div ref={bottomOverlayRef} className={`pointer-events-auto min-w-0 ${bottomFadeClassName}`}>
              {bottomOverlay}
            </div>
          </div>

        )}

        {/* 窄屏直接覆盖当前地球窗口，宽屏保留右侧滑入、展开和退出过渡。 */}
        {(detailsOpen || (canSplit && panelMounted)) && panelNode && (
          <aside
            aria-label={global ? '全球链路趋势面板' : '链路质量分析面板'}
            inert={!overlayOpen && !panelVisible}
            aria-hidden={!overlayOpen && !panelVisible}
            data-compact={overlayOpen || undefined}
            data-export-trend-root=""
            style={overlayOpen ? { containerType: 'size' } : {
              width: activePanelW,
              top: panelExpanded ? 12 + topH + 8 : undefined,
              ...(global && { containerType: 'size' as const }),
              opacity: panelVisible ? 1 : 0,
              transform: panelVisible
                ? 'translate3d(0px, 0px, 0px) scale(1)'
                : 'translate3d(44px, 0px, 0px) scale(0.985)',
              transformOrigin: 'right center',
              transition: panelVisible
                ? `width 360ms ${SPLIT_EASE_CSS}, transform ${SPLIT_ENTER_MS}ms ${SPLIT_EASE_CSS}, opacity 320ms ease-out`
                : `transform ${SPLIT_EXIT_MS}ms cubic-bezier(0.4, 0, 1, 1), opacity 220ms ease-in`,
              pointerEvents: panelVisible ? 'auto' : 'none',
            }}
            className={`absolute hm-dialog flex flex-col overflow-hidden ${overlayOpen
              ? 'inset-0 z-50 border-0'
              : 'motion-reduce:!transition-none top-3 bottom-3 right-3 z-30 rounded-[var(--hm-radius)] will-change-transform'}`}
          >
            {panelNode}
          </aside>
        )}
      </div>
    </>
  );
};
