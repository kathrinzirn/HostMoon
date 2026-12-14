import type { ChinaReturnWaypoint } from '../components/ChinaReturnGlobe';
import { chinaCity } from './chinaCities.ts';
import { CHINA_RETURN_ISPS, isChinaReturnIspName, type ChinaReturnISP } from './chinaEntry.ts';
import type { LinkHealthInfo, LinkLiveStats } from './linkHealth';

export interface PublicChinaCell {
  key: string;
  public_target_id: string;
  trace_enabled: boolean;
  city: string;
  iata: string;
  isp: ChinaReturnISP;
  protocol: 'tcp' | 'icmp';
  family: 'ipv4' | 'ipv6';
  port?: number;
  sample_count: number;
  status?: string;
  mean_ms: number;
  p50_ms: number;
  p95_ms: number;
  max_ms: number;
  loss_pct: number;
  route_path?: string;
  route_label?: string;
  route_detail?: string;
  route_tier?: string;
  hop_count?: number;
  route_waypoints?: ChinaReturnWaypoint[];
  live?: LinkLiveStats;
  health?: LinkHealthInfo;
}

// 游客矩阵和地球只消费公开目标。城市名取自目录，不能用原始探测名称或地址补齐缺失的城市。
export function publicChinaTargets(raw: unknown): PublicChinaCell[] {
  const cells: PublicChinaCell[] = [];
  if (!Array.isArray(raw)) return cells;
  for (const cell of raw) {
    if (cell?.enabled === false || typeof cell?.public_target_id !== 'string' ||
      !cell.public_target_id.trim() || !isChinaReturnIspName(cell.isp)) continue;
    const city = typeof cell.iata === 'string' && chinaCity(cell.iata);
    if (!city) continue;
    const { protocol, family, port } = cell;
    if (family !== 'ipv4' && family !== 'ipv6') continue;
    if (protocol !== 'icmp' && (protocol !== 'tcp' || !Number.isInteger(port) || port < 1 || port > 65535)) continue;
    cells.push({
      key: [cell.public_target_id, protocol, family].join('|'),
      public_target_id: cell.public_target_id,
      trace_enabled: cell.trace_enabled === true,
      city: city.name, iata: city.iata, isp: cell.isp, protocol, family,
      port: protocol === 'tcp' ? port : undefined,
      sample_count: cell.sample_count ?? 0, status: cell.status,
      mean_ms: cell.mean_ms ?? 0, p50_ms: cell.p50_ms ?? 0, p95_ms: cell.p95_ms ?? 0,
      max_ms: cell.max_ms ?? 0, loss_pct: cell.loss_pct ?? 0,
      route_path: cell.route_path, route_label: cell.route_label, route_detail: cell.route_detail,
      route_tier: cell.route_tier, hop_count: cell.hop_count,
      route_waypoints: Array.isArray(cell.route_waypoints) ? cell.route_waypoints : undefined,
      live: cell.live, health: cell.health,
    });
  }
  return cells;
}

export function publicChinaLine({ key, public_target_id, city, iata, isp, protocol, family }: PublicChinaCell) {
  return { key, public_target_id, label: city + isp, iata, protocol, family };
}

export function publicChinaIsps(cells: PublicChinaCell[], protocol: string, family: string): ChinaReturnISP[] {
  const matching = cells.filter(c => c.protocol === protocol);
  const protocolCells = matching.length ? matching : cells;
  const inFamily = protocolCells.filter(c => c.family === family);
  const visible = inFamily.length ? inFamily : protocolCells;
  return CHINA_RETURN_ISPS.map(i => i.name).filter(isp => visible.some(c => c.isp === isp));
}
