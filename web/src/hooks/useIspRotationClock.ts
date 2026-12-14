// 页面级唯一运营商轮换时钟（替代原本三处独立 setInterval）
// - setTimeout 精确驱动剩余时长
// - hovered 时冻结进度而非重置，移开后续走 Math.max(remainingMs, 1200)
// - document.visibilitychange 后台标签页自动冻结
// - 含 critical / outage 链路的 ISP 驻留时长 ×1.5（如 4200 → 6300ms）
// - 输出 { cycleKey, durationMs, elapsedMs, paused } 供 ChinaIspControlStrip 与 ChinaISPMatrix 零漂移共享

import { useEffect, useRef, useState } from 'react';
import { CHINA_RETURN_ROTATE_MS } from '../utils/chinaEntry';
import {
  computeIspPeriodMs,
  computeRescaledResumeClock,
  type IspRotationClockState,
  type LinkHealthState,
} from '../utils/linkHealth';

export interface UseIspRotationClockOptions<T extends string = string> {
  /** 可参与轮换的运营商有序列表（长度 <= 1 时自动暂停） */
  items: readonly T[];
  /** 当前受控聚焦的运营商 */
  activeItem: T;
  /** 到期切换到下一运营商的回调 */
  onAdvance: (nextItem: T) => void;
  /** 列表末项播放完毕准备绕回时触发（可选，如跨源节点顺序轮播） */
  onCycleComplete?: () => void;
  /** 仅有 1 项时也允许完成计时并触发 onCycleComplete */
  allowSingleItemCycle?: boolean;
  /** 是否开启自动轮换 */
  enabled: boolean;
  /** 是否处于悬停态（冻结进度，不重置） */
  hovered?: boolean;
  /** 基准驻留时长（默认 CHINA_RETURN_ROTATE_MS = 4200ms） */
  basePeriodMs?: number;
  /** 移开悬停/回到前台后的最短续走保护时长（默认 1200ms） */
  minResumeMs?: number;
  /** 各运营商的最差健康态映射（critical / outage 自动 ×1.5 驻留） */
  itemHealthMap?: Partial<Record<string, LinkHealthState | null | undefined>>;
  /** critical / outage 驻留倍率（默认 1.5） */
  severeMultiplier?: number;
  /** 外部重置键（例如切源 / 切协议 / 切 IP 族时开启全新周期） */
  resetKey?: string | number;
}

function nowPerf(): number {
  return typeof performance !== 'undefined' && typeof performance.now === 'function'
    ? performance.now()
    : Date.now();
}

export function useIspRotationClock<T extends string = string>(
  options: UseIspRotationClockOptions<T>
): IspRotationClockState {
  const {
    items,
    activeItem,
    onAdvance,
    onCycleComplete,
    allowSingleItemCycle = false,
    enabled,
    hovered = false,
    basePeriodMs = CHINA_RETURN_ROTATE_MS,
    minResumeMs = 1200,
    itemHealthMap,
    severeMultiplier = 1.5,
    resetKey,
  } = options;

  const canRotate =
    enabled &&
    (items.length > 1 || (allowSingleItemCycle && Boolean(onCycleComplete) && items.length === 1));
  const activeHealth = itemHealthMap?.[activeItem];
  const durationMs = computeIspPeriodMs(basePeriodMs, activeHealth, severeMultiplier);

  const [docHidden, setDocHidden] = useState<boolean>(() =>
    typeof document !== 'undefined' ? Boolean(document.hidden) : false
  );

  useEffect(() => {
    if (typeof document === 'undefined') return;
    const handleVisibility = () => {
      setDocHidden(Boolean(document.hidden));
    };
    document.addEventListener('visibilitychange', handleVisibility);
    return () => document.removeEventListener('visibilitychange', handleVisibility);
  }, []);

  const paused = !canRotate || hovered || docHidden;

  const onAdvanceRef = useRef(onAdvance);
  onAdvanceRef.current = onAdvance;
  const onCycleCompleteRef = useRef(onCycleComplete);
  onCycleCompleteRef.current = onCycleComplete;
  const itemsRef = useRef(items);
  itemsRef.current = items;
  const activeItemRef = useRef(activeItem);
  activeItemRef.current = activeItem;

  const runtimeRef = useRef<{
    cycleKey: number;
    /** 原始目标周期（来自 computeIspPeriodMs，用于识别健康态/配置变化，不与等比重标定混淆） */
    baseDurationMs: number;
    durationMs: number;
    elapsedMs: number;
    runningSince: number | null;
    timer: ReturnType<typeof setTimeout> | null;
    prevActive: T;
    prevResetKey: string | number | undefined;
    prevCanRotate: boolean;
  }>({
    cycleKey: 0,
    baseDurationMs: durationMs,
    durationMs,
    elapsedMs: 0,
    runningSince: null,
    timer: null,
    prevActive: activeItem,
    prevResetKey: resetKey,
    prevCanRotate: canRotate,
  });

  const [snapshot, setSnapshot] = useState<IspRotationClockState>(() => ({
    cycleKey: 0,
    durationMs,
    elapsedMs: 0,
    paused,
  }));

  useEffect(() => {
    const rt = runtimeRef.current;

    const clearTimer = () => {
      if (rt.timer != null) {
        clearTimeout(rt.timer);
        rt.timer = null;
      }
    };

    const sampleElapsed = (now: number): number => {
      if (rt.runningSince == null) return rt.elapsedMs;
      return Math.min(rt.durationMs, rt.elapsedMs + Math.max(0, now - rt.runningSince));
    };

    const now = nowPerf();
    const cycleChanged =
      rt.prevActive !== activeItem ||
      rt.prevResetKey !== resetKey ||
      (!rt.prevCanRotate && canRotate);

    rt.prevActive = activeItem;
    rt.prevResetKey = resetKey;
    rt.prevCanRotate = canRotate;

    if (!canRotate) {
      clearTimer();
      rt.runningSince = null;
      rt.elapsedMs = 0;
      rt.baseDurationMs = durationMs;
      rt.durationMs = durationMs;
      setSnapshot((prev) =>
        prev.cycleKey === rt.cycleKey &&
        prev.durationMs === durationMs &&
        prev.elapsedMs === 0 &&
        prev.paused === true
          ? prev
          : { cycleKey: rt.cycleKey, durationMs, elapsedMs: 0, paused: true }
      );
      return clearTimer;
    }

    if (cycleChanged) {
      clearTimer();
      rt.cycleKey += 1;
      rt.baseDurationMs = durationMs;
      rt.durationMs = durationMs;
      rt.elapsedMs = 0;
      rt.runningSince = null;
    } else if (rt.baseDurationMs !== durationMs) {
      // 轮询期间当前 ISP 健康态变化导致驻留时长调整：按当前进度比例平滑同步，不重置且不与重标定冲突
      const sampled = sampleElapsed(now);
      const frac = rt.durationMs > 0 ? Math.min(1, sampled / rt.durationMs) : 0;
      rt.baseDurationMs = durationMs;
      rt.durationMs = durationMs;
      rt.elapsedMs = Math.round(frac * durationMs);
      if (rt.runningSince != null) {
        rt.runningSince = now;
      }
    }

    if (paused) {
      // 悬停或后台隐藏：冻结当前进度，不重置 cycleKey
      const frozenElapsed = Math.round(sampleElapsed(now));
      clearTimer();
      rt.elapsedMs = frozenElapsed;
      rt.runningSince = null;
      setSnapshot((prev) =>
        prev.cycleKey === rt.cycleKey &&
        prev.durationMs === rt.durationMs &&
        prev.elapsedMs === frozenElapsed &&
        prev.paused === true
          ? prev
          : {
              cycleKey: rt.cycleKey,
              durationMs: rt.durationMs,
              elapsedMs: frozenElapsed,
              paused: true,
            }
      );
      return clearTimer;
    }

    // 运行态（首次启动 / 切入新 ISP / 从悬停或后台恢复）
    const wasPaused = rt.runningSince == null;
    const curElapsed = Math.round(sampleElapsed(now));
    // 从冻结恢复且剩余 < minResumeMs 时，等比重标定 durationMs / elapsedMs：位置不回跳且与切换同步到达 100%
    let remainingMs = Math.max(0, rt.durationMs - curElapsed);
    if (wasPaused && curElapsed > 0) {
      const rescaled = computeRescaledResumeClock(rt.durationMs, curElapsed, minResumeMs);
      rt.durationMs = rescaled.durationMs;
      rt.elapsedMs = rescaled.elapsedMs;
      remainingMs = rescaled.remainingMs;
    } else {
      rt.elapsedMs = curElapsed;
    }
    rt.runningSince = now;
    const nextDur = rt.durationMs;
    const nextElapsed = rt.elapsedMs;

    clearTimer();
    const expectedCycle = rt.cycleKey;
    rt.timer = setTimeout(() => {
      if (runtimeRef.current.cycleKey !== expectedCycle) return;
      runtimeRef.current.timer = null;
      runtimeRef.current.runningSince = null;
      runtimeRef.current.elapsedMs = runtimeRef.current.durationMs;
      const list = itemsRef.current;
      if (list.length === 0) return;
      const idx = list.indexOf(activeItemRef.current);
      if (onCycleCompleteRef.current && idx >= list.length - 1) {
        onCycleCompleteRef.current();
        return;
      }
      if (list.length <= 1) return;
      const next = list[(idx >= 0 ? idx + 1 : 0) % list.length];
      onAdvanceRef.current(next);
    }, remainingMs);

    setSnapshot((prev) =>
      prev.cycleKey === rt.cycleKey &&
      prev.durationMs === nextDur &&
      prev.elapsedMs === nextElapsed &&
      prev.paused === false
        ? prev
        : {
            cycleKey: rt.cycleKey,
            durationMs: nextDur,
            elapsedMs: nextElapsed,
            paused: false,
          }
    );

    return clearTimer;
  }, [activeItem, canRotate, durationMs, minResumeMs, paused, resetKey]);

  return snapshot;
}
