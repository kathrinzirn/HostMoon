// 路由追踪历史「连续相同路径」折叠合并纯工具（零依赖，可供浏览器与 Node 单测共用）

function hasMeaningfulRouteChange(
  changedFrom?: string,
  routeLabel?: string,
  success = true
): boolean {
  if (!success) return false;
  const from = (changedFrom || '').trim();
  const curr = (routeLabel || '').trim();
  if (!from || !curr) return false;
  return from.toLowerCase() !== curr.toLowerCase();
}

/** 路由历史记录最小字段约束（兼容 NetTraceRecordItem） */
export interface TraceHistoryLike {
  id: number;
  protocol?: string;
  route_label: string;
  route_path?: string;
  route_detail?: string;
  route_tier?: string;
  route_signature?: string;
  asn_path?: string[];
  changed_from?: string;
  hop_count: number;
  final_rtt_ms: number;
  success: boolean;
  error?: string;
  collected_at: string;
}

export interface TraceHistoryGroup<T extends TraceHistoryLike = TraceHistoryLike> {
  /** 稳定分组键（以该段最新记录 id 锚定） */
  key: string;
  /** 组内最新一条（倒序下标 0） */
  latest: T;
  /** 组内最旧一条（倒序末尾） */
  oldest: T;
  /** 组内全部记录（保持时间倒序） */
  items: T[];
  /** 连续相同路径记录数 */
  count: number;
  /** 该段是否包含全历史最新记录（history[0]） */
  isLatestOverall: boolean;
  /** 若该段起始记录（oldest）存在有效路径变更，提升到分组卡片展示 */
  changedFrom?: string;
  /** 若组内存在比 route_label 更完整的前置路径，提供代表性 route_path 供拆段区分展示 */
  distinctRoutePath?: string;
  /** 组内因部分跳点无回复/同集合顺位波动而沿用前序状态的记录数 */
  heldCount: number;
  /** 组内有效末端延迟最小值 / 最大值（无有效样本为 0） */
  minRttMs: number;
  maxRttMs: number;
  /** 组内有效跳数最小值 / 最大值 */
  minHops: number;
  maxHops: number;
  /** 跨越的自然日数（同一天为 1；无法解析时间为 0） */
  daySpan: number;
}

const DOMESTIC_BACKBONE_TOKENS = new Set([
  'CTG',
  'CN2',
  '163',
  '10099',
  '9929',
  '4837',
  'CMIN2',
  'CMI',
  'CMNET',
  'CERNET',
  'CERNET2',
  'AS23764',
  'AS64079',
  'AS4809',
  'AS4134',
  'AS10099',
  'AS9929',
  'AS4837',
  'AS58807',
  'AS58453',
  'AS9808',
  'AS4538',
  'AS23910',
]);

/** 判断单条记录是否由后端缺跳保态机制沿用了前序状态 */
export function isStabilizedTraceRecord(rec?: Pick<TraceHistoryLike, 'route_detail'> | null): boolean {
  const detail = (rec?.route_detail || '').trim();
  return detail.includes('沿用前序状态');
}

/** 与后端 nettrace/runner.go normalizeRouteSignature 保持一致，消除 "4837|4837" vs "4837" 冗余差异 */
export function normalizeTraceSignature(label?: string, sig?: string): string {
  const lbl = (label || '').trim();
  const s = (sig || '').trim();
  if (!s) return lbl.toUpperCase();
  if (lbl && s.toUpperCase() === `${lbl}|${lbl}`.toUpperCase()) {
    return lbl.toUpperCase();
  }
  return s.toUpperCase();
}

/**
 * 计算单条追踪记录的归一化路径合并主键：
 * - 成功记录仅按 `ok|<protocol>|<route_label>` 归类，避免落地前偶发 `*` 超时导致
 *   `CUP-9929|10099>9929` 与 `CUP-9929|10099>9929>4837` 来回切碎连续历史；
 * - 真正的前置国际过境互斥（如 `NTT → Arelion-163` vs `Cogent → Arelion-163`）在分组阶段
 *   通过 `hasMutuallyExclusiveTransit` 精确断开。
 */
export function buildTracePathGroupKey(rec: TraceHistoryLike): string {
  const proto = (rec.protocol || 'tcp').trim().toLowerCase();
  if (!rec.success) {
    const err = (rec.error || '').trim().toLowerCase().slice(0, 64);
    return `fail|${proto}|${err}`;
  }
  const label = (rec.route_label || '').trim().toUpperCase();
  return `ok|${proto}|${label}`;
}

function normalizeTransitToken(raw: string): string {
  return raw.trim().toUpperCase();
}

/** 提取一条成功记录的「前置国际过境段」令牌集合（剥离末尾 route_label 及其对应的国内骨干段） */
function extractPreDomesticTransitTokens(rec: TraceHistoryLike): Set<string> {
  const out = new Set<string>();
  if (!rec.success) return out;

  const labelUp = (rec.route_label || '').trim().toUpperCase();
  const labelParts = labelUp.split('-').map((p) => p.trim()).filter(Boolean);
  const labelTail = labelParts.length > 0 ? labelParts[labelParts.length - 1] : '';
  const labelHead = labelParts.length > 1 ? labelParts[0] : '';

  const rawPath = (rec.route_path || '').trim();
  if (rawPath) {
    const segs = rawPath
      .split(/\s*(?:→|->)\s*/)
      .map(normalizeTransitToken)
      .filter(Boolean);
    // 剥离末尾与 route_label 或其国内尾段等价的部分
    while (segs.length > 0) {
      const last = segs[segs.length - 1];
      if (last === labelUp || (labelTail && last === labelTail && DOMESTIC_BACKBONE_TOKENS.has(labelTail))) {
        segs.pop();
        continue;
      }
      break;
    }
    for (const s of segs) {
      if (!s || DOMESTIC_BACKBONE_TOKENS.has(s)) continue;
      // 若 route_label 形如 "Arelion-163"，其主 Tier-1 "ARELION" 已由主键锁定，不计入前置差异
      if (labelHead && s === labelHead) continue;
      out.add(s);
    }
    return out;
  }

  // 兼容未持久化 route_path 的旧记录：从 route_signature 提取 `|` 后的非国内骨干国际过境令牌
  const sig = normalizeTraceSignature(rec.route_label, rec.route_signature);
  const bar = sig.indexOf('|');
  if (bar >= 0 && bar + 1 < sig.length) {
    const toks = sig
      .slice(bar + 1)
      .split('>')
      .map(normalizeTransitToken)
      .filter(Boolean);
    for (const tok of toks) {
      if (tok === labelUp || DOMESTIC_BACKBONE_TOKENS.has(tok)) continue;
      if (labelHead && tok === labelHead) continue;
      out.add(tok);
    }
  }
  return out;
}

/**
 * 判断两个前置国际过境令牌集合是否存在互斥新中转：
 * - 任一方为空（常见于部分跳超时缺漏）或互为子集 -> 不互斥，允许合并；
 * - 双方均含对方没有的独立过境商（如 {NTT} vs {COGENT}） -> 互斥，断开分段。
 */
function hasMutuallyExclusiveTransit(a: ReadonlySet<string>, b: ReadonlySet<string>): boolean {
  if (a.size === 0 || b.size === 0) return false;
  let aOnly = false;
  for (const x of a) {
    if (!b.has(x)) {
      aOnly = true;
      break;
    }
  }
  if (!aOnly) return false;
  for (const y of b) {
    if (!a.has(y)) {
      return true;
    }
  }
  return false;
}

function parseLocalDayIndex(iso: string): number | null {
  if (!iso) return null;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return null;
  // 按本地自然日计算跨天数（避免 23:50 与次日 00:10 算成 0 天）
  return Math.floor(Date.UTC(d.getFullYear(), d.getMonth(), d.getDate()) / 86_400_000);
}

/**
 * 将时间倒序的路由追踪历史记录按「连续相同路径」合并为折叠分组：
 * - 相邻两条 `ok|<protocol>|<route_label>` 主键相同、较新一条自身未标注有效 changed_from，
 *   且前置国际过境段不存在互斥新中转（互为子集/缺跳均合并）时归入同一段；
 * - 若较旧一条带有有效 changed_from（例如连续 10 天 CUP-9929 的起始那条 `CUP → CUP-9929`），
 *   它作为本段起点并入本段并把 changed_from 提升至卡片显示，随后在其与更旧记录之间断开。
 */
export function groupConsecutiveTraceHistory<T extends TraceHistoryLike>(
  records: readonly T[]
): TraceHistoryGroup<T>[] {
  if (!records || records.length === 0) return [];

  const buckets: Array<{ key: string; items: T[]; pathKey: string; transitUnion: Set<string> }> = [];

  for (let i = 0; i < records.length; i += 1) {
    const rec = records[i];
    const pathKey = buildTracePathGroupKey(rec);
    const recTransit = extractPreDomesticTransitTokens(rec);
    const curBucket = buckets[buckets.length - 1];

    if (curBucket) {
      const prevNewer = curBucket.items[curBucket.items.length - 1];
      const prevNewerChanged = hasMeaningfulRouteChange(
        prevNewer.changed_from,
        prevNewer.route_label,
        prevNewer.success
      );
      if (
        !prevNewerChanged &&
        curBucket.pathKey === pathKey &&
        !hasMutuallyExclusiveTransit(curBucket.transitUnion, recTransit)
      ) {
        curBucket.items.push(rec);
        for (const tok of recTransit) {
          curBucket.transitUnion.add(tok);
        }
        continue;
      }
    }

    buckets.push({
      key: `grp-${rec.id}`,
      items: [rec],
      pathKey,
      transitUnion: new Set(recTransit),
    });
  }

  return buckets.map((b, idx) => {
    const latest = b.items[0];
    const oldest = b.items[b.items.length - 1];
    let minRttMs = Infinity;
    let maxRttMs = 0;
    let minHops = Infinity;
    let maxHops = 0;
    let minDay = Infinity;
    let maxDay = -Infinity;
    let heldCount = 0;
    let bestRoutePath = '';

    for (const item of b.items) {
      if (typeof item.final_rtt_ms === 'number' && Number.isFinite(item.final_rtt_ms) && item.final_rtt_ms > 0) {
        if (item.final_rtt_ms < minRttMs) minRttMs = item.final_rtt_ms;
        if (item.final_rtt_ms > maxRttMs) maxRttMs = item.final_rtt_ms;
      }
      if (typeof item.hop_count === 'number' && Number.isFinite(item.hop_count) && item.hop_count > 0) {
        if (item.hop_count < minHops) minHops = item.hop_count;
        if (item.hop_count > maxHops) maxHops = item.hop_count;
      }
      const di = parseLocalDayIndex(item.collected_at);
      if (di !== null) {
        if (di < minDay) minDay = di;
        if (di > maxDay) maxDay = di;
      }
      if (isStabilizedTraceRecord(item)) {
        heldCount += 1;
      }
      const rp = (item.route_path || '').trim();
      if (rp && rp.length > bestRoutePath.length) {
        bestRoutePath = rp;
      }
    }

    const labelNorm = (latest.route_label || '').trim().toUpperCase();
    const distinctRoutePath =
      bestRoutePath && bestRoutePath.toUpperCase() !== labelNorm ? bestRoutePath : undefined;

    const changedFrom = hasMeaningfulRouteChange(
      oldest.changed_from,
      oldest.route_label,
      oldest.success
    )
      ? oldest.changed_from
      : undefined;

    return {
      key: b.key,
      latest,
      oldest,
      items: b.items,
      count: b.items.length,
      isLatestOverall: idx === 0,
      changedFrom,
      distinctRoutePath,
      heldCount,
      minRttMs: Number.isFinite(minRttMs) ? minRttMs : 0,
      maxRttMs,
      minHops: Number.isFinite(minHops) ? minHops : 0,
      maxHops,
      daySpan: Number.isFinite(minDay) && maxDay >= minDay ? maxDay - minDay + 1 : 0,
    };
  });
}

function pad2(n: number): string {
  return n < 10 ? `0${n}` : String(n);
}

/** 格式化合并历史组的时间跨度（同日显示 HH:mm–HH:mm，跨日显示 MM/DD – MM/DD，跨年补年份） */
export function formatTraceGroupTimeRange(oldestIso: string, latestIso: string): string {
  const o = new Date(oldestIso);
  const l = new Date(latestIso);
  if (Number.isNaN(o.getTime()) || Number.isNaN(l.getTime())) {
    return latestIso || oldestIso || '—';
  }
  const sameYear = o.getFullYear() === l.getFullYear();
  const sameDay = sameYear && o.getMonth() === l.getMonth() && o.getDate() === l.getDate();
  if (sameDay) {
    return `${l.getFullYear()}/${l.getMonth() + 1}/${l.getDate()} ${pad2(o.getHours())}:${pad2(o.getMinutes())}–${pad2(l.getHours())}:${pad2(l.getMinutes())}`;
  }
  if (sameYear) {
    return `${o.getMonth() + 1}/${o.getDate()} – ${l.getMonth() + 1}/${l.getDate()}`;
  }
  return `${o.getFullYear()}/${o.getMonth() + 1}/${o.getDate()} – ${l.getFullYear()}/${l.getMonth() + 1}/${l.getDate()}`;
}
