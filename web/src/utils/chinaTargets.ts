import { chinaCity } from './chinaCities.ts';

export const families = ['ipv4', 'ipv6'] as const;
export const carriers = ['电信', '联通', '移动', '教育网'] as const;
export type Family = (typeof families)[number];
export type Carrier = (typeof carriers)[number];
export interface ChinaTarget {
  iata: string;
  family: Family;
  isp: Carrier;
  address: string;
  tcp_port: number;
}
export interface TargetSettings {
  china_isp_targets?: ChinaTarget[];
  china_isp_configured?: boolean;
  china_isp_icmp_enabled?: boolean;
}
export interface DraftSlot {
  iata: string;
  isp: Carrier;
  family: Family;
  address: string;
  port: string;
}
export type TargetDraft = Record<string, DraftSlot>;
export const slotKey = (iata: string, isp: Carrier, family: Family) => [iata, isp, family].join('/');

interface TargetLocation {
  category?: string;
  target_host_id?: string;
  region?: string;
}

/** 与 model.IsChinaISPTarget 一致，国内的纳管主机和节点互测始终保留。 */
export function isChinaISPTarget(target: TargetLocation): boolean {
  const category = target.category?.trim().toLowerCase();
  if (category === 'mesh' || target.target_host_id?.trim()) return false;
  return category === 'china_isp' || target.region?.trim().toUpperCase() === 'CN';
}

/** 排名会根据 IATA 补全地区，优先按目标原始配置判断旧版 CN 线路。 */
export function chinaPointMatcher(targets: readonly (TargetLocation & { id: string })[]) {
  const configured = new Map(targets.map(t => [t.id, isChinaISPTarget(t)]));
  return (line: TargetLocation & { target_id?: string }) =>
    !line.target_host_id?.trim() && (configured.get(line.target_id ?? '') ?? isChinaISPTarget(line));
}

export function validProbeAddress(value: string, family: string, allowSingleLabel = false): boolean {
  const addr = value.trim().toLowerCase();
  if (addr.includes(':')) {
    if (family === 'ipv4' || !/^[\da-f:.]+$/.test(addr)) return false;
    try {
      return !new URL('http://[' + addr + ']/').hostname.startsWith('[::ffff:');
    } catch {
      return false;
    }
  }
  if (/^[\d.]+$/.test(addr)) {
    const parts = addr.split('.');
    return (
      family !== 'ipv6' && parts.length === 4 && parts.every((p) => /^(0|[1-9]\d{0,2})$/.test(p) && Number(p) < 256)
    );
  }
  const domain = addr.replace(/\.$/, '');
  const labels = domain.split('.');
  return (
    domain.length <= 253 &&
    (allowSingleLabel || labels.length > 1) &&
    !/^\d+$/.test(labels.at(-1)!) &&
    labels.every((label) => /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(label))
  );
}

export function draftFromTargets(targets: ChinaTarget[]): TargetDraft {
  return Object.fromEntries(
    targets.map(({ iata, isp, family, address, tcp_port }) => [
      slotKey(iata, isp, family),
      { iata, isp, family, address, port: String(tcp_port) },
    ]),
  );
}

export function validateChinaTargets(draft: TargetDraft) {
  const targets: ChinaTarget[] = [];
  const errors: Record<string, string> = {};
  const used = new Map<string, string>();
  for (const [key, slot] of Object.entries(draft)) {
    const { iata, isp, family } = slot;
    const address = slot.address.trim().toLowerCase();
    const port = slot.port.trim();
    if (!address && !port) continue;
    if (!address) errors[key] = '请填写地址';
    else if (!validProbeAddress(address, family))
      errors[key] = '请填写域名或 ' + (family === 'ipv4' ? 'IPv4' : 'IPv6') + ' 地址';
    else if (!/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535) errors[key] = '请填写 1–65535 的端口';
    else {
      const id =
        family +
        '/' +
        (address.includes(':') ? new URL('http://[' + address + ']/').hostname : address.replace(/\.$/, ''));
      const other = used.get(id);
      if (other) errors[key] = '与' + other + '地址重复';
      else {
        used.set(id, (chinaCity(iata)?.name ?? iata) + isp);
        targets.push({ iata, isp, family, address, tcp_port: Number(port) });
      }
    }
  }
  return { targets, errors };
}
