import type { GeoNodePoint } from '../components/WorldGeoMap';

export interface MergedPhysicalGeoNode {
  key: string;
  name: string;
  iata?: string;
  primary: GeoNodePoint;
  v4?: GeoNodePoint;
  v6?: GeoNodePoint;
  entries: GeoNodePoint[];
}

/** 去除目标名称末尾的 IPv4 / IPv6 协议栈标记，便于合并同一物理节点的双栈探测条目 */
export function stripIPFamilyLabel(name: string): string {
  const s = String(name ?? '').trim();
  if (!s) return '';
  return s
    .replace(/\s*[\(\[（【]\s*ipv?[46]\s*[\)\]）】]\s*$/i, '')
    .replace(/\s+(?:ipv[46]|v[46])\s*$/i, '')
    .replace(/\s+/g, ' ')
    .trim();
}

function getEffectiveLatency(pt: GeoNodePoint): number {
  const v = Number(pt.metricMs ?? pt.p50Ms ?? pt.meanMs ?? pt.p95Ms ?? 0);
  if (!Number.isFinite(v) || v <= 0) return Number.POSITIVE_INFINITY;
  if (pt.status === 'timeout' || pt.status === 'icmp_unavailable' || Number(pt.lossPct ?? 0) >= 100) {
    return Number.POSITIVE_INFINITY;
  }
  return v;
}

function isBetterSample(candidate: GeoNodePoint, current?: GeoNodePoint): boolean {
  if (!current) return true;
  const cVal = getEffectiveLatency(candidate);
  const curVal = getEffectiveLatency(current);
  if (cVal !== curVal) return cVal < curVal;
  const cLoss = Number(candidate.lossPct ?? 0);
  const curLoss = Number(current.lossPct ?? 0);
  return cLoss < curLoss;
}

/**
 * 将同地区的探测目标按物理节点去重合并（同一节点的 IPv4 与 IPv6 合并为 1 个节点）。
 * - 优先按不可变 `targetHostId` 归并；
 * - 脱敏游客页无 `targetHostId` 时按 `IATA + 去栈后缀名称` 归并，
 *   若遇到多台未设别名的同名脱敏节点（同协议 + 同地址族重复出现），自动按槽位配对 v4/v6，避免误合并为 1 台。
 */
export function dedupePhysicalGeoTargets(items: readonly GeoNodePoint[]): MergedPhysicalGeoNode[] {
  const byHostKey = new Map<string, MergedPhysicalGeoNode>();
  const byNameBuckets = new Map<string, MergedPhysicalGeoNode[]>();
  const ordered: MergedPhysicalGeoNode[] = [];

  for (const pt of items) {
    const cleanName = stripIPFamilyLabel(pt.name) || String(pt.name || '').trim();
    const hostId = String(pt.targetHostId ?? '').trim();
    const iata = String(pt.iata ?? '').trim().toUpperCase();
    const routeTag = pt.routeMode === 'relay' ? `|relay:${pt.relayHostId || ''}` : '';
    const fam = String(pt.family ?? '').trim().toLowerCase();
    const proto = String(pt.protocol ?? '').trim().toLowerCase();

    if (hostId) {
      const key = `host:${hostId}${routeTag}`;
      let rec = byHostKey.get(key);
      if (!rec) {
        rec = { key, name: cleanName, iata: pt.iata, primary: pt, entries: [pt] };
        if (fam === 'ipv6') rec.v6 = pt;
        else if (fam === 'ipv4') rec.v4 = pt;
        byHostKey.set(key, rec);
        ordered.push(rec);
      } else {
        rec.entries.push(pt);
        if (isBetterSample(pt, rec.primary)) rec.primary = pt;
        if (fam === 'ipv6') {
          if (isBetterSample(pt, rec.v6)) rec.v6 = pt;
        } else if (fam === 'ipv4') {
          if (isBetterSample(pt, rec.v4)) rec.v4 = pt;
        }
      }
      continue;
    }

    const baseKey = `name:${iata}|${cleanName.toLowerCase()}${routeTag}`;
    const bucket = byNameBuckets.get(baseKey) || [];
    // 查找一个尚未被同 (protocol, family) 占用的同名槽位，把一对 v4+v6 归入同一物理节点
    let targetRec: MergedPhysicalGeoNode | undefined;
    for (const candidate of bucket) {
      const sameStackOccupied =
        (fam === 'ipv4' || fam === 'ipv6') &&
        candidate.entries.some(
          (e) =>
            String(e.family ?? '').trim().toLowerCase() === fam &&
            String(e.protocol ?? '').trim().toLowerCase() === proto &&
            String(e.targetId ?? e.id) !== String(pt.targetId ?? pt.id)
        );
      if (!sameStackOccupied) {
        targetRec = candidate;
        break;
      }
    }

    if (!targetRec) {
      const slotIdx = bucket.length;
      targetRec = {
        key: slotIdx === 0 ? baseKey : `${baseKey}#${slotIdx}`,
        name: cleanName,
        iata: pt.iata,
        primary: pt,
        entries: [pt],
      };
      if (fam === 'ipv6') targetRec.v6 = pt;
      else if (fam === 'ipv4') targetRec.v4 = pt;
      bucket.push(targetRec);
      byNameBuckets.set(baseKey, bucket);
      ordered.push(targetRec);
    } else {
      targetRec.entries.push(pt);
      if (isBetterSample(pt, targetRec.primary)) targetRec.primary = pt;
      if (fam === 'ipv6') {
        if (isBetterSample(pt, targetRec.v6)) targetRec.v6 = pt;
      } else if (fam === 'ipv4') {
        if (isBetterSample(pt, targetRec.v4)) targetRec.v4 = pt;
      }
    }
  }

  ordered.sort((a, b) => {
    const av = getEffectiveLatency(a.primary);
    const bv = getEffectiveLatency(b.primary);
    if (av !== bv) return av - bv;
    return a.name.localeCompare(b.name, 'zh-CN');
  });
  return ordered;
}

/** Resolve a backbone peer against one source's measured routes, including public aliases. */
export function findMeasuredPeer(
  cities: readonly GeoNodePoint[],
  peer: { id: string; name: string; iata?: string; lat: number; lon: number }
): GeoNodePoint | undefined {
  const entries = cities.flatMap(city => city.clusterTargets ?? [city]);
  const id = peer.id.replace(/^peer:/, '');
  const exact = entries.find(point => point.targetHostId === id || point.targetId === id || point.id === id);
  if (exact || id.startsWith('pub_')) return exact;
  const aliases = entries.filter(point => !point.targetHostId && stripIPFamilyLabel(point.name) === peer.name &&
    (point.iata && peer.iata ? point.iata === peer.iata :
      Math.abs(point.lat - peer.lat) < 0.25 && Math.abs(point.lon - peer.lon) < 0.25));
  const matches = dedupePhysicalGeoTargets(aliases);
  return matches.length === 1 ? matches[0].primary : undefined;
}
