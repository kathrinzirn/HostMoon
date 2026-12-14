import React from 'react';
import { Pause, Play } from 'lucide-react';
import {
  CHINA_RETURN_ISPS,
  type ChinaReturnISP,
} from '../utils/chinaEntry';
import {
  healthStateMeta,
  isAlertState,
  normalizeHealthState,
  type IspRotationClockState,
  type LinkHealthState,
} from '../utils/linkHealth';

export interface ChinaIspControlStripProps {
  activeIsp: ChinaReturnISP;
  availableIsps?: ReadonlyArray<ChinaReturnISP>;
  onSelectIsp: (isp: ChinaReturnISP) => void;
  autoCycle: boolean;
  onToggleAutoCycle: () => void;
  /** 是否当前因悬停地球/矩阵而暂停进度条（与 rotationClock.paused 取或） */
  paused?: boolean;
  /** 页面级同源轮换时钟快照（与 ChinaISPMatrix 行头进度条 100% 零漂移共享） */
  rotationClock: IspRotationClockState;
  /** 可选：各运营商最差实时健康态映射（仅异常或恢复中时渲染精致微点） */
  ispHealthMap?: Partial<Record<string, LinkHealthState | null | undefined>>;
  compact?: boolean;
}

/**
 * 中国四网唯一顶部控制栏内的「运营商轮换胶囊 + 播放/暂停」共享控件（不含「全部」）。
 * 同步驱动上方全宽 3D 回国路由地球与下方 4×3 宽幅路径矩阵高亮行。
 */
export const ChinaIspControlStrip: React.FC<ChinaIspControlStripProps> = ({
  activeIsp,
  availableIsps,
  onSelectIsp,
  autoCycle,
  onToggleAutoCycle,
  paused = false,
  rotationClock,
  ispHealthMap,
  compact = false,
}) => {
  const list =
    availableIsps && availableIsps.length > 0
      ? CHINA_RETURN_ISPS.filter((i) => availableIsps.includes(i.name))
      : CHINA_RETURN_ISPS;

  const clockDurationMs = Math.max(200, Math.round(rotationClock.durationMs));
  const clockElapsedMs = Math.max(0, Math.min(clockDurationMs, Math.round(rotationClock.elapsedMs)));
  const clockPaused = Boolean(rotationClock.paused || paused);

  return (
    <div className="inline-flex items-center gap-1.5 shrink-0">
      <div
        role="tablist"
        aria-label="切换展示运营商路由"
        className="hm-seg-track inline-flex items-center p-[3px] rounded-full"
      >
        {list.map((isp) => {
          const isActive = activeIsp === isp.name;
          // 接入同源 rotationClock 后，悬停冻结时保留进度条定格而非卸载重来
          const showProgress = isActive && autoCycle && list.length > 1;
          const healthState = normalizeHealthState(ispHealthMap?.[isp.name]);
          const showHealthDot = isAlertState(healthState) || healthState === 'recovering';
          const healthMeta = showHealthDot ? healthStateMeta(healthState) : null;

          return (
            <button
              key={isp.name}
              type="button"
              role="tab"
              aria-selected={isActive}
              onClick={() => onSelectIsp(isp.name)}
              title={
                healthMeta
                  ? `切换地图与矩阵聚焦「${isp.name} (${isp.asn})」回国路由 · 当前：${healthMeta.label}`
                  : `切换地图与矩阵聚焦「${isp.name} (${isp.asn})」回国路由`
              }
              className={`relative overflow-hidden rounded-full font-medium transition-all duration-150 cursor-pointer whitespace-nowrap select-none inline-flex items-center justify-center ${
                compact ? 'h-[26px] px-2.5 text-[11px]' : 'h-[26px] px-3 text-[11.5px]'
              } ${
                isActive
                  ? 'bg-[var(--hm-seg-active-bg)] text-hm-accent shadow-[var(--hm-seg-active-shadow)] font-semibold'
                  : 'text-[var(--hm-seg-text)] hover:text-[var(--hm-seg-text-hover)]'
              }`}
            >
              <span className="inline-flex items-center gap-1">
                <span>{compact ? isp.shortName : isp.name}</span>
                {healthMeta && (
                  <span
                    aria-label={healthMeta.label}
                    className="relative inline-flex items-center justify-center size-[5px] shrink-0"
                  >
                    {healthMeta.pulseDot && (
                      <span
                        aria-hidden="true"
                        className={`hm-health-dot-ring absolute inset-[-2px] rounded-full ${healthMeta.dotClass}`}
                      />
                    )}
                    <span
                      aria-hidden="true"
                      className={`relative block rounded-full ${
                        healthState === 'elevated' ? 'size-[4.5px] opacity-90' : 'size-[5px]'
                      } ${healthMeta.dotClass}`}
                    />
                  </span>
                )}
              </span>

              {showProgress && (
                <span
                  aria-hidden="true"
                  className="pointer-events-none absolute bottom-[2px] left-2 right-2 h-[1.5px] rounded-full overflow-hidden bg-hm-accent/16"
                >
                  <span
                    key={`${isp.name}-${rotationClock.cycleKey}-${clockDurationMs}-${clockElapsedMs}`}
                    className="hm-isp-progress-x block w-full h-full rounded-full bg-hm-accent/80 transition-opacity duration-150"
                    style={{
                      animationDuration: `${clockDurationMs}ms`,
                      animationDelay: `-${clockElapsedMs}ms`,
                      animationPlayState: clockPaused ? 'paused' : 'running',
                      opacity: clockPaused ? 0.55 : 1,
                    }}
                  />
                </span>
              )}
            </button>
          );
        })}
      </div>

      {list.length > 1 && (
        <button
          type="button"
          onClick={onToggleAutoCycle}
          title={autoCycle ? '暂停四网自动轮换' : '开启四网自动轮换'}
          aria-label={autoCycle ? '暂停四网自动轮换' : '开启四网自动轮换'}
          className={`size-[30px] rounded-full inline-flex items-center justify-center border transition-colors cursor-pointer shrink-0 ${
            autoCycle
              ? 'border-hm-accent/32 bg-hm-accent/10 text-hm-accent'
              : 'hm-seg-track text-[var(--hm-muted)] hover:text-[var(--hm-text)]'
          }`}
        >
          {autoCycle ? (
            <Pause className="size-3.5" />
          ) : (
            <Play className="size-3.5 translate-x-[0.5px]" />
          )}
        </button>
      )}
    </div>
  );
};
