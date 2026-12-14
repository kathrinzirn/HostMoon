import type { PublicGlobalTargetItem } from '../components/PublicGlobalTLSChart';
import { publicChinaTargets, type PublicChinaCell } from './chinaPublicTargets.ts';
import { buildPublicGlobalTargetKey } from './networkLabels.ts';
import type { TraceFamilyIndex } from './networkObservation';
import type { ChinaTraceTarget } from './networkTraceHistory';

interface PublicTraceSource {
  source_public_id: string;
  source_alias?: string;
  allow_global_net?: boolean;
  allow_china_isp?: boolean;
  has_china_isp?: boolean;
  has_global_net?: boolean;
}

type PublicTraceCache = Record<string, (PublicTraceSource & {
  china_isp?: unknown;
  target_ranking?: unknown;
}) | undefined>;

interface PublicTraceInputs {
  tab: string;
  config: {
    enabled?: boolean;
    show_network_tab?: boolean;
    show_mesh_in_public?: boolean;
    show_china_traces?: boolean;
    show_global_traces?: boolean;
  };
  sources: readonly PublicTraceSource[];
  selectedSourceId: string;
  globalTargets: readonly PublicGlobalTargetItem[];
  chinaCells: readonly PublicChinaCell[];
  pins: readonly { source_public_id: string; key: string }[];
  cache: PublicTraceCache;
}

export interface PublicTraceLink {
  publicSourceId: string;
  publicTargetId: string;
  sourceName: string;
  targetName: string;
  family: 'ipv4' | 'ipv6';
  publicPeerId?: string;
  china?: ChinaTraceTarget;
}

export function makePublicPinKey(sourcePublicId: string, lineKey: string): string {
  return `${sourcePublicId}::${lineKey}`;
}

export function publicRouteKey(sourceId: string, peerId: string, family: 'ipv4' | 'ipv6') {
  return makePublicPinKey(sourceId, `route:${peerId}:${family}`);
}

const publicPeer = /^pub_[a-zA-Z0-9_-]+$/;
const publicTarget = /^ptgt_[a-zA-Z0-9_-]+$/;

// 仅用本轮已授权的公开引用。没有公开对端 ID 的目标按探测任务区分，禁止用同名别名猜测关联。
export function publicObservationTargets(targets: readonly PublicGlobalTargetItem[]) {
  const groups = new Map<string, PublicGlobalTargetItem[]>();
  for (const target of targets) {
    const id = target.public_target_id;
    if (!id || !publicTarget.test(id) || target.route_mode === 'relay') continue;
    const key = target.peer_public_id && publicPeer.test(target.peer_public_id) ? target.peer_public_id : id;
    const lines = groups.get(key);
    if (lines) lines.push(target);
    else groups.set(key, [target]);
  }
  return groups;
}

export function publicHistoryIndex(links: ReadonlyMap<string, PublicTraceLink>, sourceId: string): TraceFamilyIndex {
  const index: TraceFamilyIndex = {};
  for (const link of links.values()) {
    if (link.publicSourceId !== sourceId || !link.publicPeerId) continue;
    const families = index[link.publicPeerId] ??= [];
    if (!families.includes(link.family)) families.push(link.family);
  }
  return index;
}

// 非当前观测源的固定曲线不会跟随当前源轮询。详情拒绝访问后只撤下该目标的入口，
// 保留同源其他目标和延迟图，重新加载该源时再以新投影为准。
export function disableUnavailablePublicTrace(cache: PublicTraceCache, tab: string, link: PublicTraceLink): PublicTraceCache {
  const { publicSourceId: id, publicTargetId } = link;
  const snapshot = cache[id];
  const field = tab === 'china' ? 'china_isp' : 'target_ranking';
  const targets = snapshot?.[field];
  if (snapshot?.source_public_id !== id || !Array.isArray(targets)) return cache;
  const next = targets.map(target => {
    if (tab === 'global' && link.publicPeerId && target?.peer_public_id === link.publicPeerId &&
        target.trace_targets?.[link.family] === publicTargetId) {
      const refs = { ...target.trace_targets };
      delete refs[link.family];
      return { ...target, trace_targets: refs, trace_enabled: target.family === link.family ? false : target.trace_enabled };
    }
    return target?.public_target_id === publicTargetId ? { ...target, trace_enabled: false } : target;
  });
  return { ...cache, [id]: { ...snapshot, [field]: next } };
}

// 面板只保留选中的键。每次刷新都用最新公开目录与目标快照重建入口，固定曲线不保留旧权限。
export function publicTraceLinks({
  tab, config, sources, selectedSourceId, globalTargets, chinaCells, pins, cache,
}: PublicTraceInputs) {
  const links = new Map<string, PublicTraceLink>();
  if (config.enabled !== true || config.show_network_tab !== true) return links;
  if (tab === 'global' && config.show_global_traces === true && config.show_mesh_in_public === true) {
    const source = sources.find(s => s.source_public_id === selectedSourceId);
    if (!selectedSourceId || source?.allow_global_net !== true || source.has_global_net === false) return links;
    for (const target of globalTargets) {
      const { public_target_id, peer_public_id, trace_targets, trace_enabled, family } = target;
      if (!public_target_id || !publicTarget.test(public_target_id) || target.route_mode === 'relay') continue;
      if (peer_public_id) {
        if (!publicPeer.test(peer_public_id) || peer_public_id === selectedSourceId) continue;
        for (const stack of ['ipv4', 'ipv6'] as const) {
          const reference = trace_targets?.[stack];
          if (typeof reference !== 'string' || !publicTarget.test(reference)) continue;
          links.set(publicRouteKey(selectedSourceId, peer_public_id, stack), {
            publicSourceId: selectedSourceId, publicPeerId: peer_public_id, publicTargetId: reference, family: stack,
            sourceName: source.source_alias || '观测源', targetName: target.target_name || '目标节点',
          });
        }
        continue;
      }
      // 老版投影仅能按当前任务打开历史，不据此推断对端有记录。
      if (trace_enabled !== true ||
        (family !== 'ipv4' && family !== 'ipv6')) continue;
      links.set(makePublicPinKey(selectedSourceId, buildPublicGlobalTargetKey(target)), {
        publicSourceId: selectedSourceId, publicTargetId: public_target_id, family,
        sourceName: source.source_alias || '观测源', targetName: target.target_name || '目标节点',
      });
    }
  }
  if (tab === 'china' && config.show_china_traces === true) {
    const pinned = new Set(pins.map(p => makePublicPinKey(p.source_public_id, p.key)));
    const pinnedSources = new Set(pins.map(p => p.source_public_id));
    for (const source of sources) {
      const id = source.source_public_id;
      if (!id || source.allow_china_isp !== true || source.has_china_isp === false) continue;
      let cells = chinaCells;
      if (id !== selectedSourceId) {
        if (!pinnedSources.has(id)) continue;
        const snapshot = cache[id];
        if (snapshot?.source_public_id !== id || snapshot.allow_china_isp !== true || snapshot.has_china_isp === false) continue;
        cells = publicChinaTargets(snapshot.china_isp);
      }
      for (const cell of cells) {
        const key = makePublicPinKey(id, cell.key);
        if (!cell.trace_enabled || !publicPeer.test(id) || !publicTarget.test(cell.public_target_id) ||
            (id !== selectedSourceId && !pinned.has(key))) continue;
        links.set(key, {
          publicSourceId: id, publicTargetId: cell.public_target_id, family: cell.family,
          sourceName: source.source_alias || '观测源', targetName: cell.city + cell.isp,
          china: {
            sourceHostId: id, sourceHostName: source.source_alias || '观测源', lineKey: key,
            iata: cell.iata, isp: cell.isp, cityLabel: cell.city, family: cell.family, protocol: cell.protocol,
          },
        });
      }
    }
  }
  return links;
}
