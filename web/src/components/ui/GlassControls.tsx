import React, { useId } from 'react';
import { Check, Minus } from 'lucide-react';
import type { SwitchProps } from '@/components/liquid-glass/controls/Switch';
import type { CheckboxProps } from '@/components/liquid-glass/controls/Checkbox';
import type { RangeSliderProps } from '@/components/liquid-glass/controls/RangeSlider';

export interface AccessibleSwitchProps extends SwitchProps {
  /** 当视觉 label="" 隐藏时，用于屏幕阅读器的可访问名称 */
  'aria-label'?: string;
  /** 保留兼容属性签名（纯受控 CSS 开关直接跟随外部 checked） */
  syncEpoch?: number;
}

/**
 * 业务层 Switch 适配组件：
 * - Apple macOS Tahoe 风格纯 CSS 液态玻璃开关（iOS 26 药丸旋钮 + 弹簧阻尼 + 零 WebGL2/rAF 开销）
 * - 无论视觉 label 是否为空，均保证 [role="switch"] 具备完整可访问名称
 */
export const Switch: React.FC<AccessibleSwitchProps> = ({
  'aria-label': ariaLabel,
  syncEpoch: _syncEpoch = 0,
  label = '',
  checked = false,
  onChange,
  disabled = false,
  size = 'md',
  color,
  description,
  labelSide = 'right',
  name,
  theme,
}) => {
  const labelId = useId();
  const descId = useId();
  const isOn = Boolean(checked);

  const dim =
    size === 'sm'
      ? { track: 'w-[38px] h-[22px]', knob: 'size-[18px]', on: 'translate-x-[16px]' }
      : size === 'lg'
        ? { track: 'w-[60px] h-[34px]', knob: 'size-[30px]', on: 'translate-x-[26px]' }
        : { track: 'w-[48px] h-[28px]', knob: 'size-[24px]', on: 'translate-x-[20px]' };

  const toggle = () => {
    if (!disabled) onChange?.(!isOn);
  };

  const btn = (
    <button
      type="button"
      role="switch"
      aria-checked={isOn}
      aria-label={ariaLabel || (label ? undefined : '开关')}
      aria-labelledby={!ariaLabel && label ? labelId : undefined}
      aria-describedby={label && description ? descId : undefined}
      disabled={disabled}
      onClick={toggle}
      style={
        isOn
          ? {
              backgroundColor: color ?? 'var(--hm-gold)',
              boxShadow: 'inset 0 0 0 1px rgb(14 33 57 / 10%)',
            }
          : undefined
      }
      className={`group/sw relative inline-flex shrink-0 cursor-pointer items-center rounded-full p-[2px] outline-none transition-[background-color,box-shadow] duration-200 ease-out focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-hm-focus disabled:opacity-40 disabled:cursor-not-allowed motion-reduce:transition-none ${
        isOn
          ? ''
          : 'bg-slate-900/[0.15] shadow-[inset_0_1px_2.5px_rgba(15,23,42,0.14),0_0_0_0.5px_rgba(15,23,42,0.06)] hover:bg-slate-900/[0.20] dark:bg-white/[0.18] dark:shadow-[inset_0_1px_2.5px_rgba(0,0,0,0.42),0_0_0_0.5px_rgba(255,255,255,0.08)] dark:hover:bg-white/[0.24]'
      } ${dim.track}`}
    >
      {name && isOn && <input type="hidden" name={name} value="on" />}
      <span
        aria-hidden="true"
        className={`block rounded-full ${isOn && !color ? 'bg-hm-ink' : 'bg-white'} shadow-sm transition-transform duration-[220ms] ease-[cubic-bezier(0.22,1.12,0.36,1)] motion-safe:group-active/sw:scale-[1.06] group-disabled/sw:scale-100 motion-reduce:transition-none ${dim.knob} ${
          isOn ? dim.on : 'translate-x-0'
        }`}
      />
    </button>
  );

  if (!label) {
    return theme ? (
      <span data-theme={theme} className="inline-flex items-center">
        {btn}
      </span>
    ) : (
      btn
    );
  }
  return (
    <div
      data-theme={theme}
      className={`inline-flex items-center gap-3 ${labelSide === 'left' ? 'flex-row-reverse' : ''}`}
    >
      {btn}
      <span
        onClick={toggle}
        className={`flex flex-col select-none ${disabled ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'}`}
      >
        <span id={labelId} className="text-[13px] font-medium text-[var(--hm-text)]">
          {label}
        </span>
        {description && (
          <span id={descId} className="text-[12px] text-[var(--hm-muted)]">
            {description}
          </span>
        )}
      </span>
    </div>
  );
};

export interface AccessibleCheckboxProps extends CheckboxProps {
  /** 当视觉 label="" 隐藏时，用于屏幕阅读器的可访问名称 */
  'aria-label'?: string;
  /** 支持三态半选（用于批量全选表头，输出 aria-checked="mixed"） */
  indeterminate?: boolean;
  /** 递增该值可在异步保存失败且外部 checked 未变时强制重同步外部受控状态 */
  syncEpoch?: number;
  labelSide?: 'left' | 'right';
  id?: string;
  className?: string;
}

/**
 * 业务层 Checkbox 适配组件（Apple macOS Tahoe 轻盈液态玻璃风格）：
 * - 统一采用精致清透的受控 CSS 玻璃复选框，替代 WebGL2 原生未选态厚重灰方块
 * - 支持真实 indeterminate 混合态（aria-checked="mixed"）与完整键盘/无障碍语义
 * - 无论视觉 label 是否为空，均保证 [role="checkbox"] 具备完整可访问名称
 */
export const Checkbox: React.FC<AccessibleCheckboxProps> = ({
  'aria-label': ariaLabel,
  indeterminate = false,
  syncEpoch: _syncEpoch = 0,
  label = '',
  checked = false,
  onChange,
  disabled = false,
  size = 'md',
  shape = 'rounded',
  color,
  description,
  labelSide = 'right',
  id,
  className = '',
}) => {
  const labelId = useId();
  const descId = useId();

  const dim =
    size === 'sm'
      ? 'size-[17px]'
      : size === 'lg'
        ? 'size-[22px]'
        : 'size-[19px]';
  const iconDim =
    size === 'sm'
      ? 'size-[11px]'
      : size === 'lg'
        ? 'size-[14px]'
        : 'size-[12px]';
  const radius =
    shape === 'circle'
      ? 'rounded-full'
      : size === 'sm'
        ? 'rounded-[5.5px]'
        : size === 'lg'
          ? 'rounded-[7px]'
          : 'rounded-[6px]';

  const active = indeterminate || Boolean(checked);
  const toggle = (e?: React.MouseEvent) => {
    if (e) e.stopPropagation();
    if (!disabled) onChange?.(!checked);
  };

  const box = (
    <button
      id={id}
      type="button"
      role="checkbox"
      aria-checked={indeterminate ? 'mixed' : Boolean(checked)}
      aria-label={ariaLabel || (label ? undefined : '复选框')}
      aria-labelledby={!ariaLabel && label ? labelId : undefined}
      aria-describedby={label && description ? descId : undefined}
      disabled={disabled}
      onClick={toggle}
      style={
        active
          ? {
              backgroundColor: color ?? 'var(--hm-gold)',
              borderColor: color ?? 'var(--hm-gold)',
              boxShadow: 'inset 0 0 0 1px rgb(14 33 57 / 8%)',
            }
          : undefined
      }
      className={`group/cb relative inline-flex shrink-0 items-center justify-center border transition-[transform,scale,background-color,border-color,box-shadow] duration-150 ease-out cursor-pointer select-none outline-none focus-visible:ring-2 focus-visible:ring-hm-focus focus-visible:ring-offset-1 active:scale-[0.91] motion-reduce:active:scale-100 disabled:opacity-40 disabled:cursor-not-allowed disabled:active:scale-100 motion-reduce:transition-none ${dim} ${radius} ${
        active
          ? color ? 'text-white' : 'text-hm-ink'
          : 'bg-white/92 border-slate-900/20 shadow-[inset_0_1px_0_rgba(255,255,255,0.95),0_1px_2px_rgba(15,23,42,0.055)] hover:border-hm-accent/60 hover:bg-white dark:bg-white/[0.08] dark:border-white/24 dark:shadow-[inset_0_1px_0_rgba(255,255,255,0.10),0_1px_2px_rgba(0,0,0,0.32)] dark:hover:bg-white/[0.12]'
      } ${!label ? className : ''}`}
    >
      {indeterminate ? (
        <Minus className={`${iconDim} transition-transform duration-150 scale-100`} strokeWidth={3} />
      ) : checked ? (
        <Check className={`${iconDim} transition-transform duration-150 scale-100`} strokeWidth={3} />
      ) : null}
    </button>
  );

  if (!label) return box;
  const textNode = (
    <span
      onClick={toggle}
      className={`flex flex-col select-none ${disabled ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'}`}
    >
      <span id={labelId} className="text-[13px] font-medium text-[var(--hm-text)] leading-snug">
        {label}
      </span>
      {description && (
        <span id={descId} className="text-[12px] text-[var(--hm-muted)] leading-snug">
          {description}
        </span>
      )}
    </span>
  );

  return (
    <div className={`inline-flex items-center gap-2.5 ${className}`}>
      {labelSide === 'left' ? (
        <>
          {textNode}
          {box}
        </>
      ) : (
        <>
          {box}
          {textNode}
        </>
      )}
    </div>
  );
};

export interface AccessibleRangeSliderProps extends RangeSliderProps {
  /** 当视觉 label="" 隐藏时，用于屏幕阅读器的可访问名称 */
  'aria-label'?: string;
}

/**
 * 业务层 RangeSlider 适配组件：
 * - Apple macOS Tahoe 风格纯 CSS 受控滑块（零 WebGL2/rAF 常驻开销，完整无障碍语义）
 */
export const RangeSlider: React.FC<AccessibleRangeSliderProps> = ({
  'aria-label': ariaLabel,
  label = '',
  value = 0,
  onChange,
  min = 0,
  max = 100,
  step = 1,
  color,
  size = 'md',
  showValue = false,
  name,
  theme,
}) => {
  const labelId = useId();
  const span = max > min ? max - min : 1;
  const pct = Math.min(100, Math.max(0, ((value - min) / span) * 100));
  const trackH = size === 'sm' ? 'h-[6px]' : size === 'lg' ? 'h-[10px]' : size === 'xl' ? 'h-[12px]' : 'h-[8px]';

  return (
    <div data-theme={theme} className="w-full flex flex-col gap-1.5">
      {(label || showValue) && (
        <div className="flex items-center justify-between gap-2 text-xs font-medium">
          {label ? (
            <span id={labelId} className="text-[var(--hm-text)] truncate">
              {label}
            </span>
          ) : (
            <span />
          )}
          {showValue && (
            <span className="font-mono tabular-nums text-[var(--hm-muted)] shrink-0">
              {Number.isInteger(step) ? Math.round(value) : value}
            </span>
          )}
        </div>
      )}
      <input
        type="range"
        name={name}
        min={min}
        max={max}
        step={step}
        value={value}
        aria-label={ariaLabel || (label ? undefined : '滑块')}
        aria-labelledby={!ariaLabel && label ? labelId : undefined}
        onChange={(e) => onChange?.(Number(e.target.value))}
        style={
          {
            '--hm-slider-color': color ?? 'var(--hm-gold)',
            '--hm-slider-pct': `${pct}%`,
          } as React.CSSProperties
        }
        className={`hm-range-slider w-full cursor-pointer ${trackH}`}
      />
    </div>
  );
};
