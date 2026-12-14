import { formatFullRoutePath, hasMeaningfulRouteChange } from './networkColors.ts';
import { observedASPath, traceStatusText, type NetTraceRecordItem, type RouteHistory, type TraceDirection, type TraceRound } from './networkTraceHistory.ts';
import { traceHopNetwork } from './networkTracePath.ts';
import { groupConsecutiveTraceHistory, isStabilizedTraceRecord } from './traceHistory.ts';

export type CalendarEntry = {
  key: string;
  day: string;
  time: string;
  round: TraceRound;
  changes: { direction: string; before: string; after: string }[];
  issue: string;
  path: string;
};

export function chinaRound(record: NetTraceRecordItem): TraceRound {
  const timeout = !!record.hops?.length && record.hops.every(hop => hop.timeout);
  return {
    collected_at: record.collected_at, history_id: record.id, china: record,
    forward: {
      protocol: record.protocol === 'icmp' || record.protocol === 'udp' ? record.protocol : 'tcp',
      status: !record.success ? 'failed' : timeout ? 'timeout' : 'observed',
      hop_count: record.hop_count, final_rtt_ms: record.final_rtt_ms, hops: record.hops,
      target_addr: record.target_addr, target_port: record.target_port, resolved_ip: record.resolved_ip, error: record.error,
    },
  };
}

// 管理端使用存储顺序及稳定标识，避免同一时刻的两轮合并。公开数据不保留任何内部行号。
function stableKey(r: TraceRound) {
  return r.history_id ? String(r.history_id) : r.collected_at;
}

export function mergeHistoryHead(head: RouteHistory, prev: RouteHistory | null, keepArchive: boolean): RouteHistory {
  if (!prev?.items.length || !head.items.length || !head.history_revision ||
      head.history_revision !== prev.history_revision) return head;
  // 历史不可改写。游标外的清理和位置标定会更新版本，轮询同一首页时复用已计算的月份。
  const same = prev.items.length >= head.items.length && head.items.every((r, i) =>
    stableKey(r) === stableKey(prev.items[i]) && r.collected_at === prev.items[i].collected_at);
  if (same && (head.items.length === prev.items.length || (keepArchive && head.next_cursor))) {
    return { ...head, items: prev.items, next_cursor: head.items.length === prev.items.length ? head.next_cursor : prev.next_cursor };
  }
  if (!keepArchive || !head.next_cursor) return head;
  const last = stableKey(head.items[head.items.length - 1]);
  const idx = prev.items.findIndex(r => stableKey(r) === last);
  if (idx < 0 || idx === prev.items.length - 1) return head;
  return { ...head, items: [...head.items, ...prev.items.slice(idx + 1)], next_cursor: prev.next_cursor };
}

const two = (value: number) => String(value).padStart(2, '0');

export function dayOf(date: Date) {
  return [date.getFullYear(), two(date.getMonth() + 1), two(date.getDate())].join('-');
}

export function monthOf(iso: string) {
  return dayOf(new Date(iso)).slice(0, 7);
}

export function shiftMonth(month: string, offset: number) {
  const [year, m] = month.split('-').map(Number);
  return dayOf(new Date(year, m - 1 + offset, 1)).slice(0, 7);
}

// 星期一开始，按浏览器本地日期分桶。跨夏令时的日期不能用 24 小时逐日累加。
export function monthGrid(month: string) {
  const [year, m] = month.split('-').map(Number);
  const offset = (new Date(year, m - 1, 1).getDay() + 6) % 7;
  const days = new Date(year, m, 0).getDate();
  return Array.from({ length: Math.ceil((days + offset) / 7) * 7 }, (_, i) =>
    i >= offset && i < offset + days ? month + '-' + two(i - offset + 1) : '');
}

function routeLabel(row: NetTraceRecordItem) {
  return formatFullRoutePath(row.route_path, row.route_signature, row.route_label) || row.route_label;
}

function asSequence(dir: TraceDirection, visitor: boolean) {
  return observedASPath({
    ...dir, hops: dir.hops?.map(hop => ({ ...hop, asn: traceHopNetwork(hop, visitor).asn })),
  });
}

function issueText(d: TraceDirection) {
  return d.status === 'reached' || d.status === 'observed' ? '' : traceStatusText[d.status] || '采集异常';
}

// 前一轮可能在上个月，甚至在下一页。失败、不可用或仅有缺跳的轮次不能作为比较基准。
export function needsEarlierRounds(items: TraceRound[], month: string) {
  if (!items.length || !month) return false;
  if (monthOf(items[items.length - 1].collected_at) >= month) return true;
  const missing = new Set<string>();
  for (const item of items) {
    const m = monthOf(item.collected_at);
    if (m > month) continue;
    if (m < month && !missing.size) break;
    for (const [side, d] of [['f', item.forward], ['r', item.reverse]] as const) {
      if (!d || issueText(d) || isStabilizedTraceRecord(item.china)) continue;
      if (!item.china?.route_label && !d.hops?.some(h => traceHopNetwork(h, false).asn)) continue;
      const key = side + (d.protocol || 'tcp');
      if (m === month) missing.add(key);
      else missing.delete(key);
    }
  }
  return missing.size > 0;
}

// 仅比较同一测量条件下的可见 AS 顺序，未知或并列响应缺失不能作为改道证据。
function compareAS(previous: string[], current: string[]) {
  let start = 0;
  while (start < previous.length && previous[start] === current[start]) start++;
  let prevEnd = previous.length, nextEnd = current.length;
  while (prevEnd > start && nextEnd > start && previous[prevEnd - 1] === current[nextEnd - 1]) {
    prevEnd--;
    nextEnd--;
  }
  const before = previous.slice(start, prevEnd);
  const after = current.slice(start, nextEnd);
  if (!before.length || !after.length) return;
  // 超时或等价多路径的部分响应可能让本轮只观测到上轮的一部分跳点。
  function subset(shorter: string[], longer: string[]) {
    let i = 0;
    for (const ttl of longer) {
      if (shorter[i].split('/').every(asn => ttl.split('/').includes(asn))) i++;
      if (i === shorter.length) return true;
    }
    return false;
  }
  if (subset(before, after) || subset(after, before)) return;
  return { before: before.join(' › '), after: after.join(' › ') };
}

export function traceCalendar(items: TraceRound[], visitor: boolean): CalendarEntry[] {
  const counts = new Map<string, number>();
  const entries: CalendarEntry[] = items.map(round => {
    const date = new Date(round.collected_at);
    const id = visitor ? round.collected_at : stableKey(round);
    const duplicate = counts.get(id) || 0;
    counts.set(id, duplicate + 1);
    const { forward, reverse } = round;
    const issue = !reverse ? issueText(forward) : [
      issueText(forward) && '去程' + issueText(forward),
      issueText(reverse) && '回程' + issueText(reverse),
    ].filter(Boolean).join(' · ');
    return {
      key: duplicate ? id + '#' + duplicate : id, round, issue, changes: [], path: '',
      day: dayOf(date), time: [date.getHours(), date.getMinutes(), date.getSeconds()].map(two).join(':'),
    };
  });

  const previous = new Map<string, { endpoint: string; path: string[]; china?: NetTraceRecordItem }>();
  for (let i = entries.length - 1; i >= 0; i--) {
    const entry = entries[i];
    const { forward, reverse } = entry.round;
    const china = !visitor ? entry.round.china : undefined;
    for (const [direction, d] of [['去程', forward], ['回程', reverse]] as const) {
      if (!d || issueText(d)) continue;
      const key = direction + ':' + (d.protocol || 'tcp');
      const endpoint = JSON.stringify([!!d.used_public_egress, !visitor && d.target_addr, !visitor && d.target_port,
        !visitor && d.resolved_ip]);
      const prev = previous.get(key);
      const base = prev?.endpoint === endpoint ? prev : undefined;
      const path = asSequence(d, visitor);
      entry.path ||= (china && routeLabel(china)) || path.join(' › ');
      if (china) {
        const from = china.changed_from?.trim();
        // 沿用四网采集器的路径保态和过境商判断，忽略仅有缺跳的波动。
        if (!isStabilizedTraceRecord(china)) {
          if (china.route_label !== '直连/未知' && from !== '直连/未知' &&
              hasMeaningfulRouteChange(from, china.route_label, china.success)) {
            entry.changes.push({ direction: '', before: from!, after: china.route_label });
          } else if (base?.china && china.route_label && china.route_label !== '直连/未知' &&
              china.route_label === base.china.route_label && china.asn_path?.length &&
              (china.final_rtt_ms > 0 || path.length >= 3) &&
              groupConsecutiveTraceHistory([china, base.china]).length > 1) {
            entry.changes.push({ direction: '', before: routeLabel(base.china), after: routeLabel(china) });
          }
        } else if (base) continue;
      } else {
        if (!path.length) continue;
        if (base?.path.length) {
          const change = compareAS(base.path, path);
          if (change) entry.changes.push({ direction: reverse ? direction : '', ...change });
        }
      }
      previous.set(key, { endpoint, path, china });
    }
  }
  return entries;
}
