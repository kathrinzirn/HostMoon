import { stripIPFamilyLabel } from './globeDedupe.ts';
import type { GlobalTraceFamily } from './networkGlobalTrace';

export interface ObservationLine {
  target_id: string;
  target_host_id?: string;
  target_name?: string;
  iata?: string;
  family?: string;
  protocol?: string;
  route_mode?: string;
  relay_host_id?: string;
}

export function lineKey(t: ObservationLine): string {
  return `${t.target_id}|${t.protocol || ''}|${t.family || ''}|${t.route_mode || 'direct'}|${t.relay_host_id || ''}`;
}

export function targetNodeKey(t: ObservationLine): string {
  if (t.target_host_id) return `host:${t.target_host_id}`;
  const name = stripIPFamilyLabel(t.target_name || t.target_id || lineKey(t));
  return `name:${(t.iata || '').trim().toUpperCase()}|${name.toLowerCase()}`;
}

// 只跨源保留目标身份和用户偏好。延迟、告警、坐标必须来自新源自己的目录。
export function inspectGeoLine(t: ObservationLine) {
  return {
    nodeKey: targetNodeKey(t), selectedKey: lineKey(t), name: stripIPFamilyLabel(t.target_name || t.target_id),
    family: t.family || 'ipv4', protocol: t.protocol || '',
  };
}

export type GeoInspectState = ReturnType<typeof inspectGeoLine>;

export function observationTargets<T extends ObservationLine>(lines: readonly T[], sourceId: string) {
  const choices = new Map<string, T[]>();
  for (const line of lines) {
    if (line.target_host_id === sourceId || line.route_mode === 'relay' || line.relay_host_id) continue;
    const key = targetNodeKey(line);
    const group = choices.get(key);
    if (group) group.push(line);
    else choices.set(key, [line]);
  }
  return choices;
}

// 先定主机，再在它的实测线路内选协议栈。切源缺少原对端时不得用同城另一台代替。
export function pickObservationLine<T extends ObservationLine>(
  choices: ReadonlyMap<string, T[]>, key: string, pref?: GeoInspectState | null,
): T | undefined {
  const lines = choices.get(key);
  if (!lines || !pref) return lines?.[0];
  const sameFamily = (line: T) => (line.family || 'ipv4') === pref.family;
  return (pref.nodeKey === key && lines.find(line => lineKey(line) === pref.selectedKey)) ||
    lines.find(line => sameFamily(line) && line.protocol === pref.protocol) ||
    lines.find(sameFamily) || lines.find(line => line.protocol === pref.protocol) || lines[0];
}

export function reverseObservation(pref: GeoInspectState, sourceId: string, sourceName: string): GeoInspectState {
  return { ...pref, selectedKey: '', nodeKey: `host:${sourceId}`, name: sourceName };
}

export type TraceFamilyIndex = Record<string, GlobalTraceFamily[]>;

export function recordedFamilies(index: TraceFamilyIndex | undefined, hostId?: string): GlobalTraceFamily[] {
  const families = hostId && index?.[hostId];
  if (!Array.isArray(families)) return [];
  return (['ipv4', 'ipv6'] as const).filter(family => families.includes(family));
}

// 双向路由可查看已停测的地址族。此时仅定位两端，不用另一栈的延迟和健康值高亮。
export function observedFamilyLine<T extends ObservationLine>(
  lines: readonly T[], active: T, family?: GlobalTraceFamily,
): T | undefined {
  if (!family || (active.family || 'ipv4') === family) return active;
  return lines.find(line => line.family === family && line.protocol === active.protocol)
    ?? lines.find(line => line.family === family);
}
