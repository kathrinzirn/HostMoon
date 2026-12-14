import React, { useEffect, useLayoutEffect, useRef } from 'react';
import {
  cancelSharedTween,
  easeOutQuart,
  prefersReducedMotion,
  scheduleSharedTween,
} from '../../utils/numberTween';
import { type NumericBumpMode, triggerNumericBump } from '../../utils/autoNumberMotion';

const useIsoLayoutEffect = typeof window !== 'undefined' ? useLayoutEffect : useEffect;

export interface AnimatedLatencyPartsProps {
  /** 原始毫秒延迟值（> 0） */
  ms: number;
  duration?: number;
  bump?: NumericBumpMode;
  unitClassName?: string;
}

/**
 * 拆位主延迟（数值 + 独立样式单位 span）零重渲染补间：
 * - 解决 980.0 ms ↔ 1.12 s 拆成双 span 时跨单位连续平滑过渡
 */
export const AnimatedLatencyParts: React.FC<AnimatedLatencyPartsProps> = ({
  ms,
  duration = 500,
  bump = 'subtle',
  unitClassName = 'text-[10px] font-semibold opacity-80',
}) => {
  const numRef = useRef<HTMLSpanElement | null>(null);
  const unitRef = useRef<HTMLSpanElement | null>(null);
  const wrapRef = useRef<HTMLSpanElement | null>(null);
  const curRef = useRef<number>(ms);
  const mountedRef = useRef(false);

  const fmt = (v: number): [string, string] =>
    v >= 1000 ? [(v / 1000).toFixed(2), 's'] : [v.toFixed(1), 'ms'];

  const [initNum, initUnit] = fmt(ms);

  useIsoLayoutEffect(() => {
    const numEl = numRef.current;
    const unitEl = unitRef.current;
    const wrapEl = wrapRef.current;
    if (!numEl || !unitEl || !wrapEl) return;

    if (!mountedRef.current) {
      mountedRef.current = true;
      curRef.current = ms;
      const [n, u] = fmt(ms);
      numEl.textContent = n;
      unitEl.textContent = u;
      return;
    }

    const from = curRef.current;
    const to = ms;
    if (
      prefersReducedMotion() ||
      !Number.isFinite(from) ||
      !Number.isFinite(to) ||
      Math.abs(to - from) <= 0.04
    ) {
      cancelSharedTween(wrapEl);
      curRef.current = to;
      const [n, u] = fmt(to);
      numEl.textContent = n;
      unitEl.textContent = u;
      return;
    }

    const [fn, fu] = fmt(from);
    numEl.textContent = fn;
    unitEl.textContent = fu;
    if (bump) {
      triggerNumericBump(wrapEl, bump, duration);
    }

    scheduleSharedTween(wrapEl, duration, (progress) => {
      if (!wrapEl.isConnected) return false;
      const cur = progress >= 1 ? to : from + (to - from) * easeOutQuart(progress);
      curRef.current = cur;
      const [n, u] = fmt(cur);
      if (numEl.textContent !== n) numEl.textContent = n;
      if (unitEl.textContent !== u) unitEl.textContent = u;
      return true;
    });
  }, [ms, duration, bump]);

  useEffect(() => {
    const wrapEl = wrapRef.current;
    return () => {
      if (wrapEl) cancelSharedTween(wrapEl);
    };
  }, []);

  return (
    <span ref={wrapRef} data-no-num-anim="1" className="inline-flex items-baseline gap-0.5 tabular-nums">
      <span ref={numRef}>{initNum}</span>
      <span ref={unitRef} className={unitClassName}>
        {initUnit}
      </span>
    </span>
  );
};
