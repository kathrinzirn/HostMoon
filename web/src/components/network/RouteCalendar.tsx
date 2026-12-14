import { useEffect, useMemo, useRef, useState } from 'react';
import { ArrowRight, ChevronLeft, ChevronRight, CornerUpRight, Loader2, X } from 'lucide-react';
import { dayOf, monthGrid, shiftMonth, type CalendarEntry } from '../../utils/networkTraceCalendar';
import { traceProtocolLabel } from '../../utils/networkTraceHistory';
import { fmtMs } from '../../api';
import { useOverlayStackEntry } from '../ui/Sheet';
import './route-calendar.css';

interface Props {
  id: string;
  month: string;
  entries: CalendarEntry[];
  selected: CalendarEntry;
  more: boolean;
  loading: boolean;
  visitor: boolean;
  onMonth: (month: string) => void;
  onPick: (entry: CalendarEntry) => void;
  onClose: () => void;
}

const weekdays = ['一', '二', '三', '四', '五', '六', '日'];

function dayTitle(day: string) {
  return Number(day.slice(5, 7)) + '月' + Number(day.slice(-2)) + '日';
}

export function ChangeSummary({ entry }: { entry: CalendarEntry }) {
  return entry.changes.map(({ direction, before, after }) => (
    <span key={direction} className="hm-trace-diff" title={direction + ' ' + before + ' → ' + after}>
      {direction && <b>{direction}</b>}
      <span>{before}</span><ArrowRight aria-label="变为" size={12} /><strong>{after}</strong>
    </span>
  ));
}

export function RouteCalendar({ id, month, entries, selected, more, loading, visitor, onMonth, onPick, onClose }: Props) {
  const [changesOnly, setChangesOnly] = useState(false);
  const list = useRef<HTMLDivElement>(null);
  const days = useMemo(() => monthGrid(month), [month]);
  const { byDay, changes, total } = useMemo(() => {
    const byDay = new Map<string, CalendarEntry[]>();
    const changes: CalendarEntry[] = [];
    let total = 0;
    for (const entry of entries) {
      if (!entry.day.startsWith(month)) continue;
      const items = byDay.get(entry.day) ?? [];
      items.push(entry);
      byDay.set(entry.day, items);
      if (entry.changes.length) changes.push(entry);
      total++;
    }
    return { byDay, changes, total };
  }, [month, entries]);
  const latest = entries[0];
  const last = entries[entries.length - 1];
  const firstChange = changes[0];
  const activeDay = selected.day.startsWith(month) ? selected.day : firstChange?.day || byDay.keys().next().value;
  const visible = changesOnly ? changes : activeDay ? byDay.get(activeDay) ?? [] : [];
  const today = dayOf(new Date());
  const monthLabel = month.slice(0, 4) + ' 年 ' + Number(month.slice(-2)) + ' 月';
  useOverlayStackEntry({ open: true, onClose });
  useEffect(() => {
    const el = list.current;
    if (!el) return;
    const picked = el.querySelector<HTMLElement>('[aria-pressed="true"]');
    if (!picked) el.scrollTop = 0;
    else {
      const top = picked.getBoundingClientRect().top - el.getBoundingClientRect().top;
      if (top < 0 || top + picked.offsetHeight > el.clientHeight) el.scrollTop += top;
    }
  }, [selected.key, month, changesOnly, activeDay]);
  const pickDay = (items: CalendarEntry[]) => {
    setChangesOnly(false);
    const chosen = items.find(item => item.changes.length) ?? items[0];
    if (chosen) onPick(chosen);
  };
  return (
    <section className="hm-trace-calendar" id={id} aria-label="历史路由日历">
      <div className="hm-cal-top">
        <div className="hm-cal-month">
          <button type="button" aria-label="上个月" className="hm-route-action"
            disabled={!more && last.day.slice(0, 7) >= month} onClick={() => onMonth(shiftMonth(month, -1))}>
            <ChevronLeft size={16} />
          </button>
          <strong aria-live="polite">{monthLabel}</strong>
          <button type="button" aria-label="下个月" className="hm-route-action"
            disabled={latest.day.slice(0, 7) <= month} onClick={() => onMonth(shiftMonth(month, 1))}>
            <ChevronRight size={16} />
          </button>
        </div>
        <span className="hm-cal-count">{visitor ? '最近 20 轮 · ' : ''}本月 {total} 次采集</span>
        {loading && <Loader2 size={13} aria-label="正在补载历史" className="motion-safe:animate-spin" />}
        <button type="button" className="hm-cal-link" onClick={() => { setChangesOnly(false); onPick(latest); }}>
          回到最新
        </button>
        <button type="button" aria-label="收起日历" className="hm-route-action" onClick={onClose}><X size={14} /></button>
      </div>
      <div className="hm-cal-content">
        <div className="hm-cal-dates">
          <div className="hm-cal-grid" role="group" aria-label={monthLabel + '采集日期'}
            onKeyDown={event => {
              const delta = new Map([['ArrowLeft', -1], ['ArrowRight', 1], ['ArrowUp', -7], ['ArrowDown', 7]]).get(event.key);
              if (!delta) return;
              event.preventDefault();
              const buttons = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>('button'));
              let i = buttons.indexOf(event.target as HTMLButtonElement) + delta;
              while (buttons[i]?.disabled) i += Math.sign(delta);
              buttons[i]?.focus();
            }}>
            {weekdays.map(d => <span key={d} aria-hidden="true">{d}</span>)}
            {days.map((day, idx) => {
              if (!day) return <span key={idx} />;
              const items = byDay.get(day) ?? [];
              const changeCount = items.filter(e => e.changes.length).length;
              const issues = items.filter(e => e.issue).length;
              const desc = dayTitle(day) + '，' + (items.length
                ? [items.length + ' 次采集', changeCount && changeCount + ' 次变动', issues && issues + ' 次异常'].filter(Boolean).join('，')
                : loading ? '正在加载' : '无记录');
              return (
                <button key={day} type="button" title={desc} aria-label={desc} disabled={!items.length}
                  aria-pressed={day === selected.day} aria-current={day === today ? 'date' : undefined}
                  data-change={!!changeCount || undefined} onClick={() => pickDay(items)}>
                  {Number(day.slice(-2))}
                  <span className="hm-cal-marks" aria-hidden="true">
                    {items.length > 0 && (!issues || issues < items.length || changeCount > 0) &&
                      <i data-kind={changeCount ? 'change' : 'sample'} />}
                    {!!issues && <i data-kind="issue" />}
                  </span>
                </button>
              );
            })}
          </div>
          <div className="hm-cal-legend">
            <span><i data-kind="sample" />有记录</span>
            <span><i data-kind="change" />路由变动</span>
            <span><i data-kind="issue" />采集异常</span>
          </div>
        </div>
        <div className="hm-cal-agenda">
          <div className="hm-cal-subhead">
            <strong>{changesOnly ? '本月变动' : activeDay ? dayTitle(activeDay) + ' · ' + visible.length + ' 轮' : '采集记录'}</strong>
            <button type="button" className="hm-cal-filter" aria-pressed={changesOnly}
              title={changesOnly ? '返回当天全部采集记录' : '只看本月发生路由变动的轮次'}
              disabled={!changes.length && !changesOnly} onClick={() => setChangesOnly(v => !v)}>
              {changesOnly ? '返回当天' : '只看变动 · ' + changes.length}
            </button>
          </div>
          <div className="hm-cal-list" ref={list} aria-label="历史采集轮次">
            {!visible.length && <p role="status">{loading ? '正在加载…' : changesOnly ? '本月未观察到路由变动' : '本月暂无记录'}</p>}
            {visible.map(item => {
              const { forward, reverse } = item.round;
              const reading = (d: typeof forward) => d.final_rtt_ms > 0 ? fmtMs(d.final_rtt_ms) : '—';
              const summary = (reverse ? reading(forward) + ' / ' + reading(reverse)
                : (forward.hop_count ? forward.hop_count + ' 跳 · ' : '') + reading(forward));
              return (
                <button key={item.key} type="button" aria-pressed={selected.key === item.key}
                  title={dayTitle(item.day) + ' ' + item.time + ' · ' + (item.path || item.issue || summary)}
                  onClick={() => onPick(item)}>
                  <span className="hm-cal-line">
                    <i data-kind={item.changes.length ? 'change' : item.issue ? 'issue' : 'sample'} />
                    <time>{changesOnly && item.day.slice(-2) + ' 日 '}{item.time}</time>
                    <small>{traceProtocolLabel(forward.protocol)}</small>
                    {item === latest && <b>最新</b>}
                    <span>{summary}</span>
                    <CornerUpRight size={12} />
                  </span>
                  <ChangeSummary entry={item} />
                  {item.issue && <span className="hm-cal-issue">{item.issue}</span>}
                  {!item.changes.length && !item.issue && item.path && <span className="hm-cal-path">{item.path}</span>}
                </button>
              );
            })}
          </div>
        </div>
      </div>
    </section>
  );
}
