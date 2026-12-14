import {
  Children,
  cloneElement,
  createContext,
  isValidElement,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ButtonHTMLAttributes,
  type ChangeEvent,
  type ComponentProps,
  type CSSProperties,
  type FocusEvent,
  type HTMLAttributes,
  type InputHTMLAttributes,
  type KeyboardEvent,
  type LabelHTMLAttributes,
  type MouseEvent,
  type PointerEvent,
  type ReactElement,
  type ReactNode,
  type Ref,
} from 'react';
import type { FieldErrorProps } from '@ui-sdk/react/field';
import type { GlassMaterial } from '@/components/liquid-glass/glass-layer';
import type { GlassInputProps, GlassInputSize } from '@/components/liquid-glass/glass-input';
import type { GlassButtonProps, GlassButtonSize } from '@/components/liquid-glass/glass-button';
import type {
  GlassButtonGroupItemProps,
  GlassButtonGroupOrientation,
  GlassButtonGroupProps,
  GlassButtonGroupSize,
} from '@/components/liquid-glass/glass-button-group';

export type { GlassInputProps, GlassInputSize };
export type {
  GlassButtonProps,
  GlassButtonSize,
  GlassButtonGroupProps,
  GlassButtonGroupItemProps,
  GlassButtonGroupSize,
  GlassButtonGroupOrientation,
};

// 与官方 liquid-glass/glass-input.tsx 保持逐字一致的轻量内联常量，
// 彻底切断首屏对 vendor-glass-core 与 @ui-sdk 的静态导入链。
const INPUT_SHAKE = { x: [0, -2, 2, -2, 2, 0], ms: 200, ease: 'cubic-bezier(.42,0,1,1)' } as const;

let glassTempoInitialized = false;

/** 仅在真正按需加载 WebGL2 官方玻璃组件时初始化全局 quick 节奏（250ms 物理弹性） */
export function ensureQuickGlassTempo(): void {
  if (glassTempoInitialized) return;
  glassTempoInitialized = true;
  void import('@/components/liquid-glass/engine')
    .then(({ setGlassTempo }) => setGlassTempo('quick'))
    .catch(() => {
      glassTempoInitialized = false;
    });
}

const useIsomorphicLayoutEffect = typeof window !== 'undefined' ? useLayoutEffect : useEffect;

function assignRef<T>(ref: Ref<T> | undefined, value: T | null): void {
  if (!ref) return;
  if (typeof ref === 'function') {
    ref(value);
  } else {
    (ref as { current: T | null }).current = value;
  }
}

// ---------------------------------------------------------------------------
// 轻量原生语义表单域容器（零 @ui-sdk 运行时依赖）
// ---------------------------------------------------------------------------

interface FieldContextValue {
  id: string;
  name?: string;
  disabled?: boolean;
  invalid?: boolean;
}

const FieldContext = createContext<FieldContextValue | null>(null);

export interface GlassFieldProps extends HTMLAttributes<HTMLDivElement> {
  name?: string;
  disabled?: boolean;
  invalid?: boolean;
  children?: ReactNode;
}

export function GlassField({
  name,
  disabled,
  invalid,
  children,
  ...rest
}: GlassFieldProps) {
  const autoId = useId();
  const value = useMemo<FieldContextValue>(
    () => ({ id: autoId, name, disabled, invalid }),
    [autoId, name, disabled, invalid],
  );
  return (
    <FieldContext.Provider value={value}>
      <div
        data-slot="field"
        data-disabled={disabled ? '' : undefined}
        data-invalid={invalid ? '' : undefined}
        {...rest}
      >
        {children}
      </div>
    </FieldContext.Provider>
  );
}

export type GlassFieldLabelProps = LabelHTMLAttributes<HTMLLabelElement>;

export function GlassFieldLabel({ htmlFor, children, ...rest }: GlassFieldLabelProps) {
  const fieldCtx = useContext(FieldContext);
  return (
    <label htmlFor={htmlFor ?? fieldCtx?.id} {...rest}>
      {children}
    </label>
  );
}

function matchesValidity(
  control: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement,
  match: FieldErrorProps['match'],
): boolean {
  if (match === undefined) return !control.validity.valid;
  if (typeof match === 'boolean') return match ? !control.validity.valid : false;
  if (typeof match === 'string') return Boolean(control.validity[match as keyof ValidityState]);
  return false;
}

export type GlassInputErrorProps = {
  children: ReactNode;
  match?: FieldErrorProps['match'];
  hideAfter?: number;
  onShownChange?: (shown: boolean) => void;
  className?: string;
};

/**
 * 轻量内联表单错误提示胶囊（纯原生语义 HTML，零 glass-layer/@ui-sdk 依赖）：
 * 在 submit invalid 时弹出并在 hideAfter ms 后平滑淡出，同步提供屏幕阅读器 alert 播报。
 */
export function GlassInputError({
  children,
  match,
  hideAfter = 2000,
  onShownChange,
  className = '',
}: GlassInputErrorProps) {
  const anchorRef = useRef<HTMLDivElement>(null);
  const [visible, setVisible] = useState(false);
  const [pulseKey, setPulseKey] = useState(0);
  const bornRef = useRef(-Infinity);
  const matchRef = useRef(match);
  matchRef.current = match;

  const triggerShow = useCallback(() => {
    bornRef.current = typeof performance !== 'undefined' ? performance.now() : Date.now();
    setVisible(true);
    setPulseKey((k) => k + 1);
  }, []);

  useEffect(() => {
    const control = anchorRef.current
      ?.closest('[data-slot="field"]')
      ?.querySelector<HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement>('input, textarea, select');
    if (!control) return;
    const onInvalid = () => {
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
      if (matchesValidity(control, matchRef.current) && now - bornRef.current > 100) {
        triggerShow();
      }
    };
    const onInput = () => {
      if (!matchesValidity(control, matchRef.current)) {
        setVisible(false);
      }
    };
    control.addEventListener('invalid', onInvalid);
    control.addEventListener('input', onInput);
    return () => {
      control.removeEventListener('invalid', onInvalid);
      control.removeEventListener('input', onInput);
    };
  }, [triggerShow]);

  useEffect(() => {
    if (!visible || !hideAfter) return;
    const id = window.setTimeout(() => setVisible(false), hideAfter);
    return () => window.clearTimeout(id);
  }, [visible, pulseKey, hideAfter]);

  const tellRef = useRef(onShownChange);
  tellRef.current = onShownChange;
  const toldRef = useRef(false);
  useIsomorphicLayoutEffect(() => {
    if (visible === toldRef.current) return;
    toldRef.current = visible;
    tellRef.current?.(visible);
  }, [visible]);

  return (
    <div ref={anchorRef} className="relative h-0">
      <div role="alert" aria-live="polite" className="sr-only">
        {visible ? children : null}
      </div>
      {visible && (
        <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-1 z-10 grid justify-items-center">
          <span
            key={pulseKey}
            className={`hm-anim-dialog rounded-full bg-[#CE2C3C]/12 px-3.5 py-1.5 text-xs font-medium leading-4 whitespace-nowrap text-[#A12D39] dark:bg-[#FF5C6C]/18 dark:text-[#FFA3AC] ${className}`}
          >
            {children}
          </span>
        </div>
      )}
    </div>
  );
}

// 单例主题订阅：监听 documentElement.class 与 data-theme（供图表与 3D 地球等组件响应主题切换）
const themeListeners = new Set<() => void>();
let themeObserver: MutationObserver | null = null;

function readIsDarkTheme(): boolean {
  if (typeof document === 'undefined') return true;
  const el = document.documentElement;
  if (el.classList.contains('light') || el.getAttribute('data-theme') === 'light') return false;
  if (el.classList.contains('dark') || el.getAttribute('data-theme') === 'dark') return true;
  return true;
}

function subscribeTheme(listener: () => void): () => void {
  themeListeners.add(listener);
  if (typeof document !== 'undefined' && !themeObserver) {
    themeObserver = new MutationObserver(() => {
      themeListeners.forEach((fn) => fn());
    });
    themeObserver.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['class', 'data-theme'],
    });
  }
  return () => {
    themeListeners.delete(listener);
    if (themeListeners.size === 0 && themeObserver) {
      themeObserver.disconnect();
      themeObserver = null;
    }
  };
}

export function useIsDarkTheme(): boolean {
  return useSyncExternalStore(subscribeTheme, readIsDarkTheme, () => true);
}

const BUTTON_SIZES: Record<GlassButtonSize, string> = {
  sm: 'h-8 gap-1.5 px-3.5 text-xs [&_svg]:size-3.5',
  md: 'h-10 gap-2 px-4.5 text-[13.5px] [&_svg]:size-4',
  lg: 'h-12 gap-2 px-6 text-[15px] [&_svg]:size-[18px]',
  xl: 'h-16 gap-2.5 px-8 text-lg [&_svg]:size-5',
};

export type GlassButtonTone = 'neutral' | 'warn' | 'ok' | 'danger';

/** 下拉框与按钮共用同一控件表面。 */
export const CONTROL_SURFACE = 'hm-control';

const CONTROL_FALLBACK: Record<GlassMaterial, string> = {
  clear: CONTROL_SURFACE,
  tinted: 'hm-control-tinted',
};

const CLEAR_TONE_FALLBACK: Record<Exclude<GlassButtonTone, 'neutral'>, string> = {
  warn: 'hm-control-warn',
  ok: 'hm-control-ok',
  danger: 'hm-control-danger',
};

export type UnifiedGlassButtonProps = GlassButtonProps & {
  /** 克制语义液态玻璃色调（仅对 clear 生效，避免滥用高饱和实心色块） */
  tone?: GlassButtonTone;
};

/**
 * 全站统一轻盈液态玻璃按钮：
 * - 纯物理 CSS 样式 + 原生 <button>（零 GlassLayer / 零 backdrop-filter / 零 @ui-sdk 运行时）
 * - 完整保留 Promise pending 防重入语义、focusableWhenDisabled、ref 透传、asChild、icon、tone、material="clear"|"tinted"
 */
export function GlassButton({
  children,
  material = 'clear',
  tone = 'neutral',
  size = 'md',
  icon,
  iconPosition = 'end',
  tint: _tint,
  pull: _pull,
  asChild = false,
  tempo: _tempo,
  disabled,
  focusableWhenDisabled = false,
  pendingAnnouncement: _pendingAnnouncement,
  debug: _debug,
  onClick,
  style,
  className = '',
  type = 'button',
  ...rest
}: UnifiedGlassButtonProps) {
  const [pending, setPending] = useState(false);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const own = asChild
    ? `${(Children.only(children) as ReactElement<{ className?: string }>).props.className ?? ''} ${className}`
    : className;
  const corners = /(^|\s)!?rounded-/.test(own) ? '' : 'rounded-[var(--hm-control-radius)]';
  const surfaceCls =
    material === 'clear' && tone !== 'neutral'
      ? CLEAR_TONE_FALLBACK[tone]
      : CONTROL_FALLBACK[material];
  const transitionCls =
    material === 'tinted'
      ? 'transition-[transform,scale,background-color,border-color,box-shadow,filter] duration-150 ease-out active:scale-[0.97] disabled:active:scale-100 aria-disabled:active:scale-100 motion-reduce:transition-none motion-reduce:active:scale-100'
      : 'transition-[transform,scale,background-color,border-color,box-shadow] duration-150 ease-out active:scale-[0.97] disabled:active:scale-100 aria-disabled:active:scale-100 motion-reduce:transition-none motion-reduce:active:scale-100';
  const classes = `inline-flex shrink-0 cursor-pointer items-center justify-center ${corners} font-semibold whitespace-nowrap select-none outline-none focus-visible:ring-2 focus-visible:ring-hm-focus focus-visible:ring-offset-2 focus-visible:ring-offset-[var(--hm-bg)] disabled:cursor-not-allowed disabled:opacity-40 aria-disabled:opacity-40 [&_svg]:shrink-0 ${transitionCls} ${BUTTON_SIZES[size]} ${surfaceCls}`;

  const isDisabled = Boolean(disabled);
  const nativeDisabled = isDisabled && !focusableWhenDisabled;
  const ariaDisabledAttr =
    (isDisabled && focusableWhenDisabled) || pending
      ? true
      : rest['aria-disabled'];
  const resolvedStyle: CSSProperties | undefined =
    typeof style === 'function' ? style({ disabled: isDisabled, pending, error: null }) : style;

  const handleClick = (event: MouseEvent<HTMLButtonElement>) => {
    if (isDisabled || pending) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    if (!onClick) return;
    const details = {
      source: event.detail === 0 ? 'keyboard' : 'pointer',
    } as Parameters<NonNullable<GlassButtonProps['onClick']>>[1];
    const ret = onClick(event, details);
    if (ret && typeof (ret as PromiseLike<unknown>).then === 'function') {
      setPending(true);
      Promise.resolve(ret).finally(() => {
        if (mountedRef.current) setPending(false);
      });
    }
  };

  const renderContent = (label: ReactNode) => {
    const hasLabel = label !== undefined && label !== null && label !== false && label !== '';
    return (
      <>
        {icon && iconPosition === 'start' && icon}
        {hasLabel ? label : null}
        {icon && iconPosition === 'end' && icon}
      </>
    );
  };

  if (asChild) {
    const child = Children.only(children) as ReactElement<{
      className?: string;
      style?: CSSProperties;
      children?: ReactNode;
    }>;
    return cloneElement(
      child,
      {
        ...rest,
        disabled: nativeDisabled || undefined,
        'aria-disabled': ariaDisabledAttr,
        'aria-busy': pending || rest['aria-busy'],
        'data-pending': pending ? '' : undefined,
        style: resolvedStyle ? { ...resolvedStyle, ...child.props.style } : child.props.style,
        onClick: onClick ? handleClick : undefined,
        className: `${classes} ${child.props.className ?? ''} ${className}`,
      } as Record<string, unknown>,
      renderContent(child.props.children),
    );
  }

  const nativeProps = rest as Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'type' | 'className' | 'style' | 'disabled' | 'onClick'> & {
    ref?: Ref<HTMLButtonElement>;
  };

  return (
    <button
      {...nativeProps}
      type={type}
      disabled={nativeDisabled}
      aria-disabled={ariaDisabledAttr}
      aria-busy={pending || nativeProps['aria-busy']}
      data-pending={pending ? '' : undefined}
      style={resolvedStyle}
      onClick={onClick || isDisabled || pending ? handleClick : undefined}
      className={`${classes} ${className}`}
    >
      {renderContent(children)}
    </button>
  );
}

// ---------------------------------------------------------------------------
// 全站统一轻盈液态玻璃输入框（纯原生 <input>，零 @ui-sdk 运行时依赖）
// ---------------------------------------------------------------------------

export type UnifiedGlassInputProps = GlassInputProps & {
  /** 外部显式校验错误态（同步透传 aria-invalid） */
  invalid?: boolean;
};

const INPUT_SIZES: Record<GlassInputSize, { h: number; pad: number; text: string; icon: string; clear: string }> = {
  sm: { h: 32, pad: 12, text: 'text-[16px] sm:text-[13px]', icon: '[&_svg]:size-3.5', clear: 'size-5 [&_svg]:size-3' },
  md: { h: 40, pad: 16, text: 'text-[16px] sm:text-sm', icon: '[&_svg]:size-4', clear: 'size-6 [&_svg]:size-3.5' },
  lg: { h: 48, pad: 18, text: 'text-[16px]', icon: '[&_svg]:size-[18px]', clear: 'size-7 [&_svg]:size-3.5' },
};

const ClearCross = () => (
  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={2.4} strokeLinecap="round" aria-hidden="true">
    <path d="M7 7l10 10M17 7 7 17" />
  </svg>
);

/**
 * 全站统一轻盈液态玻璃输入框：
 * - 基于原生 <input> 与 FieldContext（支持 GlassField / GlassFieldLabel / GlassInputError / ref / onValueChange / onChange）
 * - 零 GlassLayer、零 backdrop-filter、零 @ui-sdk 运行时，内置清除按钮与 主题 focus-within 光环
 */
export function GlassInput({
  size = 'md',
  start,
  end,
  clearable = true,
  clearLabel = 'Clear',
  shake = true,
  material = 'clear',
  tint: _tint,
  blur: _blur,
  optics: _optics,
  invalid,
  className = '',
  inputClassName = '',
  controller: _controller,
  debug: _debug,
  children: _children,
  style,
  ref,
  id,
  name,
  value,
  defaultValue,
  onValueChange,
  onChange,
  onInvalid,
  disabled,
  readOnly,
  ...rest
}: UnifiedGlassInputProps) {
  const fieldCtx = useContext(FieldContext);
  const s = INPUT_SIZES[size];
  const [typed, setTyped] = useState(() => (defaultValue ?? '') !== '');
  const effDisabled = disabled ?? fieldCtx?.disabled;
  const filled = value !== undefined ? value !== '' : typed;
  const showClear = clearable && filled && !effDisabled && !readOnly;
  const hostRef = useRef<HTMLDivElement>(null);
  const inputElRef = useRef<HTMLInputElement | null>(null);
  const shakeAnimRef = useRef<Animation | undefined>(undefined);
  const isInvalid = Boolean(
    invalid || fieldCtx?.invalid || rest['aria-invalid'] === true || rest['aria-invalid'] === 'true',
  );
  const prevInvalidRef = useRef<boolean>(isInvalid);

  const setInputRef = useCallback(
    (node: HTMLInputElement | null) => {
      inputElRef.current = node;
      assignRef(ref as Ref<HTMLInputElement> | undefined, node);
    },
    [ref],
  );

  const playShake = useCallback(() => {
    if (!shake) return;
    if (typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    const host = hostRef.current;
    const target = host?.closest<HTMLElement>('[data-slot="field"]') ?? host;
    if (!target || typeof target.animate !== 'function') return;
    const running = shakeAnimRef.current;
    if (running?.playState === 'running' && Number(running.currentTime ?? 0) < 60) return;
    running?.cancel();
    shakeAnimRef.current = target.animate(
      INPUT_SHAKE.x.map((x) => ({ transform: `translateX(${x}px)`, easing: INPUT_SHAKE.ease })),
      { duration: INPUT_SHAKE.ms },
    );
  }, [shake]);

  // 仅在 invalid prop 从 false 变为 true 时触发摇晃（移除每实例独立 MutationObserver）
  useEffect(() => {
    const was = prevInvalidRef.current;
    prevInvalidRef.current = isInvalid;
    if (isInvalid && !was) {
      playShake();
    }
  }, [isInvalid, playShake]);

  useEffect(() => {
    return () => {
      shakeAnimRef.current?.cancel();
    };
  }, []);

  const makeValueDetails = (reason: 'input-change' | 'clear-press', nativeEvent: Event) => {
    let canceled = false;
    return {
      reason,
      event: nativeEvent,
      source: 'user',
      cancel() {
        canceled = true;
      },
      get canceled() {
        return canceled;
      },
      get isCanceled() {
        return canceled;
      },
    } as unknown as Parameters<NonNullable<GlassInputProps['onValueChange']>>[1];
  };

  const handleHostMouseDown = (event: MouseEvent<HTMLDivElement>) => {
    const target = event.target as HTMLElement | null;
    if (!target || target === inputElRef.current || target.closest('button')) return;
    if (!effDisabled) {
      event.preventDefault();
      inputElRef.current?.focus();
    }
  };

  const handleClear = (event: MouseEvent<HTMLButtonElement>) => {
    event.stopPropagation();
    const inputEl = inputElRef.current;
    if (inputEl) {
      const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set;
      if (setter && inputEl.value !== '') {
        setter.call(inputEl, '');
      } else if (inputEl.value !== '') {
        inputEl.value = '';
      }
      if (onChange) {
        onChange({
          ...event,
          target: inputEl,
          currentTarget: inputEl,
          type: 'change',
        } as unknown as ChangeEvent<HTMLInputElement>);
      }
    }
    onValueChange?.('', makeValueDetails('clear-press', event.nativeEvent));
    if (value === undefined) {
      setTyped(false);
    }
    inputEl?.focus();
  };

  const width = /(^|\s)!?(w-|max-w-full)/.test(className) ? '' : 'w-72 max-w-full';
  const corners = /(^|\s)!?rounded-/.test(className) ? '' : 'rounded-[var(--hm-control-radius)]';
  const surfaceCls = material === 'clear' ? 'hm-field' : 'hm-field-tinted';
  const resolvedStyle: CSSProperties | undefined =
    typeof style === 'function'
      ? style({
          value: value ?? inputElRef.current?.value ?? '',
          filled,
          disabled: Boolean(effDisabled),
          readOnly: Boolean(readOnly),
          required: Boolean(rest.required),
        } as never)
      : style;
  const nativeInputRest = rest as Omit<
    InputHTMLAttributes<HTMLInputElement>,
    'className' | 'size' | 'style' | 'value' | 'defaultValue' | 'onChange' | 'onInvalid' | 'disabled' | 'readOnly' | 'id' | 'name' | 'children'
  >;

  return (
    <div
      ref={hostRef}
      data-hm-glass-input=""
      data-invalid={isInvalid ? '' : undefined}
      onMouseDown={handleHostMouseDown}
      style={{
        height: s.h,
        paddingLeft: s.pad,
        paddingRight: clearable ? Math.max(6, s.pad - 4) : s.pad,
      }}
      className={`relative inline-flex shrink-0 cursor-text items-center gap-2 ${corners} transition-[background-color,border-color,box-shadow] duration-150 ease-out has-[input:disabled]:cursor-not-allowed has-[input:disabled]:opacity-40 ${s.text} ${s.icon} ${width} ${surfaceCls} ${className}`}
    >
      {start && <span className="flex shrink-0 items-center whitespace-nowrap opacity-60 select-none">{start}</span>}
      <input
        {...nativeInputRest}
        ref={setInputRef}
        id={id ?? fieldCtx?.id}
        name={name ?? fieldCtx?.name}
        value={value}
        defaultValue={defaultValue}
        disabled={effDisabled}
        readOnly={readOnly}
        style={resolvedStyle}
        aria-invalid={isInvalid ? true : nativeInputRest['aria-invalid']}
        onInvalid={(e) => {
          playShake();
          onInvalid?.(e);
        }}
        onChange={(e) => {
          const next = e.currentTarget.value;
          if (value === undefined) setTyped(next !== '');
          onChange?.(e);
          onValueChange?.(next, makeValueDetails('input-change', e.nativeEvent));
        }}
        className={`h-full min-w-0 flex-1 bg-transparent font-medium outline-none placeholder:font-normal placeholder:text-[var(--hm-muted)] disabled:cursor-not-allowed ${inputClassName}`}
      />
      {end && <span className="flex shrink-0 items-center whitespace-nowrap opacity-60 select-none">{end}</span>}
      {clearable && showClear && (
        <button
          type="button"
          aria-label={clearLabel}
          onClick={handleClear}
          className={`inline-flex shrink-0 cursor-pointer items-center justify-center rounded-full bg-black/[0.08] text-current/65 outline-none transition-[transform,scale,background-color,color,opacity] duration-150 ease-out hover:bg-black/[0.14] hover:text-current active:scale-[0.90] motion-reduce:transition-none motion-reduce:active:scale-100 focus-visible:ring-2 focus-visible:ring-hm-focus dark:bg-white/[0.14] dark:text-white/70 dark:hover:bg-white/[0.22] dark:hover:text-white ${s.clear}`}
        >
          <ClearCross />
        </button>
      )}
    </div>
  );
}

// ---------------------------------------------------------------------------
// 全站统一轻盈液态玻璃按钮组（纯原生 ARIA toolbar + 方向键 roving 导航）
// ---------------------------------------------------------------------------

type GroupState = { size: GlassButtonGroupSize; vertical: boolean; disabled: boolean };
const GroupContext = createContext<GroupState>({ size: 'md', vertical: false, disabled: false });
const BarContext = createContext(false);

const GROUP_BODIES: Record<GlassButtonGroupSize, { pad: string; stacked: string }> = {
  sm: { pad: 'p-0.5', stacked: 'rounded-[10px]' },
  md: { pad: 'p-1', stacked: 'rounded-[12px]' },
  lg: { pad: 'p-1', stacked: 'rounded-[14px]' },
};
const GROUP_RULES: Record<GlassButtonGroupSize, string> = { sm: 'h-3.5', md: 'h-4', lg: 'h-5' };
const GROUP_ITEMS: Record<GlassButtonGroupSize, string> = {
  sm: 'h-7 min-w-7 gap-1.5 px-2.5 text-xs [&_svg]:size-3.5',
  md: 'h-8 min-w-8 gap-2 px-3 text-[13.5px] [&_svg]:size-4',
  lg: 'h-10 min-w-10 gap-2 px-4 text-[15px] [&_svg]:size-[18px]',
};
const GROUP_ITEMS_REVEAL: Record<GlassButtonGroupSize, string> = {
  sm: 'h-7 min-w-7 text-xs [&_svg]:size-3.5',
  md: 'h-8 min-w-8 text-[13.5px] [&_svg]:size-4',
  lg: 'h-10 min-w-10 text-[15px] [&_svg]:size-[18px]',
};
const GROUP_PADS: Record<GlassButtonGroupSize, number> = { sm: 10, md: 12, lg: 16 };
const GROUP_GAPS: Record<GlassButtonGroupSize, number> = { sm: 6, md: 8, lg: 8 };

type FrameProps = Pick<
  GlassButtonGroupProps,
  'children' | 'orientation' | 'disabled' | 'loop' | 'className'
> &
  Omit<HTMLAttributes<HTMLDivElement>, 'children' | 'className'>;

function GroupFrame({ children, orientation = 'horizontal', disabled, loop = true, onKeyDown, ...rest }: FrameProps) {
  const nested = useContext(BarContext);

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    onKeyDown?.(event);
    if (event.defaultPrevented || nested) return;
    const prevKey = orientation === 'vertical' ? 'ArrowUp' : 'ArrowLeft';
    const nextKey = orientation === 'vertical' ? 'ArrowDown' : 'ArrowRight';
    if (event.key !== prevKey && event.key !== nextKey && event.key !== 'Home' && event.key !== 'End') return;
    const items = Array.from(
      event.currentTarget.querySelectorAll<HTMLElement>('button:not(:disabled), a[href]:not([aria-disabled="true"])'),
    );
    if (items.length === 0) return;
    const currentIdx = items.indexOf(document.activeElement as HTMLElement);
    let nextIdx = currentIdx;
    if (event.key === 'Home') nextIdx = 0;
    else if (event.key === 'End') nextIdx = items.length - 1;
    else if (event.key === nextKey) {
      nextIdx = currentIdx < 0 ? 0 : currentIdx + 1 >= items.length ? (loop ? 0 : items.length - 1) : currentIdx + 1;
    } else if (event.key === prevKey) {
      nextIdx = currentIdx < 0 ? items.length - 1 : currentIdx - 1 < 0 ? (loop ? items.length - 1 : 0) : currentIdx - 1;
    }
    if (nextIdx >= 0 && items[nextIdx]) {
      event.preventDefault();
      items[nextIdx].focus();
    }
  };

  if (nested) {
    return (
      <div
        role="group"
        aria-disabled={disabled || undefined}
        data-disabled={disabled ? '' : undefined}
        onKeyDown={onKeyDown}
        {...rest}
      >
        {children}
      </div>
    );
  }
  return (
    <div
      role="toolbar"
      aria-orientation={orientation}
      aria-disabled={disabled || undefined}
      data-disabled={disabled ? '' : undefined}
      onKeyDown={handleKeyDown}
      {...rest}
    >
      <BarContext.Provider value>{children}</BarContext.Provider>
    </div>
  );
}

export type UnifiedGlassButtonGroupProps = GlassButtonGroupProps;

export function GlassButtonGroup({
  children,
  orientation = 'horizontal',
  size = 'md',
  material = 'clear',
  tint: _tint,
  tempo: _tempo,
  disabled,
  loop,
  className = '',
  ...rest
}: UnifiedGlassButtonGroupProps) {
  const vertical = orientation === 'vertical';
  const isDisabled = Boolean(disabled);
  const groupCtxValue = useMemo<GroupState>(
    () => ({ size, vertical, disabled: isDisabled }),
    [size, vertical, isDisabled],
  );
  if (Children.toArray(children).some((child) => isValidElement(child) && child.type === GlassButtonGroup)) {
    return (
      <GroupFrame
        orientation={orientation}
        disabled={disabled}
        loop={loop}
        className={`inline-flex shrink-0 gap-2 ${vertical ? 'flex-col items-stretch' : 'items-center'} ${className}`}
        {...rest}
      >
        {children}
      </GroupFrame>
    );
  }

  const white =
    material === 'tinted' && !/(^|\s)!?bg-/.test(className)
      ? 'bg-white text-[#1D1D1F] dark:bg-[#1e2536] dark:text-white'
      : '';
  const corners = /(^|\s)!?rounded-/.test(className)
    ? ''
    : vertical
      ? GROUP_BODIES[size].stacked
      : 'rounded-[var(--hm-control-radius)]';
  const trackCls = material === 'clear' ? 'hm-control-group' : CONTROL_FALLBACK.tinted;

  return (
    <GroupFrame
      orientation={orientation}
      disabled={disabled}
      loop={loop}
      className={`inline-flex shrink-0 ${vertical ? 'flex-col items-stretch' : 'items-center'} ${corners} ${GROUP_BODIES[size].pad} font-semibold whitespace-nowrap select-none ${trackCls} ${white} ${className}`}
      {...rest}
    >
      <GroupContext.Provider value={groupCtxValue}>{children}</GroupContext.Provider>
    </GroupFrame>
  );
}

export function GlassButtonGroupItem({
  children,
  asChild = false,
  reveal,
  disabled,
  className = '',
  type = 'button',
  ...rest
}: GlassButtonGroupItemProps & ComponentProps<'button'>) {
  const { size, disabled: groupDisabled } = useContext(GroupContext);
  const effDisabled = Boolean(disabled || groupDisabled);

  const [open, setOpen] = useState(false);
  const opening = reveal !== undefined && !asChild;

  const classes = `inline-flex shrink-0 cursor-pointer items-center justify-center rounded-[7px] ${
    opening ? GROUP_ITEMS_REVEAL[size] : GROUP_ITEMS[size]
  } outline-none transition-[transform,scale,background-color,color] duration-150 ease-out hover:bg-black/[0.05] active:scale-[0.96] disabled:active:scale-100 motion-reduce:transition-none motion-reduce:active:scale-100 dark:hover:bg-white/[0.09] focus-visible:ring-2 focus-visible:ring-hm-focus disabled:pointer-events-none disabled:opacity-40 aria-disabled:pointer-events-none aria-disabled:opacity-40 [&_svg]:shrink-0`;

  const { onPointerEnter, onPointerLeave, onFocus, onBlur, style, ...plain } = rest;
  const reach = opening
    ? {
        'aria-label': reveal,
        ...plain,
        'data-reveal-open': open ? '' : undefined,
        style: {
          '--hm-reveal-gap': `${GROUP_GAPS[size]}px`,
          '--hm-reveal-pad': `${GROUP_PADS[size]}px`,
          ...style,
          gap: '0px',
          paddingInline: open ? `${GROUP_PADS[size]}px` : '0px',
        } as CSSProperties,
        onPointerEnter: (event: PointerEvent<HTMLButtonElement>) => {
          onPointerEnter?.(event);
          if (event.pointerType !== 'touch') setOpen(true);
        },
        onPointerLeave: (event: PointerEvent<HTMLButtonElement>) => {
          onPointerLeave?.(event);
          if (!event.currentTarget.matches(':focus-visible')) setOpen(false);
        },
        onFocus: (event: FocusEvent<HTMLButtonElement>) => {
          onFocus?.(event);
          if (event.currentTarget.matches(':focus-visible')) setOpen(true);
        },
        onBlur: (event: FocusEvent<HTMLButtonElement>) => {
          onBlur?.(event);
          setOpen(false);
        },
      }
    : rest;

  const shape = opening
    ? '!gap-0 transition-[padding,transform,scale,background-color,color] duration-[220ms] ease-[cubic-bezier(0.22,1,0.36,1)] motion-reduce:transition-none'
    : '';

  const face = opening ? (
    <>
      {children}
      <span
        aria-hidden="true"
        className="inline-grid overflow-hidden transition-[grid-template-columns,opacity,margin] duration-[220ms] ease-[cubic-bezier(0.22,1,0.36,1)] motion-reduce:transition-none"
        style={{
          gridTemplateColumns: open ? '1fr' : '0fr',
          opacity: open ? 1 : 0,
          marginLeft: open ? `${GROUP_GAPS[size]}px` : '0px',
        }}
      >
        <span className="min-w-0 overflow-hidden whitespace-nowrap">{reveal}</span>
      </span>
    </>
  ) : (
    children
  );

  if (asChild) {
    const child = Children.only(children) as ReactElement<{ className?: string }>;
    return cloneElement(child, {
      ...rest,
      disabled: effDisabled || undefined,
      'aria-disabled': effDisabled || rest['aria-disabled'],
      className: `${classes} ${child.props.className ?? ''} ${className}`,
    } as Record<string, unknown>);
  }
  return (
    <button type={type} disabled={effDisabled} className={`${classes} ${shape} ${className}`} {...reach}>
      {face}
    </button>
  );
}

export function GlassButtonGroupSeparator({ className = '' }: { className?: string }) {
  const { size, vertical } = useContext(GroupContext);
  return (
    <span
      role="separator"
      aria-orientation={vertical ? 'horizontal' : 'vertical'}
      className={`shrink-0 bg-current opacity-15 ${
        vertical ? 'mx-2.5 my-0.5 h-px' : `mx-0.5 ${GROUP_RULES[size]} w-px`
      } ${className}`}
    />
  );
}
