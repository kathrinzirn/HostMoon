interface Capacity {
  targets: number;
  at_100ms: number;
  at_200ms: number;
}

type ProbeTiming = {
  actual_interval_ms?: number;
  lag_ms: number;
  duration_ms: number;
  missed: number;
};

export interface ProbeSchedule {
  source_host_id: string;
  current: Capacity;
  with_china_template: Capacity;
  concurrency_limit: number;
  live: {
    started_at_ms: number;
    updated_at_ms: number;
    concurrency: number;
    demand: number;
    queue_missed: number;
    duration_missed: number;
    by_target: Record<string, ProbeTiming>;
  } | null;
}

function estimate(capacity: Capacity, limit: number) {
  const exceeded = limit > 0 && capacity.at_200ms > limit;
  return (
    <span className={exceeded ? 'text-hm-warn' : undefined}>
      {capacity.targets} 项 · RTT 100 / 200 ms 时预计需要 {capacity.at_100ms} / {capacity.at_200ms} 并发
      {exceeded && '，可能跳过部分轮次'}
    </span>
  );
}

export function TemplateEstimate({ plan }: { plan?: ProbeSchedule }) {
  if (!plan || plan.current.targets >= plan.with_china_template.targets) return null;
  return (
    <div className="text-[11px] text-[var(--hm-muted)] tabular-nums">
      添加四网模板后共 {estimate(plan.with_china_template, plan.concurrency_limit)}
    </div>
  );
}

export function ProbeCapacityCard({ plan }: { plan: ProbeSchedule }) {
  const { current, live, concurrency_limit: limit } = plan;
  const skipped = live && live.queue_missed + live.duration_missed;
  return (
    <div className="hm-card p-3.5 space-y-2 text-xs tabular-nums text-[var(--hm-muted)]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-semibold text-[var(--hm-text)]">直连探测容量</span>
        <span>{limit > 0 ? `并发上限 ${limit}` : '并发上限未知'}</span>
      </div>
      <div>{estimate(current, limit)}</div>
      <TemplateEstimate plan={plan} />
      {live ? (
        <div className="flex flex-wrap gap-x-3 gap-y-1.5 border-t border-[var(--hm-border)] pt-2">
          <span>实测并发需求 {live.demand.toFixed(1)} · 已分配 {live.concurrency}</span>
          <span className={skipped ? 'text-hm-warn' : undefined}>
            本次调度跳过 {skipped} 轮（排队 {live.queue_missed}，执行超期 {live.duration_missed}）
          </span>
          <span title={`调度开始于 ${new Date(live.started_at_ms).toLocaleString()}`}>
            更新于 {new Date(live.updated_at_ms).toLocaleTimeString()}
          </span>
        </div>
      ) : current.targets > 0 && (
        <div>{limit === 8 ? '旧版 Agent 使用固定并发，暂不提供实际间隔与跳轮统计。' : '尚未收到本次调度的统计。'}</div>
      )}
    </div>
  );
}

export function ProbeTimingLine({ target, plan }: {
  target: { id: string; enabled: boolean; send_interval_sec: number; route_mode: string };
  plan?: ProbeSchedule;
}) {
  if (!target.enabled || target.route_mode === 'relay') return null;
  const timing = plan?.live?.by_target[target.id];
  return (
    <div className="mt-1 text-[10.5px] font-normal text-[var(--hm-muted)] tabular-nums whitespace-normal">
      计划 {target.send_interval_sec || 15}s
      {timing && (
        <>
          {' · '}实际 {timing.actual_interval_ms ? `${(timing.actual_interval_ms / 1000).toFixed(1)}s` : '待第二轮'}
          {' · '}排队 {timing.lag_ms}ms · 耗时 {(timing.duration_ms / 1000).toFixed(2)}s
          {timing.missed > 0 && <span className="text-hm-warn"> · 已跳 {timing.missed} 轮</span>}
        </>
      )}
    </div>
  );
}
