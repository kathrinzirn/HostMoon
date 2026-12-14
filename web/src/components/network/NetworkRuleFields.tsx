import { Globe2, Route, Sparkles } from 'lucide-react';
import { SelectDropdown } from '../SelectDropdown';
import { chinaCities, chinaCity } from '../../utils/chinaCities';
import { SegmentedControl } from '../SegmentedControl';
import { StatusPill } from '../ui/GlassSurface';
import { useIsMobile } from '../../hooks/useMediaQuery';
import {
  ALERT_KIND_MAP,
  BASELINE_WINDOW_OPTIONS,
  EVAL_WINDOW_OPTIONS,
  NET_CATEGORY_OPTIONS,
  NET_FAMILY_OPTIONS,
  NET_HEALTH_LEVEL_OPTIONS,
  NET_ISP_OPTIONS,
  NET_PROTOCOL_OPTIONS,
  getNetHealthLevelOption,
  type AlertRuleFormState,
} from '../../utils/alertRules';

const ROUTE_AGG_CARDS: Array<{
  value: AlertRuleFormState['route_aggregate_mode'];
  title: string;
  desc: string;
  badge?: string;
}> = [
  {
    value: 'host_isp_all',
    title: '同机同运营商全部城市',
    desc: '同一节点到该运营商的全部已配置城市都变动时合并通知',
    badge: '推荐',
  },
  {
    value: 'host_isp_min',
    title: '同机同运营商至少 N 城',
    desc: '同一运营商有 ≥N 个城市（或达到比例）变动即合并发 1 条',
  },
  {
    value: 'scope_isp_all',
    title: '全局同运营商集体变动',
    desc: '多台 VPS 的同一运营商普遍变动时发 1 条全局汇总',
  },
  {
    value: 'single',
    title: '单条线路立即触发',
    desc: '任意单个城市探测点路由变化即发告警，适合重点专线',
  },
];

type CommonProps = {
  form: AlertRuleFormState;
  chipClass: (active: boolean) => string;
};

export function NetworkConditions({ form, update, chipClass, clearPreview }: CommonProps & {
  update: (patch: Partial<AlertRuleFormState>) => void;
  clearPreview: () => void;
}) {
  const isMobile = useIsMobile();
  const handleCompareModeChange = (mode: 'absolute' | 'rise_pct' | 'rise_abs') => {
    if (form.kind === 'net_latency_ms') {
      const smartThreshold = mode === 'absolute' ? 200 : mode === 'rise_pct' ? 35 : 50;
      update({
        compare_mode: mode,
        threshold: smartThreshold,
        eval_window_sec: mode === 'absolute' ? form.eval_window_sec : (form.eval_window_sec || 180),
        min_abs_delta: mode === 'rise_pct' ? (form.min_abs_delta || 20) : 0,
      });
    } else {
      const smartThreshold = mode === 'absolute' ? 10 : 5;
      update({
        compare_mode: mode,
        threshold: smartThreshold,
        eval_window_sec: mode === 'absolute' ? form.eval_window_sec : (form.eval_window_sec || 180),
      });
    }
    clearPreview();
  };

  return <>
    {/* 0. 网络性能降级（动态基线与共因聚合） */}
    {form.kind === 'net_health_degraded' && (() => {
      const activeLevel = getNetHealthLevelOption(form.threshold);
      return (
        <div className="space-y-3">
          <div>
            <div className="flex items-center justify-between gap-2 mb-1.5">
              <label className="block text-[var(--hm-muted)] font-medium">最低触发等级</label>
              <span className="text-[11px] font-mono text-[var(--hm-muted)] tabular-nums">
                {activeLevel.rangeLabel}
              </span>
            </div>
            <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label="最低触发健康等级">
              {NET_HEALTH_LEVEL_OPTIONS.map((opt) => {
                const active = activeLevel.value === opt.value;
                const dotCol = opt.tone === 'rose'
                  ? 'bg-hm-negative'
                  : 'bg-hm-caution';
                const activeCls = opt.tone === 'rose'
                  ? 'border-hm-negative/42 bg-hm-negative/10 text-hm-error font-medium'
                  : 'border-hm-caution/42 bg-hm-caution/10 text-hm-warn font-medium';
                return (
                  <button
                    type="button"
                    key={opt.value}
                    role="radio"
                    aria-checked={active}
                    onClick={() => {
                      update({ threshold: opt.value });
                      clearPreview();
                    }}
                    className={`px-2.5 py-1.5 mobile:min-h-9 rounded-full border text-xs transition inline-flex items-center gap-1.5 whitespace-nowrap backdrop-blur-sm ${
                      active
                        ? activeCls
                        : 'border-[var(--hm-border)] bg-[var(--hm-surface-2)] text-[var(--hm-muted)] hover:text-[var(--hm-text)] hover:border-[var(--hm-border-strong)]'
                    }`}
                  >
                    <span className={`size-1.5 rounded-full shrink-0 ${dotCol} ${active ? 'opacity-100' : 'opacity-65'}`} />
                    <span>{opt.label}</span>
                    {opt.recommended && (
                      <span className="text-[9.5px] leading-none px-1.5 py-[2px] rounded-full border border-current/25 opacity-80">
                        推荐
                      </span>
                    )}
                  </button>
                );
              })}
            </div>
            <p className="mt-1.5 text-[11px] text-[var(--hm-muted)] leading-relaxed">
              当前档位：{activeLevel.description}。
            </p>
          </div>

          <div className="p-3 rounded-[14px] border border-hm-accent/20 bg-hm-accent/[0.05] flex items-start gap-2 text-[11px] text-[var(--hm-text-secondary)] leading-relaxed">
            <Sparkles className="w-3.5 h-3.5 text-hm-accent shrink-0 mt-0.5" aria-hidden="true" />
            <span>
              复用全局网络异常检测与「仅关注三网高级线路」开关，按共因链路聚合（如单条{' '}
              <code className="font-mono text-[10.5px] text-[var(--hm-text)]">CUP-9929</code>{' '}
              仅触发 1 条事件），达到告警条件时通知所选渠道。
            </span>
          </div>
        </div>
      );
    })()}

    {/* A. 网络延迟动态基线 / 固定上限 */}
    {form.kind === 'net_latency_ms' && (
      <>
        <div>
          <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">判定方式</label>
          <SegmentedControl
            size="sm"
            wrap={!isMobile}
            scrollable={isMobile}
            className={isMobile ? 'w-full' : ''}
            value={form.compare_mode}
            onChange={(v) => handleCompareModeChange(v as AlertRuleFormState['compare_mode'])}
            options={[
              { value: 'rise_pct', label: '相对历史上升 (%)' },
              { value: 'rise_abs', label: '相对历史增加 (+ms)' },
              { value: 'absolute', label: '固定延迟上限 (ms)' },
            ]}
          />
        </div>

        {form.compare_mode !== 'absolute' && (
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">对比基线窗口（相比之前多久）</label>
            <div className="flex flex-wrap gap-1.5">
              {BASELINE_WINDOW_OPTIONS.map((w) => (
                <button
                  type="button"
                  key={w.value}
                  onClick={() => update({ baseline_window: w.value })}
                  className={chipClass(form.baseline_window === w.value)}
                >
                  {w.label}
                </button>
              ))}
            </div>
            <p className="mt-1 text-[11px] text-[var(--hm-muted)]">
              直接读取 SQLite 历史探针持久化数据计算中位基线（重启不丢失），并自动隔离当前恶化窗口防污染。
            </p>
          </div>
        )}

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">
              {form.compare_mode === 'rise_pct'
                ? '延迟上升百分比阈值 (%)'
                : form.compare_mode === 'rise_abs'
                  ? '延迟绝对增幅阈值 (+ms)'
                  : '延迟上限阈值 (ms)'}
            </label>
            <div className="relative">
              <input
                type="number"
                inputMode="decimal"
                step="1"
                min={0}
                value={form.threshold}
                onChange={(e) => update({ threshold: Number(e.target.value) })}
                className="hm-input w-full h-9 mobile:h-10 pl-3 pr-12 text-sm font-mono tabular-nums"
              />
              <span className="absolute right-3 top-1/2 -translate-y-1/2 text-[11px] text-[var(--hm-muted)] font-mono">
                {form.compare_mode === 'rise_pct' ? '%' : 'ms'}
              </span>
            </div>
          </div>

          {form.compare_mode === 'rise_pct' && (
            <div>
              <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">
                最小绝对增幅底线 (防小基数误报)
              </label>
              <div className="relative">
                <input
                  type="number"
                  inputMode="decimal"
                  step="1"
                  min={0}
                  value={form.min_abs_delta}
                  onChange={(e) => update({ min_abs_delta: Number(e.target.value) })}
                  className="hm-input w-full h-9 mobile:h-10 pl-3 pr-12 text-sm font-mono tabular-nums"
                />
                <span className="absolute right-3 top-1/2 -translate-y-1/2 text-[11px] text-[var(--hm-muted)] font-mono">ms</span>
              </div>
              <p className="mt-1 text-[11px] text-[var(--hm-muted)]">
                例如 2ms→3ms 虽涨 50%，但仅增 1ms，低于此底线不触发
              </p>
            </div>
          )}
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-1">
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">当前评估平滑窗</label>
            <div className="flex flex-wrap gap-1.5">
              {EVAL_WINDOW_OPTIONS.map((opt) => (
                <button
                  type="button"
                  key={opt.value}
                  onClick={() => update({ eval_window_sec: opt.value })}
                  className={chipClass(form.eval_window_sec === opt.value)}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          </div>
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">延迟统计口径</label>
            <SegmentedControl
              size="sm"
              fill={isMobile}
              value={form.metric_stat}
              onChange={(v) => update({ metric_stat: v as AlertRuleFormState['metric_stat'] })}
              options={[
                { value: 'p50', label: 'P50 中位' },
                { value: 'mean', label: '均值' },
                { value: 'p95', label: 'P95' },
              ]}
            />
          </div>
        </div>
      </>
    )}

    {/* B. 网络丢包（支持固定上限或相对历史基线上升） */}
    {(form.kind === 'net_loss_pct' || form.kind === 'net_loss_rise_pct') && (
      <>
        <div>
          <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">判定方式</label>
          <SegmentedControl
            size="sm"
            wrap={!isMobile}
            scrollable={isMobile}
            className={isMobile ? 'w-full' : ''}
            value={form.compare_mode === 'absolute' ? 'absolute' : 'rise_abs'}
            onChange={(v) => handleCompareModeChange(v as 'absolute' | 'rise_abs')}
            options={[
              { value: 'rise_abs', label: '较历史基线上升 (+百分点)' },
              { value: 'absolute', label: '固定丢包率上限 (%)' },
            ]}
          />
        </div>

        {form.compare_mode !== 'absolute' && (
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">对比基线窗口</label>
            <div className="flex flex-wrap gap-1.5">
              {BASELINE_WINDOW_OPTIONS.map((w) => (
                <button
                  type="button"
                  key={w.value}
                  onClick={() => update({ baseline_window: w.value })}
                  className={chipClass(form.baseline_window === w.value)}
                >
                  {w.label}
                </button>
              ))}
            </div>
          </div>
        )}

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">
              {form.compare_mode === 'absolute' ? '丢包率上限阈值 (%)' : '丢包率上升幅度阈值 (+%)'}
            </label>
            <div className="relative">
              <input
                type="number"
                inputMode="decimal"
                step="0.5"
                min={0}
                max={100}
                value={form.threshold}
                onChange={(e) => update({ threshold: Number(e.target.value) })}
                className="hm-input w-full h-9 mobile:h-10 pl-3 pr-10 text-sm font-mono tabular-nums"
              />
              <span className="absolute right-3 top-1/2 -translate-y-1/2 text-[11px] text-[var(--hm-muted)] font-mono">%</span>
            </div>
          </div>
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">当前评估平滑窗</label>
            <div className="flex flex-wrap gap-1.5">
              {EVAL_WINDOW_OPTIONS.map((opt) => (
                <button
                  type="button"
                  key={opt.value}
                  onClick={() => update({ eval_window_sec: opt.value })}
                  className={chipClass(form.eval_window_sec === opt.value)}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          </div>
        </div>
      </>
    )}

    {/* C. 中国四网路由变动聚合策略 */}
    {form.kind === 'net_route_change' && (
      <>
        <div>
          <label className="block text-[var(--hm-muted)] mb-2 font-medium flex items-center gap-1.5">
            <Route className="w-3.5 h-3.5 text-hm-accent" />
            聚合触发范围（解决单城市波动刷屏）
          </label>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
            {ROUTE_AGG_CARDS.map((card) => {
              const active = form.route_aggregate_mode === card.value;
              return (
                <button
                  type="button"
                  key={card.value}
                  onClick={() => update({ route_aggregate_mode: card.value })}
                  className={`text-left whitespace-normal p-3 rounded-[14px] border transition ${
                    active
                      ? 'border-hm-accent/55 bg-hm-accent/10'
                      : 'border-[var(--hm-border)] bg-[var(--hm-surface-2)] hover:border-[var(--hm-border-strong)]'
                  }`}
                >
                  <div className="flex items-center justify-between gap-2 mb-1">
                    <span className={`font-semibold text-xs ${active ? 'text-hm-accent' : 'text-[var(--hm-text)]'}`}>
                      {card.title}
                    </span>
                    {card.badge && (
                      <StatusPill tone="info" className="text-[10px] py-0 px-1.5">
                        {card.badge}
                      </StatusPill>
                    )}
                  </div>
                  <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">{card.desc}</p>
                </button>
              );
            })}
          </div>
        </div>

        {form.route_aggregate_mode === 'host_isp_min' && (
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">最少变动城市数</label>
              <input
                type="number"
                inputMode="numeric"
                min={1}
                max={chinaCities.length}
                value={form.route_min_cities}
                onChange={(e) => update({ route_min_cities: Number(e.target.value) })}
                className="hm-input w-full h-9 mobile:h-10 px-3 text-sm font-mono tabular-nums"
              />
            </div>
            <div>
              <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">或最低变动比例 (%)</label>
              <input
                type="number"
                inputMode="numeric"
                min={0}
                max={100}
                value={form.route_min_ratio_pct}
                onChange={(e) => update({ route_min_ratio_pct: Number(e.target.value) })}
                className="hm-input w-full h-9 mobile:h-10 px-3 text-sm font-mono tabular-nums"
              />
            </div>
          </div>
        )}

        {form.route_aggregate_mode === 'scope_isp_all' && (
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">触发全局汇总的主机变动比例 (%)</label>
            <input
              type="number"
              inputMode="numeric"
              min={10}
              max={100}
              value={form.route_min_ratio_pct}
              onChange={(e) => update({ route_min_ratio_pct: Number(e.target.value) })}
              className="hm-input w-full sm:w-40 h-9 mobile:h-10 px-3 text-sm font-mono tabular-nums"
            />
          </div>
        )}

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">变动过滤类型</label>
            <SegmentedControl
              size="sm"
              wrap={!isMobile}
              scrollable={isMobile}
              className={isMobile ? 'w-full' : ''}
              value={form.route_change_type}
              onChange={(v) => update({ route_change_type: v as AlertRuleFormState['route_change_type'] })}
              options={[
                { value: 'downgrade_only', label: '仅线路降级' },
                { value: 'label_only', label: '仅线路名变' },
                { value: 'any', label: '任意路由变' },
              ]}
            />
            <p className="mt-1 text-[11px] text-[var(--hm-muted)]">
              「仅线路降级」在优质线路（CN2 GIA/9929/CMIN2）回落普通骨干时触发，升级恢复不打扰。
            </p>
          </div>
          <div>
            <label className="block text-[var(--hm-muted)] mb-1.5 font-medium">连续确认防抖</label>
            <SegmentedControl
              size="sm"
              fill={isMobile}
              value={String(form.route_confirm_runs >= 2 ? 2 : 1)}
              onChange={(v) => update({ route_confirm_runs: Number(v) })}
              options={[
                { value: '1', label: '当轮触发 (1轮)' },
                { value: '2', label: '连续 2 轮确认' },
              ]}
            />
            <p className="mt-1 text-[11px] text-[var(--hm-muted)]">
              开启 2 轮确认可有效过滤偶发一次路由探测超时或瞬时绕路。
            </p>
          </div>
        </div>
      </>
    )}
  </>;
}

export function NetworkScope({ form, chipClass, toggleArr }: CommonProps & {
  toggleArr: (field: 'net_categories' | 'net_isps' | 'net_iatas' | 'net_families' | 'net_protocols', value: string) => void;
}) {
  const meta = ALERT_KIND_MAP[form.kind];
  if (!meta?.isNetwork) return null;
  return (
    <div className="pt-3 border-t border-[var(--hm-border)] space-y-3">
      <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--hm-muted)]">
        <Globe2 className="w-3.5 h-3.5 text-hm-accent" />
        网络链路维度筛选（每项留空表示不限）
      </div>

      {!meta.isRoute && (
        <div>
          <div className="text-[11px] text-[var(--hm-muted)] mb-1">探测类别</div>
          <div className="flex flex-wrap gap-1.5">
            {NET_CATEGORY_OPTIONS.map((c) => (
              <button
                type="button"
                key={c.value}
                onClick={() => toggleArr('net_categories', c.value)}
                className={chipClass(form.net_categories.includes(c.value))}
              >
                {c.label}
              </button>
            ))}
          </div>
        </div>
      )}

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <div className="text-[11px] text-[var(--hm-muted)] mb-1">运营商</div>
          <div className="flex flex-wrap gap-1.5">
            {NET_ISP_OPTIONS.map((isp) => (
              <button
                type="button"
                key={isp}
                onClick={() => toggleArr('net_isps', isp)}
                className={chipClass(form.net_isps.includes(isp))}
              >
                {isp}
              </button>
            ))}
          </div>
        </div>
        <div>
          <div className="text-[11px] text-[var(--hm-muted)] mb-1">IP 协议栈</div>
          <div className="flex flex-wrap gap-1.5">
            {NET_FAMILY_OPTIONS.map((f) => (
              <button
                type="button"
                key={f.value}
                onClick={() => toggleArr('net_families', f.value)}
                className={chipClass(form.net_families.includes(f.value))}
              >
                {f.label}
              </button>
            ))}
          </div>
        </div>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        {!meta.isRoute && (
          <div>
            <div className="text-[11px] text-[var(--hm-muted)] mb-1">探测协议</div>
            <div className="flex flex-wrap gap-1.5">
              {NET_PROTOCOL_OPTIONS.map((p) => (
                <button
                  type="button"
                  key={p.value}
                  onClick={() => toggleArr('net_protocols', p.value)}
                  className={chipClass(form.net_protocols.includes(p.value))}
                >
                  {p.label}
                </button>
              ))}
            </div>
          </div>
        )}
        <div>
          <div className="text-[11px] text-[var(--hm-muted)] mb-1">限定四网城市 (可选)</div>
          <SelectDropdown
            title="添加四网城市"
            placeholder="搜索城市或 IATA"
            value=""
            searchable
            onChange={value => toggleArr('net_iatas', value)}
            options={chinaCities.map(c => ({
              value: c.iata, label: c.name + ' ' + c.iata, sublabel: c.province, disabled: form.net_iatas.includes(c.iata),
            }))}
          />
          <div className="flex flex-wrap gap-1.5 mt-1.5">
            {form.net_iatas.map(code => (
              <button type="button" key={code} onClick={() => toggleArr('net_iatas', code)} className={chipClass(true)}>
                {chinaCity(code)?.name} {code} ×
              </button>
            ))}
          </div>
        </div>
      </div>
    </div>
  );
}
