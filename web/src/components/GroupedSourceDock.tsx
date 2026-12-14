import { groupNodesByContinent } from '../utils/continents';
import type { WorldGeoSourcePickerConfig } from './WorldGeoMap';
import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, ChevronUp } from 'lucide-react';
import { healthStateMeta, isAlertState, type LinkHealthState } from '../utils/linkHealth';

interface NetworkSourcePillProps {
  name: string;
  iata?: string;
  disabled?: boolean;
  isLockedActive: boolean;
  isAutoPlaying: boolean;
  multiple: boolean;
  compactPill?: boolean;
  actionLabel?: string;
  srcState?: LinkHealthState;
  alertCnt?: number;
  onClick: () => void;
}

export function NetworkSourcePill({
  name, iata, disabled, isLockedActive, isAutoPlaying, multiple, compactPill = true,
  srcState = 'healthy', alertCnt = 0, actionLabel, onClick,
}: NetworkSourcePillProps) {
  const srcMeta = (isAlertState(srcState) || srcState === 'recovering') ? healthStateMeta(srcState) : null;
  const baseTip = `${name}${iata ? ` (${iata})` : ''}`;
  const actionTip = actionLabel ?? (disabled ? '未配置四网回程监测' : isLockedActive
    ? '已锁定 · 再次点击恢复顺序自动轮播'
    : isAutoPlaying
      ? '自动轮播当前展示 · 点击锁定此节点'
      : '点击锁定查看此节点');
  return (
    <button
      type="button"
      disabled={disabled}
      aria-current={isLockedActive || isAutoPlaying || undefined}
      aria-pressed={isLockedActive}
      onClick={onClick}
      title={
        srcMeta
          ? `${baseTip} · 当前：${srcMeta.label}${alertCnt > 0 ? `（${alertCnt} 条异常）` : ''} · ${actionTip}`
          : `${baseTip} · ${actionTip}`
      }
      className={`${compactPill ? 'h-7 px-2.5 text-[11.5px] shrink-0' : 'h-8 mobile:h-9 px-3.5 text-xs snap-start'} hm-pill-btn disabled:cursor-not-allowed disabled:opacity-40 ${
        isLockedActive
          ? 'hm-pill-btn-active'
          : isAutoPlaying
            ? '!border-hm-accent/45 !bg-hm-accent/[0.10] !text-hm-accent'
            : ''
      }`}
    >
      {srcMeta ? (
        <span
          className={`size-1.5 rounded-full shrink-0 ${srcMeta.dotClass}`}
          aria-label={srcMeta.label}
        />
      ) : isAutoPlaying && multiple ? (
        <span
          className="size-1.5 rounded-full shrink-0 bg-hm-accent animate-pulse"
          aria-hidden="true"
        />
      ) : null}
      <span className="truncate min-w-0">{name}</span>
      {iata && (
        <span className="text-[10px] font-mono opacity-65 whitespace-nowrap">{iata}</span>
      )}
      {srcMeta && isAlertState(srcState) && alertCnt > 0 && (
        <span className={`text-[9.5px] font-mono font-semibold tabular-nums ${srcMeta.textClass}`}>
          {alertCnt}
        </span>
      )}
    </button>
  );
}

export function GroupedSourceDock<T>({ groups, count, currentSourceId, renderPill }: {
  groups: ReadonlyArray<{ key: string; label: string; items: readonly T[] }>;
  count: number;
  currentSourceId?: string;
  renderPill: (source: T, close?: () => void) => React.ReactNode;
}) {
  const dockRef = useRef<HTMLDivElement>(null);
  const stripRef = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const strip = stripRef.current;
    if (!strip) return;
    const updateEdges = () => {
      const left = strip.scrollLeft;
      strip.classList.toggle('hm-seg-more-left', left > 2);
      strip.classList.toggle('hm-seg-more-right', strip.scrollWidth - strip.clientWidth - left > 2);
    };
    const reveal = () => {
      const current = strip.querySelector<HTMLElement>('button[aria-current="true"]');
      if (current) {
        const bounds = strip.getBoundingClientRect();
        const pill = current.getBoundingClientRect();
        const room = Math.min(20, Math.max(0, (bounds.width - pill.width) / 2));
        if (pill.left < bounds.left + room) strip.scrollLeft += pill.left - bounds.left - room;
        else if (pill.right > bounds.right - room) strip.scrollLeft += pill.right - bounds.right + room;
      }
      updateEdges();
    };
    reveal();
    const observer = new ResizeObserver(reveal);
    observer.observe(strip);
    strip.addEventListener('scroll', updateEdges, { passive: true });
    return () => {
      observer.disconnect();
      strip.removeEventListener('scroll', updateEdges);
    };
  }, [currentSourceId, count]);

  const [expanded, setExpanded] = useState(false);
  useEffect(() => {
    if (!expanded) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        setExpanded(false);
        dockRef.current?.querySelector<HTMLButtonElement>('button[aria-expanded]')?.focus({ preventScroll: true });
      }
    };
    const onOutside = (event: PointerEvent) => {
      if (event.target instanceof Node && !dockRef.current?.contains(event.target)) setExpanded(false);
    };
    window.addEventListener('keydown', onKey);
    document.addEventListener('pointerdown', onOutside, true);
    return () => {
      window.removeEventListener('keydown', onKey);
      document.removeEventListener('pointerdown', onOutside, true);
    };
  }, [expanded]);
  if (!groups.length) return null;
  return (
    <div ref={dockRef} className="relative pointer-events-auto min-w-0">
      <div className="hm-globe-strip px-2 py-1 flex items-center gap-1.5 min-w-0">
        <div ref={stripRef} role="group" aria-label="观测源" className="hm-scroll-x hm-source-strip flex-1 flex items-center gap-1.5 min-w-0 py-0.5">
          {groups.map((group, gIdx) => (
            <React.Fragment key={group.key}>
              {gIdx > 0 && (
                <span aria-hidden="true" className="h-4 w-px bg-[var(--hm-border)] shrink-0 mx-0.5" />
              )}
              <span className="text-[10px] font-semibold text-[var(--hm-muted)] whitespace-nowrap shrink-0 pl-1 pr-0.5 select-none">
                {group.label}
              </span>
              {group.items.map((n) => renderPill(n, () => setExpanded(false)))}
            </React.Fragment>
          ))}
        </div>
        {count > 4 && (
          <button
            type="button"
            onClick={() => setExpanded((v) => !v)}
            aria-label={`按大洲查看节点（${count}）`}
            aria-expanded={expanded}
            title={expanded ? '收起节点分组面板' : '按大洲展开全部节点'}
            className="h-7 px-2.5 rounded-lg bg-[var(--hm-surface-2)] hover:bg-[var(--hm-surface-3)] text-[11px] font-semibold text-[var(--hm-text-secondary)] hover:text-hm-accent inline-flex items-center gap-1 whitespace-nowrap shrink-0 transition cursor-pointer"
          >
            <span className="font-mono tabular-nums">{count}</span>
            {expanded ? <ChevronUp className="size-3.5" /> : <ChevronDown className="size-3.5" />}
          </button>
        )}
      </div>
      {count > 4 && expanded && (
        <div data-glass-popup="" data-open="" className="max-h-[min(48dvh,var(--hm-source-menu-height,48dvh))] overflow-y-auto overscroll-contain absolute left-0 right-0 top-full mt-1.5 z-40 rounded-[14px] hm-glass-popover p-3.5 space-y-2.5 text-xs">
          {groups.map((group) => (
            <div key={group.key} className="flex flex-col sm:flex-row sm:items-start gap-1.5 sm:gap-2.5 min-w-0">
              <div className="sm:w-[68px] sm:h-7 flex items-center gap-1.5 shrink-0 select-none">
                <span className="text-[11px] font-semibold text-[var(--hm-muted)] whitespace-nowrap">
                  {group.label}
                </span>
                <span className="text-[10px] font-mono text-[var(--hm-muted)]/60 tabular-nums">
                  {group.items.length}
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
                {group.items.map((n) => renderPill(n, () => setExpanded(false)))}
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

export function GlobalSourceDock({ picker }: { picker: WorldGeoSourcePickerConfig }) {
  const groups = useMemo(() => groupNodesByContinent(picker.availableSources, source => source), [picker.availableSources]);
  return (
    <GroupedSourceDock groups={groups} count={picker.availableSources.length} currentSourceId={picker.activeSourceId}
      renderPill={(source, close) => (
        <NetworkSourcePill key={source.id} name={source.name} iata={source.iata}
          multiple={picker.availableSources.length > 1} isLockedActive={source.id === picker.activeSourceId}
          isAutoPlaying={false} srcState={source.worst_state} alertCnt={source.alert_count}
          actionLabel={source.id === picker.activeSourceId ? '当前观测源' : '设为观测源'}
          onClick={() => { picker.onSelectSource(source.id); close?.(); }} />
      )} />
  );
}
