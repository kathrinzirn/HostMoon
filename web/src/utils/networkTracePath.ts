import type { TraceDirection, TraceHistoryHop } from './networkTraceHistory';
import { hopAsnTier, type HopTier } from './networkColors.ts';

export interface TracePathStop {
  start: number;
  end: number;
  hops: TraceHistoryHop[];
  profile: { ttl: number; ms: number | null }[];
  multiple: boolean;
  label: string;
  asn: string;
  tier?: HopTier;
  rtt: number | null;
  kind: 'network' | 'private' | 'timeout' | 'unknown' | 'mixed';
  loss: number | null;
}

interface TraceProfilePoint {
  ttl: number;
  ms: number | null;
  estimatedMs?: number;
}

/** 仅供小图绘制。按同一方向的实测 TTL 补齐中间缺口，不修改路径或向首尾外推。 */
export function traceProfilePoints(stops: TracePathStop[]): TraceProfilePoint[] {
  const points: TraceProfilePoint[] = [];
  let left: { ttl: number; ms: number } | undefined;
  for (const { ttl, ms } of stops.flatMap(stop => stop.profile)) {
    if (!Number.isInteger(ttl) || ttl < 1 || ttl > 255) continue;
    // 未完成的探测可能没有记录，与明确超时的跳点一起处理。
    const prev = points.at(-1);
    if (prev) {
      for (let t = prev.ttl + 1; t < ttl; t++) points.push({ ttl: t, ms: null });
    }
    if (ms !== null) {
      if (left && ttl > left.ttl + 1) {
        const step = (ms - left.ms) / (ttl - left.ttl);
        for (let i = points.length - 1; i >= 0 && points[i].ms === null; i--) {
          points[i].estimatedMs = left.ms + (points[i].ttl - left.ttl) * step;
        }
      }
      left = { ttl, ms };
    }
    points.push({ ttl, ms });
  }
  return points;
}

function numericASN(raw?: string): string {
  const digits = raw?.trim().replace(/^AS\s*/i, '') || '';
  const n = Number(digits);
  return /^\d{1,10}$/.test(digits) && n > 0 && n <= 0xffffffff ? String(n) : '';
}

// 仅接收 PublicTraceHopDTO 已脱敏的前缀。这里不从原始 IP 生成公开地址或推断位置。
const publicPrefix = /^(?:\d{1,3}\.\d{1,3}\.\*\.\*|[\da-f]{1,4}:[\da-f]{1,4}(?::\*){6})$/i;

function publicHop(h: TraceHistoryHop): TraceHistoryHop {
  const ip = !h.timeout && h.ip && publicPrefix.test(h.ip) ? h.ip : '';
  // 公开 DTO 只有平均 RTT，不补造管理端的 min_rtt_ms、max_rtt_ms。
  return {
    ttl: h.ttl, ip, asn: ip ? numericASN(h.asn) : '', timeout: h.timeout,
    rtt_ms: h.rtt_ms, loss_pct: h.loss_pct,
  };
}

function isPrivate(h: TraceHistoryHop) {
  const ip = (h.ip || '').toLowerCase().replace(/^::ffff:/, '');
  if (ip.includes('.')) {
    const [a, b] = ip.split('.', 2).map(Number);
    if (a === 10 || a === 127 || (a === 192 && b === 168) || (a === 169 && b === 254) ||
        (a === 172 && b >= 16 && b <= 31) || (a === 100 && b >= 64 && b <= 127)) return true;
  }
  if (ip === '::1' || /^(?:f[cd][\da-f]{2}|fe[89ab][\da-f]):/.test(ip)) return true;
  return /内网|局域网|私有地址|\b(?:RFC\s?(?:1918|6598)|private|LAN)\b/i.test(h.location || '');
}

/** 合并行和展开的每个响应使用同一套规则，内网、空跳和未公开的地址不显示等级。 */
export function traceHopNetwork(h: TraceHistoryHop, visitor: boolean) {
  const internal = !visitor && isPrivate(h);
  const hidden = visitor && !publicPrefix.test(h.ip || '');
  const asn = h.timeout || internal || hidden ? '' : numericASN(h.asn);
  const tier = asn ? hopAsnTier(asn, visitor ? undefined : h.tag) : undefined;
  return { internal, asn, tier };
}

function cityLabel(h: TraceHistoryHop) {
  const location = (h.location || '').trim().replace(/\s*·\s*人工标定$/, '');
  if (!location || location === h.org || location === h.isp || location === h.hostname || /^n\/?a$/i.test(location)) return '';
  // GeoIP 通常为「国家 省 城市」。只去掉中文层级或明确分隔符，保留 San Jose 等多词地名。
  const city = location.split(/[,，·|/]/).at(-1)!.trim().replace(/^.*\p{Script=Han}\s+/u, '').replace(/市$/, '');
  if (city.length > 26 || !/\p{L}/u.test(city) || /[\d:@_]|\S\.\S|未知|保留地址|公司|网络|电信|通信|\b(?:unknown|anycast|telecom|networks?|inc|llc|ltd)\b/i.test(city)) return '';
  return city;
}

function summarizeTTL(ttl: number, hops: TraceHistoryHop[], visitor: boolean): TracePathStop {
  const stop: TracePathStop = {
    start: ttl, end: ttl, hops, kind: 'timeout', label: '', asn: '', rtt: null, loss: null,
    profile: [], multiple: false,
  };
  for (const h of hops) {
    if (h.timeout) continue;
    if (h.loss_pct > 0 && h.loss_pct <= 100) stop.loss = Math.max(stop.loss ?? 0, h.loss_pct);
    if (Number.isFinite(h.rtt_ms) && h.rtt_ms >= 0) stop.rtt = Math.min(stop.rtt ?? Infinity, h.rtt_ms);
    const { internal, asn, tier } = traceHopNetwork(h, visitor);
    const city = visitor || internal ? '' : cityLabel(h);
    const kind = internal ? 'private' : asn || city ? 'network' : 'unknown';
    const label = internal ? '内网' : city || (asn ? '' : '未知');
    if (stop.kind === 'timeout') {
      stop.kind = kind;
      stop.label = label;
      stop.asn = asn;
      stop.tier = tier;
    } else {
      stop.multiple = true;
      if (stop.tier !== tier || stop.asn !== asn) stop.tier = undefined;
      // 同一跳的多个响应不能拼成一个路由器。不同城市或 AS 单列，只呈现共同属性。
      if (stop.kind !== kind || stop.label !== label || stop.asn !== asn) {
        stop.kind = 'mixed';
        if (stop.asn !== asn) stop.asn = '';
        if (stop.label !== label) stop.label = '';
      }
    }
  }
  if (stop.kind === 'mixed' && !stop.label && !stop.asn) stop.label = '多响应';
  stop.profile.push({ ttl, ms: stop.rtt });
  return stop;
}

export function buildTracePath(data: TraceDirection, visitor: boolean): TracePathStop[] {
  const groups = new Map<number, TraceHistoryHop[]>();
  for (const hop of data.hops || []) {
    const hops = groups.get(hop.ttl) || [];
    hops.push(visitor ? publicHop(hop) : hop);
    groups.set(hop.ttl, hops);
  }
  const stops: TracePathStop[] = [];
  for (const [ttl, hops] of [...groups].sort(([a], [b]) => a - b)) {
    const next = summarizeTTL(ttl, hops, visitor);
    const prev = stops.at(-1);
    if (prev && next.kind !== 'mixed' && prev.end + 1 === ttl && prev.kind === next.kind &&
        prev.asn === next.asn && prev.label === next.label && prev.tier === next.tier) {
      prev.end = ttl;
      prev.hops.push(...hops);
      prev.profile.push(...next.profile);
      prev.multiple ||= next.multiple;
      // 组尾实测 RTT，不对跳点取平均或插值。保留整组最高的非零丢包率。
      if (next.rtt !== null) prev.rtt = next.rtt;
      if (next.loss !== null) prev.loss = Math.max(prev.loss ?? 0, next.loss);
    } else {
      stops.push(next);
    }
  }
  return stops;
}
