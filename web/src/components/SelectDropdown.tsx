import React, { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react';
import { Check, ChevronDown, Search, X } from 'lucide-react';
import { GlassInput, CONTROL_SURFACE } from './ui/GlassPrimitives';
import { useIsMobile } from '../hooks/useMediaQuery';
import { Sheet } from './ui/Sheet';

type PopoverModule = Pick<typeof import('@ui-sdk/react/popover'), 'Popover' | 'PopoverContent'>;
let popoverRequest: Promise<PopoverModule | null> | undefined;

// 预热只缓存模块，不替换按钮。多个选择器共用请求，失败后允许下一次操作重试。
function loadPopover() {
  return popoverRequest ??= import('@ui-sdk/react/popover')
    .then(({ Popover, PopoverContent }) => ({ Popover, PopoverContent }))
    .catch(() => {
      popoverRequest = undefined;
      return null;
    });
}

export interface SelectOption {
  value: string;
  label: string;
  /** 与选项名称同一行的状态标签，副标题可独立显示测量数据。 */
  badge?: string;
  sublabel?: string;
  group?: string;
  disabled?: boolean;
}

export interface SelectDropdownProps {
  value: string;
  onChange: (value: string) => void;
  options: SelectOption[];
  /** 触发器可紧凑展示，列表和搜索始终保留完整名称。 */
  triggerLabel?: React.ReactNode;
  'aria-label'?: string;
  placeholder?: string;
  prefix?: string;
  /** sm = h-8 (32px, 紧凑工具栏), md = h-10 (40px, 标准行), lg = h-12 (48px, 宽松表单行) */
  size?: 'sm' | 'md' | 'lg';
  /** 选项超过阈值默认显示搜索框，也可显式指定 */
  searchable?: boolean;
  disabled?: boolean;
  className?: string;
  buttonClassName?: string;
  menuClassName?: string;
  align?: 'left' | 'right';
  title?: string;
  /** 移动端底部 Sheet 标题（缺省自动取 prefix / title / placeholder） */
  sheetTitle?: string;
}

/**
 * 全站统一液态玻璃下拉选择器：
 * - 触发器采用与 GlassButton / GlassInput 完全同平面的 Apple macOS Tahoe 纯 CSS 液态玻璃（零 backdrop-filter / 零 WebGL2 dom-snapshot）
 * - 桌面端（≥768px）：基于 UI SDK Top-Layer Popover 驱动，绝不被父级 overflow 裁切
 * - 移动端（<768px）：自动切换为 iOS 26 底部拖拽 Sheet + 48px 触控列表行
 */
export const SelectDropdown: React.FC<SelectDropdownProps> = ({
  value,
  onChange,
  options,
  triggerLabel,
  'aria-label': ariaLabel,
  placeholder = '请选择',
  prefix,
  size = 'sm',
  searchable,
  disabled = false,
  className = '',
  buttonClassName = '',
  menuClassName = '',
  align = 'left',
  title,
  sheetTitle,
}) => {
  const isMobile = useIsMobile();
  const [expanded, setOpen] = useState(false);
  const [popover, setPopover] = useState<PopoverModule | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const triggerId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const open = expanded && !disabled;
  const loading = open && !isMobile && !popover && !loadFailed;
  const [query, setQuery] = useState('');
  const [highlightIdx, setHighlightIdx] = useState(0);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const optionRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const selected = useMemo(
    () => options.find((o) => o.value === value),
    [options, value]
  );

  const enableSearch = searchable ?? (isMobile ? options.length > 8 : options.length >= 10);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return options;
    return options.filter(
      (o) =>
        o.label.toLowerCase().includes(q) ||
        o.badge?.toLowerCase().includes(q) ||
        (o.sublabel && o.sublabel.toLowerCase().includes(q)) ||
        (o.group && o.group.toLowerCase().includes(q)) ||
        o.value.toLowerCase().includes(q)
    );
  }, [options, query]);

  useEffect(() => {
    if (disabled) setOpen(false);
  }, [disabled]);

  // 仅在等待 SDK 时自行处理关闭。弹层挂载前撤掉监听，避免把 portal 中的焦点当作外部点击。
  useLayoutEffect(() => {
    if (!loading) return;
    const controller = new AbortController();
    const { signal } = controller;
    const dismissOutside = (event: Event) => {
      if (!triggerRef.current?.contains(event.target as Node)) setOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented || event.isComposing) return;
      event.preventDefault();
      setOpen(false);
      triggerRef.current?.focus({ preventScroll: true });
    };
    document.addEventListener('pointerdown', dismissOutside, { capture: true, signal });
    document.addEventListener('focusin', dismissOutside, { capture: true, signal });
    document.addEventListener('keydown', onKeyDown, { capture: true, signal });
    void loadPopover().then((module) => {
      if (signal.aborted) return;
      if (module) {
        setPopover(module);
      } else {
        setLoadFailed(true);
      }
    });
    return () => controller.abort();
  }, [loading]);

  useLayoutEffect(() => {
    if (!open) {
      setQuery('');
      setHighlightIdx(0);
      return;
    }
    if (isMobile || !popover) return;
    const selIdx = filtered.findIndex((o) => o.value === value && !o.disabled);
    const initialIdx = selIdx >= 0 ? selIdx : filtered.findIndex((o) => !o.disabled);
    setHighlightIdx(Math.max(0, initialIdx));
    // SDK 对挂载时已打开的 Popover 不主动聚焦，首次加载和后续打开统一在此处理。
    const initial = searchInputRef.current ?? optionRefs.current[initialIdx] ?? menuRef.current;
    initial?.focus({ preventScroll: true });
    optionRefs.current[initialIdx]?.scrollIntoView({ block: 'nearest' });
  }, [open, isMobile, enableSearch, popover]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!open || isMobile) return;
    setHighlightIdx(Math.max(0, filtered.findIndex((o) => !o.disabled)));
  }, [query]); // eslint-disable-line react-hooks/exhaustive-deps

  const sizeCls =
    size === 'lg'
      ? 'h-12 px-4 text-sm'
      : size === 'md'
        ? 'h-10 px-3.5 text-[13px]'
        : 'h-8 mobile:h-9 px-3 text-xs';

  const resolvedSheetTitle =
    sheetTitle ||
    (prefix ? prefix.replace(/[:：\s]+$/, '') : '') ||
    title ||
    placeholder;

  const commit = (opt: SelectOption) => {
    if (disabled || opt.disabled) return;
    onChange(opt.value);
    setOpen(false);
  };

  const moveHighlight = (next: number) => {
    setHighlightIdx(next);
    const targetBtn = optionRefs.current[next];
    if (!targetBtn) return;
    targetBtn.scrollIntoView({ block: 'nearest' });
    // 搜索框聚焦时保持输入焦点；其余场景（如焦点已在某个选项按钮上）同步移动焦点，避免 ↑↓ 与 Enter 错位
    if (document.activeElement !== searchInputRef.current) {
      targetBtn.focus({ preventScroll: true });
    }
  };

  const handleListKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Tab' && e.shiftKey) {
      const first = searchInputRef.current ?? optionRefs.current[filtered.findIndex((o) => !o.disabled)] ?? menuRef.current;
      if (e.target === first) {
        e.preventDefault();
        setOpen(false);
      }
      return;
    }
    if (filtered.length === 0 || e.nativeEvent.isComposing) return;
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      for (let step = 1; step <= filtered.length; step++) {
        const next = (highlightIdx + step) % filtered.length;
        if (!filtered[next].disabled) {
          moveHighlight(next);
          break;
        }
      }
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      for (let step = 1; step <= filtered.length; step++) {
        const next = (highlightIdx - step + filtered.length) % filtered.length;
        if (!filtered[next].disabled) {
          moveHighlight(next);
          break;
        }
      }
    } else if (e.key === 'Home') {
      const first = filtered.findIndex((o) => !o.disabled);
      if (first >= 0) {
        e.preventDefault();
        moveHighlight(first);
      }
    } else if (e.key === 'End') {
      for (let i = filtered.length - 1; i >= 0; i--) {
        if (!filtered[i].disabled) {
          e.preventDefault();
          moveHighlight(i);
          break;
        }
      }
    } else if (e.key === 'Enter') {
      const activeEl = e.target as HTMLElement | null;
      // 焦点在具体选项按钮或清空按钮上时放行原生点击激活，避免提交与焦点不一致的旧高亮项
      if (activeEl?.closest('button')) return;
      const target = filtered[highlightIdx];
      if (target && !target.disabled) {
        e.preventDefault();
        commit(target);
      }
    }
  };

  const triggerInner = (
    <>
      {triggerLabel ?? <span className="truncate flex items-center gap-1.5 min-w-0">
        {prefix && <span className="opacity-60 shrink-0 font-normal">{prefix}</span>}
        <span className={selected ? 'truncate font-medium' : 'truncate opacity-55 font-normal'}>
          {selected ? selected.label : placeholder}
        </span>
      </span>}
      <ChevronDown
        className={`size-3.5 opacity-60 shrink-0 transition-transform duration-200 motion-reduce:transition-none ${
          open ? 'rotate-180 opacity-100' : ''
        } ${loading ? 'motion-safe:animate-pulse' : ''}`}
      />
    </>
  );

  // 老标签页遇到静态文件替换或临时断网时，沿用已加载的选择面板，不丢表单。
  if (isMobile || (loadFailed && open)) {
    return (
      <div className={`relative inline-block ${className}`}>
        <button
          ref={triggerRef}
          id={triggerId}
          type="button"
          disabled={disabled}
          title={title}
          aria-label={ariaLabel}
          aria-haspopup="listbox"
          aria-expanded={open}
          onClick={() => !disabled && setOpen(true)}
          className={`w-full inline-flex items-center justify-between gap-2 rounded-[var(--hm-control-radius)] text-left outline-none select-none transition-[transform,scale,background-color,border-color,box-shadow] duration-150 ease-out active:scale-[0.98] motion-reduce:active:scale-100 disabled:opacity-40 disabled:cursor-not-allowed disabled:active:scale-100 motion-reduce:transition-none ${CONTROL_SURFACE} ${sizeCls} ${buttonClassName}`}
        >
          {triggerInner}
        </button>

        {open && (
          <Sheet
            open
            onClose={() => setOpen(false)}
            variant="auto"
            desktop={loadFailed ? 'dialog' : 'none'}
            title={resolvedSheetTitle}
            bodyClassName="p-0"
          >
            {enableSearch && (
              <div className="sticky top-0 z-10 px-4 py-3 bg-[var(--hm-surface-solid)] border-b border-[var(--hm-border)]">
                <GlassInput
                  size="md"
                  value={query}
                  onValueChange={setQuery}
                  placeholder="搜索选项…"
                  clearLabel="清空搜索"
                  start={<Search className="size-4" />}
                  className="w-full"
                />
              </div>
            )}

            <div role="listbox" className="divide-y divide-[var(--hm-border)]">
              {filtered.length === 0 ? (
                <div className="px-4 py-10 text-center text-sm text-[var(--hm-muted)]">无匹配项</div>
              ) : (
                filtered.map((opt, idx) => {
                  const isSel = opt.value === value;
                  const showGroupHeader = Boolean(opt.group) && (idx === 0 || filtered[idx - 1]?.group !== opt.group);
                  return (
                    <React.Fragment key={opt.value}>
                      {showGroupHeader && (
                        <div className="px-4 py-1.5 text-[11px] font-semibold tracking-wide text-[var(--hm-muted)] bg-[var(--hm-surface-2)]/80 select-none">
                          {opt.group}
                        </div>
                      )}
                      <button
                        type="button"
                        role="option"
                        aria-selected={isSel}
                        disabled={opt.disabled}
                        onClick={() => commit(opt)}
                        className={`w-full min-h-[48px] px-4 py-2.5 text-left flex items-center justify-between gap-3 transition ${
                          opt.disabled
                            ? 'opacity-40 cursor-not-allowed'
                            : isSel
                              ? 'bg-hm-accent/10 text-hm-accent font-semibold'
                              : 'text-[var(--hm-text)] active:bg-black/5 dark:active:bg-white/8'
                        }`}
                      >
                        <div className="min-w-0 flex-1">
                          <div className="flex min-w-0 items-center gap-1.5 text-sm">
                            <span className="truncate">{opt.label}</span>
                            {opt.badge && <span className="hm-option-badge">{opt.badge}</span>}
                          </div>
                          {opt.sublabel && (
                            <div className="text-xs text-[var(--hm-muted)] truncate font-mono mt-0.5">
                              {opt.sublabel}
                            </div>
                          )}
                        </div>
                        {isSel && <Check className="size-4 text-hm-accent shrink-0" />}
                      </button>
                    </React.Fragment>
                  );
                })
              )}
            </div>
          </Sheet>
        )}
      </div>
    );
  }

  const warmPopover = !disabled && !popover ? loadPopover : undefined;
  const openPopover = () => {
    setLoadFailed(false);
    setOpen(true);
  };

  return (
    <div className={`relative inline-block ${className}`}>
      <button
        ref={triggerRef}
        id={triggerId}
        type="button"
        disabled={disabled}
        title={title}
        aria-label={ariaLabel}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open && popover ? `${triggerId}-list` : undefined}
        aria-busy={loading || undefined}
        onPointerEnter={warmPopover}
        onFocus={warmPopover}
        onClick={() => (open ? setOpen(false) : openPopover())}
        onKeyDown={(event) => {
          if (!open && (event.key === 'ArrowDown' || event.key === 'ArrowUp')) {
            event.preventDefault();
            openPopover();
          }
        }}
        className={`w-full inline-flex items-center justify-between gap-2 rounded-[var(--hm-control-radius)] text-left outline-none select-none cursor-pointer transition-[transform,scale,background-color,border-color,box-shadow] duration-150 ease-out active:scale-[0.98] motion-reduce:active:scale-100 focus-visible:ring-2 focus-visible:ring-hm-focus focus-visible:ring-offset-2 disabled:cursor-not-allowed disabled:opacity-40 disabled:active:scale-100 motion-reduce:transition-none ${CONTROL_SURFACE} ${sizeCls} ${buttonClassName}`}
      >
        {triggerInner}
      </button>
      {popover && (
        <popover.Popover
          open={open}
          onOpenChange={(next, details) => {
            // 原生锚点的点击由按钮负责切换，避免 SDK 在 pointerdown 关闭后被 click 再次打开。
            const target = details.event?.target;
            if (
              (details.reason === 'outside-press' || details.reason === 'focus-out') &&
              target instanceof Node && triggerRef.current?.contains(target)
            ) {
              details.cancel();
              return;
            }
            setOpen(next);
          }}
        >
          <popover.PopoverContent
            ref={menuRef}
            anchor={triggerRef.current}
            aria-labelledby={triggerId}
            initialFocus="none"
            finalFocus={() => triggerRef.current}
            data-glass-popup=""
            data-glass-skip=""
            side="bottom"
            align={align === 'right' ? 'end' : 'start'}
            sideOffset={8}
            onKeyDown={handleListKeyDown}
            className={`hm-glass-popover hm-anim-dialog min-w-[max(var(--anchor-width,160px),180px)] max-w-[min(360px,calc(100vw-1rem))] rounded-[14px] p-1.5 text-[13px] outline-none z-[120] ${menuClassName}`}
          >
            {() => (
              <div id={`${triggerId}-list`} data-glass-list="" role="listbox" aria-label={resolvedSheetTitle} className="flex flex-col">
                {enableSearch && (
                  <div className="px-1 pt-0.5 pb-1.5 mb-1 border-b border-current/10">
                    <div className="relative flex items-center">
                      <Search className="size-3.5 opacity-55 absolute left-2.5 pointer-events-none" />
                      <input
                        ref={searchInputRef}
                        value={query}
                        onChange={(e) => setQuery(e.target.value)}
                        placeholder="筛选选项…"
                        aria-label="筛选选项"
                        className="w-full h-8 pl-8 pr-7 rounded-lg bg-current/8 text-xs outline-none placeholder:opacity-55 focus-visible:ring-2 focus-visible:ring-hm-focus"
                      />
                      {query && (
                        <button
                          type="button"
                          onClick={() => {
                            setQuery('');
                            searchInputRef.current?.focus();
                          }}
                          aria-label="清空筛选"
                          className="absolute right-2 p-0.5 rounded-full opacity-60 hover:opacity-100"
                        >
                          <X className="size-3" />
                        </button>
                      )}
                    </div>
                  </div>
                )}

                <div className="max-h-72 overflow-y-auto overscroll-contain rounded-[10px] space-y-0.5">
                  {filtered.length === 0 ? (
                    <div className="px-3 py-5 text-center text-xs opacity-60">无匹配项</div>
                  ) : (
                    filtered.map((opt, idx) => {
                      const isSel = opt.value === value;
                      const isHi = idx === highlightIdx;
                      const showGroupHeader = Boolean(opt.group) && (idx === 0 || filtered[idx - 1]?.group !== opt.group);
                      return (
                        <React.Fragment key={opt.value}>
                          {showGroupHeader && (
                            <div
                              className={`px-3 pt-2 pb-1 text-[10.5px] font-semibold tracking-wider text-[var(--hm-muted)] opacity-75 select-none ${
                                idx > 0 ? 'mt-1 border-t border-current/8' : 'pt-1'
                              }`}
                            >
                              {opt.group}
                            </div>
                          )}
                          <button
                            ref={(el) => {
                              optionRefs.current[idx] = el;
                            }}
                            type="button"
                            role="option"
                            data-glass-pick=""
                            aria-selected={isSel}
                            disabled={opt.disabled}
                            data-disabled={opt.disabled ? '' : undefined}
                            onMouseEnter={() => !opt.disabled && setHighlightIdx(idx)}
                            onFocus={() => !opt.disabled && setHighlightIdx(idx)}
                            onClick={() => commit(opt)}
                            style={{ '--glass-i': Math.min(idx, 10) } as CSSProperties}
                            className={`relative w-full min-h-[34px] px-3 py-1.5 text-left rounded-lg flex items-center justify-between gap-2.5 outline-none select-none transition-colors duration-100 ${
                              opt.disabled
                                ? 'opacity-40 cursor-not-allowed'
                                : isSel
                                  ? 'bg-hm-accent/14 text-hm-accent font-semibold'
                                  : isHi
                                    ? 'bg-current/10'
                                    : 'hover:bg-current/8'
                            }`}
                          >
                            <div className="min-w-0 flex-1">
                              <div className="flex min-w-0 items-center gap-1.5 text-xs leading-snug">
                                <span className="truncate">{opt.label}</span>
                                {opt.badge && <span className="hm-option-badge">{opt.badge}</span>}
                              </div>
                              {opt.sublabel && (
                                <div className="text-[10.5px] opacity-60 truncate font-mono leading-tight mt-0.5">
                                  {opt.sublabel}
                                </div>
                              )}
                            </div>
                            {isSel && <Check className="size-3.5 shrink-0 text-hm-accent" />}
                          </button>
                        </React.Fragment>
                      );
                    })
                  )}
                </div>
              </div>
            )}
          </popover.PopoverContent>
        </popover.Popover>
      )}
    </div>
  );
};
