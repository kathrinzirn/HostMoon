import { ViewportGlobeFrame } from './ViewportGlobeFrame';
import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { Maximize2, X } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { StatusPill } from './ui/GlassSurface';
import { ChartFullscreenModal } from './ChartFullscreenModal';
import { Globe3DCanvas, type GlobeArcItem, type GlobeNodeItem } from './Globe3DCanvas';
import { escapeHtml, fmtMs } from '../api';
import { computeInitialGlobeCamera, type GlobeRegionKey } from '../utils/globeMath';
import {
  type RelayRouteRuleItem,
  formatEffectiveSegmentFamily,
  getRuleSegmentFamily,
  getRuleSegmentEffectiveFamily,
  canonicalPairKey,
  buildLockedSubSegmentMap,
} from '../utils/relayRoutes';

// 当同城既有当前视角源节点又有其他对端节点时，给对端聚簇施加极小右下错位偏移以防覆盖 SRC 标记
const CO_LOCATED_SOURCE_OFFSET: Record<GlobeRegionKey, { dLon: number; dLat: number }> = {
  GLOBAL: { dLon: 1.8, dLat: -1.1 },
  NA: { dLon: 0.65, dLat: -0.4 },
  EU: { dLon: 0.55, dLat: -0.35 },
  APAC: { dLon: 0.9, dLat: -0.55 },
  SA: { dLon: 0.8, dLat: -0.5 },
  AF: { dLon: 0.8, dLat: -0.5 },
};

interface CityCluster {
  key: string;
  label: string;
  iata: string;
  hosts: RelayMapHost[];
  lon: number;
  lat: number;
  displayCoord: [number, number];
  coLocatedWithSource: boolean;
}

interface ClusterPickerItem {
  host: RelayMapHost;
  role: 'relay_hub' | 'relayed' | 'sub_locked' | 'direct';
  relayName?: string;
  directMs?: number;
  relayMs?: number;
  lossPct?: number;
}

interface ClusterPickerState {
  title: string;
  coLocatedWithSource: boolean;
  items: ClusterPickerItem[];
}

interface RelayPathPayload {
  kind: 'relayed' | 'direct' | 'sub_locked' | 'cluster' | 'relay_node';
  hostAId?: string;
  hostBId?: string;
  clusterState?: ClusterPickerState;
}

function stripFlagEmoji(name: string): string {
  return (name || '').replace(/[\u{1F1E6}-\u{1F1FF}]/gu, '').trim();
}

function compactShortName(name: string, maxLen = 8): string {
  const clean = stripFlagEmoji(name);
  if (clean.length <= maxLen) return clean;
  return `${clean.slice(0, maxLen)}…`;
}

export interface RelayMapHost {
  id: string;
  name: string;
  iata?: string;
  region?: string;
  lat: number;
  lon: number;
  online: boolean;
  relayCapable: boolean;
}

interface RelayTopologyMapProps {
  sourceHost?: RelayMapHost;
  hosts: RelayMapHost[];
  rules: RelayRouteRuleItem[];
  directLatencyByHostId?: Record<string, { meanMs: number; lossPct: number }>;
  measuredLatencyByPair?: Record<string, { directMs?: number; relayMs?: number }>;
  focusRegion?: 'GLOBAL' | 'NA' | 'EU' | 'APAC';
  selectedPairKey?: string;
  onSelectPath: (hostAId: string, hostBId: string) => void;
}

interface RelayTopologyCanvasProps {
  sourceHost?: RelayMapHost;
  hosts: RelayMapHost[];
  rules: RelayRouteRuleItem[];
  directLatencyByHostId: Record<string, { meanMs: number; lossPct: number }>;
  measuredLatencyByPair: Record<string, { directMs?: number; relayMs?: number }>;
  focusRegion: 'GLOBAL' | 'NA' | 'EU' | 'APAC';
  selectedPairKey?: string;
  height: number | string;
  light: boolean;
  onSelectPath: (hostAId: string, hostBId: string) => void;
  extraTopRight?: React.ReactNode;
  fullBleed?: boolean;
  paused?: boolean;
}

const RelayTopologyCanvas: React.FC<RelayTopologyCanvasProps> = ({
  sourceHost,
  hosts,
  rules,
  directLatencyByHostId,
  measuredLatencyByPair,
  focusRegion,
  selectedPairKey,
  height,
  light,
  onSelectPath,
  extraTopRight,
  fullBleed = false,
  paused = false,
}) => {
  const [pickedCluster, setPickedCluster] = useState<ClusterPickerState | null>(null);

  useEffect(() => {
    setPickedCluster(null);
  }, [focusRegion, sourceHost?.id]);

  // 同城/极近坐标聚簇聚合（如北京 6 台、东京 3 台、新加坡 2 台等聚合为单个带计数的城市标记）
  const { srcCoord, cityClusters, coordMap } = useMemo(() => {
    const valid = hosts.filter((h) => h.lat !== 0 || h.lon !== 0);
    const sCoord: [number, number] | undefined =
      sourceHost && (sourceHost.lat !== 0 || sourceHost.lon !== 0)
        ? [sourceHost.lon, sourceHost.lat]
        : undefined;
    const peers = valid.filter((h) => h.id !== sourceHost?.id);

    interface RawGroup {
      hosts: RelayMapHost[];
      iatas: Set<string>;
      sumLon: number;
      sumLat: number;
    }

    const groups: RawGroup[] = [];
    for (const h of peers) {
      const iataUpper = (h.iata || '').trim().toUpperCase();
      let matched = iataUpper ? groups.find((g) => g.iatas.has(iataUpper)) : undefined;
      if (!matched) {
        matched = groups.find((g) => {
          const avgLat = g.sumLat / g.hosts.length;
          const avgLon = g.sumLon / g.hosts.length;
          return Math.abs(h.lat - avgLat) < 0.75 && Math.abs(h.lon - avgLon) < 0.95;
        });
      }
      if (matched) {
        matched.hosts.push(h);
        if (iataUpper) matched.iatas.add(iataUpper);
        matched.sumLon += h.lon;
        matched.sumLat += h.lat;
      } else {
        groups.push({
          hosts: [h],
          iatas: new Set(iataUpper ? [iataUpper] : []),
          sumLon: h.lon,
          sumLat: h.lat,
        });
      }
    }

    const merged: RawGroup[] = [];
    for (const g of groups) {
      const gLat = g.sumLat / g.hosts.length;
      const gLon = g.sumLon / g.hosts.length;
      const near = merged.find((m) => {
        const mLat = m.sumLat / m.hosts.length;
        const mLon = m.sumLon / m.hosts.length;
        return Math.abs(gLat - mLat) < 0.75 && Math.abs(gLon - mLon) < 0.95;
      });
      if (near) {
        near.hosts.push(...g.hosts);
        g.iatas.forEach((code) => near.iatas.add(code));
        near.sumLon += g.sumLon;
        near.sumLat += g.sumLat;
      } else {
        merged.push(g);
      }
    }

    const offsetCfg = CO_LOCATED_SOURCE_OFFSET[focusRegion] || CO_LOCATED_SOURCE_OFFSET.GLOBAL;
    const outCoords = new Map<string, [number, number]>();
    if (sourceHost && sCoord) {
      outCoords.set(sourceHost.id, sCoord);
    }

    const clusters: CityCluster[] = merged.map((g, idx) => {
      const avgLon = g.sumLon / g.hosts.length;
      const avgLat = g.sumLat / g.hosts.length;
      const iataCounts = new Map<string, number>();
      for (const h of g.hosts) {
        const code = (h.iata || '').trim().toUpperCase();
        if (code) iataCounts.set(code, (iataCounts.get(code) || 0) + 1);
      }
      let primaryIata = '';
      let bestCnt = 0;
      for (const [code, cnt] of iataCounts.entries()) {
        if (cnt > bestCnt) {
          primaryIata = code;
          bestCnt = cnt;
        }
      }
      const label = primaryIata || compactShortName(g.hosts[0]?.name || `C${idx + 1}`);
      const coLocated = Boolean(
        sCoord && Math.abs(avgLat - sCoord[1]) < 0.75 && Math.abs(avgLon - sCoord[0]) < 0.95
      );
      const displayCoord: [number, number] = coLocated
        ? [avgLon + offsetCfg.dLon, avgLat + offsetCfg.dLat]
        : [avgLon, avgLat];

      for (const h of g.hosts) {
        outCoords.set(h.id, displayCoord);
      }

      return {
        key: primaryIata ? `city:${primaryIata}:${idx}` : `coord:${avgLat.toFixed(2)},${avgLon.toFixed(2)}:${idx}`,
        label,
        iata: primaryIata,
        hosts: g.hosts,
        lon: avgLon,
        lat: avgLat,
        displayCoord,
        coLocatedWithSource: coLocated,
      };
    });

    return { srcCoord: sCoord, cityClusters: clusters, coordMap: outCoords };
  }, [hosts, sourceHost, focusRegion]);

  const ruleByPair = useMemo(() => {
    const m = new Map<string, RelayRouteRuleItem>();
    for (const r of rules) {
      if (r.enabled) {
        m.set(canonicalPairKey(r.host_a_id, r.host_b_id), r);
      }
    }
    return m;
  }, [rules]);

  const { arcs, nodes, cameraTarget, resetKey } = useMemo(() => {
    const hostMap = new Map(hosts.map((h) => [h.id, h]));
    const subSegMap = buildLockedSubSegmentMap(rules);
    const activeRelayHostIds = new Set<string>();
    const relayedTargetIds = new Set<string>();

    const nextArcs: GlobeArcItem[] = [];
    const nextNodes: GlobeNodeItem[] = [];
    const segSlotCount = new Map<string, number>();

    const nextLateral = (a: [number, number], b: [number, number]): number => {
      const k1 = `${a[0].toFixed(1)},${a[1].toFixed(1)}`;
      const k2 = `${b[0].toFixed(1)},${b[1].toFixed(1)}`;
      const key = k1 < k2 ? `${k1}|${k2}` : `${k2}|${k1}`;
      const idx = segSlotCount.get(key) || 0;
      segSlotCount.set(key, idx + 1);
      if (idx === 0) return 0;
      const sign = idx % 2 === 1 ? 1 : -1;
      const mag = Math.ceil(idx / 2) * 0.45;
      return sign * Math.min(1.6, mag);
    };

    const buildClusterPickerState = (cluster: CityCluster): ClusterPickerState => {
      const items: ClusterPickerItem[] = cluster.hosts.map((peer) => {
        const pKey = sourceHost ? canonicalPairKey(sourceHost.id, peer.id) : '';
        const rule = pKey ? ruleByPair.get(pKey) : undefined;
        const parentRule = pKey ? subSegMap.get(pKey) : undefined;
        const measured = pKey ? measuredLatencyByPair[pKey] : undefined;
        const latInfo = directLatencyByHostId[peer.id];
        const directMs = measured?.directMs || rule?.direct_ms || latInfo?.meanMs || 0;
        const relayMs = measured?.relayMs || rule?.relay_ms || 0;
        const role: ClusterPickerItem['role'] = activeRelayHostIds.has(peer.id)
          ? 'relay_hub'
          : rule
            ? 'relayed'
            : parentRule
              ? 'sub_locked'
              : 'direct';
        return {
          host: peer,
          role,
          relayName: rule?.relay_name || (rule?.relay_host_id ? hostMap.get(rule.relay_host_id)?.name : undefined),
          directMs: directMs || undefined,
          relayMs: relayMs || undefined,
          lossPct: latInfo?.lossPct,
        };
      });
      const roleOrder: Record<ClusterPickerItem['role'], number> = {
        relayed: 0,
        relay_hub: 1,
        sub_locked: 2,
        direct: 3,
      };
      items.sort((a, b) => {
        if (roleOrder[a.role] !== roleOrder[b.role]) return roleOrder[a.role] - roleOrder[b.role];
        if (a.host.online !== b.host.online) return a.host.online ? -1 : 1;
        return a.host.name.localeCompare(b.host.name, 'zh-CN');
      });
      return {
        title: `${cluster.label} · ${cluster.hosts.length} 个节点`,
        coLocatedWithSource: cluster.coLocatedWithSource,
        items,
      };
    };

    const formatClusterTooltip = (title: string, cs: ClusterPickerState): string => {
      const rows = cs.items.slice(0, 6).map((it) => {
        const tag =
          it.role === 'relay_hub'
            ? `<span style="color:#f59e0b">中继枢纽</span>`
            : it.role === 'relayed'
              ? `<span style="color:#f59e0b">${it.relayMs ? escapeHtml(fmtMs(it.relayMs)) : '已中继'}</span>`
              : it.directMs
                ? `<span style="color:${light ? '#0284c7' : '#38bdf8'}">${escapeHtml(fmtMs(it.directMs))}</span>`
                : `<span style="opacity:.6">直连</span>`;
        return `<div style="display:flex;justify-content:space-between;gap:10px;font-size:11px;margin-top:2px">
          <span>${escapeHtml(it.host.name)}</span>
          <b style="font-family:monospace">${tag}</b>
        </div>`;
      });
      const more =
        cs.items.length > 6
          ? `<div style="opacity:.65;font-size:10px;margin-top:2px">另有 ${cs.items.length - 6} 个节点...</div>`
          : '';
      return `<div style="font-weight:600;margin-bottom:3px">${escapeHtml(title)}</div>${rows.join('')}${more}<div style="color:${light ? '#0284c7' : '#38bdf8'};font-size:10px;margin-top:4px">点击展开城市节点列表</div>`;
    };

    const goldColor = light ? '#d97706' : '#f59e0b';
    const blueColor = light ? '#0284c7' : '#38bdf8';
    const hintBlue = light ? '#0284c7' : '#38bdf8';

    // 第一遍：金色双段中继 3D 大圆弧
    if (sourceHost && srcCoord) {
      for (const cluster of cityClusters) {
        for (const peer of cluster.hosts) {
          const peerCoord = coordMap.get(peer.id);
          if (!peerCoord) continue;
          const pKey = canonicalPairKey(sourceHost.id, peer.id);
          const rule = ruleByPair.get(pKey);
          if (!rule) continue;
          const relayHost = hostMap.get(rule.relay_host_id);
          const relayCoord = coordMap.get(rule.relay_host_id);
          if (!relayHost || !relayCoord) continue;

          activeRelayHostIds.add(relayHost.id);
          relayedTargetIds.add(peer.id);
          const isSel = selectedPairKey === pKey;
          const latInfo = directLatencyByHostId[peer.id];
          const measured = measuredLatencyByPair[pKey];
          const directMs = measured?.directMs || rule.direct_ms || latInfo?.meanMs || 0;
          const relayMs = measured?.relayMs || rule.relay_ms || 0;
          const seg1Label = formatEffectiveSegmentFamily(
            getRuleSegmentFamily(rule, sourceHost.id),
            getRuleSegmentEffectiveFamily(rule, sourceHost.id)
          );
          const seg2Label = formatEffectiveSegmentFamily(
            getRuleSegmentFamily(rule, peer.id),
            getRuleSegmentEffectiveFamily(rule, peer.id)
          );
          const latLine =
            directMs || relayMs
              ? `<div style="font-size:11px;font-family:monospace;margin-top:3px">中继 <b style="color:${goldColor}">${relayMs ? escapeHtml(fmtMs(relayMs)) : '—'}</b> · 直连 ${directMs ? escapeHtml(fmtMs(directMs)) : '—'}</div>`
              : '';
          const tip = (segTag: string) =>
            `<div style="font-weight:600;color:${goldColor}">中继路径（第 ${segTag} 段）</div>
             <div style="font-size:11px;margin-top:2px">${escapeHtml(sourceHost.name)} → <b>${escapeHtml(relayHost.name)}</b> → ${escapeHtml(peer.name)}</div>
             <div style="font-size:10.5px;opacity:.75;margin-top:2px">段1: ${escapeHtml(seg1Label)} · 段2: ${escapeHtml(seg2Label)}</div>
             ${latLine}
             <div style="color:${hintBlue};font-size:10px;margin-top:4px">点击编辑该路径中继规则</div>`;

          const payload: RelayPathPayload = { kind: 'relayed', hostAId: sourceHost.id, hostBId: peer.id };

          nextArcs.push({
            id: `relay:${pKey}:1`,
            from: { lon: srcCoord[0], lat: srcCoord[1] },
            to: { lon: relayCoord[0], lat: relayCoord[1] },
            color: goldColor,
            width: isSel ? 3.8 : 2.9,
            opacity: selectedPairKey && !isSel ? 0.3 : 0.96,
            lateralOffset: nextLateral(srcCoord, relayCoord),
            highlighted: isSel,
            animated: true,
            tooltipHtml: tip('1/2'),
            data: payload,
          });
          nextArcs.push({
            id: `relay:${pKey}:2`,
            from: { lon: relayCoord[0], lat: relayCoord[1] },
            to: { lon: peerCoord[0], lat: peerCoord[1] },
            color: goldColor,
            width: isSel ? 3.8 : 2.9,
            opacity: selectedPairKey && !isSel ? 0.3 : 0.96,
            lateralOffset: nextLateral(relayCoord, peerCoord),
            highlighted: isSel,
            animated: true,
            tooltipHtml: tip('2/2'),
            data: payload,
          });
        }
      }

      // 第二遍：蓝色直连大圆弧 & 灰色虚线子段锁定弧
      for (const cluster of cityClusters) {
        if (cluster.coLocatedWithSource) continue;
        const targetCoord = cluster.displayCoord;
        const directPeers: RelayMapHost[] = [];
        const subLockedPeers: Array<{ peer: RelayMapHost; parentRule: RelayRouteRuleItem }> = [];

        for (const peer of cluster.hosts) {
          if (relayedTargetIds.has(peer.id)) continue;
          const pKey = canonicalPairKey(sourceHost.id, peer.id);
          const parentRule = subSegMap.get(pKey);
          if (parentRule) {
            const parentInvolvesSource =
              parentRule.host_a_id === sourceHost.id || parentRule.host_b_id === sourceHost.id;
            if (parentInvolvesSource && parentRule.relay_host_id === peer.id) {
              continue;
            }
            subLockedPeers.push({ peer, parentRule });
          } else {
            directPeers.push(peer);
          }
        }

        if (directPeers.length === 1) {
          const peer = directPeers[0];
          const pKey = canonicalPairKey(sourceHost.id, peer.id);
          const isSel = selectedPairKey === pKey;
          const latInfo = directLatencyByHostId[peer.id];
          const measured = measuredLatencyByPair[pKey];
          const directMs = measured?.directMs || latInfo?.meanMs || 0;
          const tip = `<div style="font-weight:600">直连路径</div>
            <div style="font-size:11px;margin-top:2px">${escapeHtml(sourceHost.name)} ↔ ${escapeHtml(peer.name)}</div>
            ${directMs ? `<div style="font-size:11px;font-family:monospace;margin-top:2px">延迟 <b style="color:${blueColor}">${escapeHtml(fmtMs(directMs))}</b>${latInfo?.lossPct !== undefined ? ` · PLR ${latInfo.lossPct.toFixed(1)}%` : ''}</div>` : ''}
            <div style="color:${hintBlue};font-size:10px;margin-top:4px">点击配置中继或查看对比</div>`;
          nextArcs.push({
            id: `direct:${pKey}`,
            from: { lon: srcCoord[0], lat: srcCoord[1] },
            to: { lon: targetCoord[0], lat: targetCoord[1] },
            color: blueColor,
            width: isSel ? 3.4 : 2.0,
            opacity: selectedPairKey && !isSel ? 0.22 : light ? 0.78 : 0.7,
            highlighted: isSel,
            animated: true,
            tooltipHtml: tip,
            data: { kind: 'direct', hostAId: sourceHost.id, hostBId: peer.id } as RelayPathPayload,
          });
        } else if (directPeers.length >= 2) {
          const hasSelected = directPeers.some(
            (peer) => selectedPairKey === canonicalPairKey(sourceHost.id, peer.id)
          );
          const cs = buildClusterPickerState(cluster);
          nextArcs.push({
            id: `direct-cluster:${cluster.key}`,
            from: { lon: srcCoord[0], lat: srcCoord[1] },
            to: { lon: targetCoord[0], lat: targetCoord[1] },
            color: blueColor,
            width: hasSelected ? 3.4 : 2.2,
            opacity: selectedPairKey && !hasSelected ? 0.22 : light ? 0.8 : 0.72,
            highlighted: hasSelected,
            animated: true,
            tooltipHtml: formatClusterTooltip(`${cluster.label} (${cluster.hosts.length} 个节点)`, cs),
            data: { kind: 'cluster', clusterState: cs } as RelayPathPayload,
          });
        }

        if (directPeers.length === 0 && subLockedPeers.length > 0) {
          const first = subLockedPeers[0];
          const pKey = canonicalPairKey(sourceHost.id, first.peer.id);
          const isSel = selectedPairKey === pKey;
          const isMultiCity = cluster.hosts.length >= 2;
          const cs = isMultiCity ? buildClusterPickerState(cluster) : undefined;
          nextArcs.push({
            id: `sublock:${cluster.key}`,
            from: { lon: srcCoord[0], lat: srcCoord[1] },
            to: { lon: targetCoord[0], lat: targetCoord[1] },
            color: light ? '#64748b' : '#94a3b8',
            width: isSel ? 2.6 : 1.6,
            opacity: 0.55,
            dashed: true,
            animated: false,
            tooltipHtml: cs
              ? formatClusterTooltip(`${cluster.label} (${cluster.hosts.length} 个节点)`, cs)
              : `<div style="font-weight:600">已作为中继子段使用</div><div style="font-size:11px;margin-top:2px">${escapeHtml(sourceHost.name)} ↔ ${escapeHtml(first.peer.name)}</div>`,
            data: (cs
              ? { kind: 'cluster', clusterState: cs }
              : { kind: 'sub_locked', hostAId: sourceHost.id, hostBId: first.peer.id }) as RelayPathPayload,
          });
        }
      }
    }

    // 第三遍：节点标记（SRC + 中继枢纽菱形 + 普通/聚簇节点）
    for (const cluster of cityClusters) {
      const c = cluster.displayCoord;
      const count = cluster.hosts.length;
      const hasHub = cluster.hosts.some((h) => activeRelayHostIds.has(h.id));
      const hasRelayed = cluster.hosts.some((h) => relayedTargetIds.has(h.id));
      const hasOnline = cluster.hosts.some((h) => h.online);
      const hasSel = Boolean(
        sourceHost &&
          selectedPairKey &&
          cluster.hosts.some((h) => canonicalPairKey(sourceHost.id, h.id) === selectedPairKey)
      );

      if (count === 1) {
        const peer = cluster.hosts[0];
        const pKey = sourceHost ? canonicalPairKey(sourceHost.id, peer.id) : '';
        const isSel = selectedPairKey === pKey;

        if (hasHub) {
          nextNodes.push({
            id: `hub:${peer.id}`,
            lon: c[0],
            lat: c[1],
            label: `中继 · ${cluster.label}`,
            color: goldColor,
            size: isSel ? 7.8 : 6.6,
            shape: 'diamond',
            highlighted: isSel,
            priority: 60,
            tooltipHtml: `<div style="font-weight:600;color:${goldColor}">活跃中继枢纽</div><div style="font-size:11.5px;margin-top:2px">${escapeHtml(peer.name)}</div>`,
            data: { kind: 'relay_node', hostAId: sourceHost?.id, hostBId: peer.id } as RelayPathPayload,
          });
        } else {
          const nodeRule = ruleByPair.get(pKey);
          const nodeMeasured = measuredLatencyByPair[pKey];
          const nodeLat = directLatencyByHostId[peer.id];
          const dMs = nodeMeasured?.directMs || nodeRule?.direct_ms || nodeLat?.meanMs || 0;
          const rMs = nodeMeasured?.relayMs || nodeRule?.relay_ms || 0;
          nextNodes.push({
            id: `peer:${peer.id}`,
            lon: c[0],
            lat: c[1],
            label: hasRelayed ? `${cluster.label} [中继]` : cluster.label,
            labelPosition: cluster.coLocatedWithSource ? 'bottom' : undefined,
            color: !peer.online ? '#64748b' : hasRelayed ? goldColor : blueColor,
            size: isSel ? 6.5 : hasRelayed ? 5.6 : 4.8,
            highlighted: isSel || hasRelayed,
            priority: (isSel ? 45 : 0) + (hasRelayed ? 20 : 0),
            tooltipHtml: `<div style="font-weight:600">${escapeHtml(peer.name)}</div>
              <div style="font-size:11px;font-family:monospace;margin-top:2px">${
                hasRelayed
                  ? `已中继 ${rMs ? escapeHtml(fmtMs(rMs)) : ''} ${dMs ? `(直连 ${escapeHtml(fmtMs(dMs))})` : ''}`
                  : dMs
                    ? `直连 ${escapeHtml(fmtMs(dMs))}`
                    : peer.online
                      ? '在线'
                      : '离线'
              }</div>
              ${sourceHost ? `<div style="color:${hintBlue};font-size:10px;margin-top:4px">点击配置中继规则</div>` : ''}`,
            data: sourceHost
              ? ({ kind: hasRelayed ? 'relayed' : 'direct', hostAId: sourceHost.id, hostBId: peer.id } as RelayPathPayload)
              : undefined,
          });
        }
      } else {
        const cs = buildClusterPickerState(cluster);
        const clusterPayload: RelayPathPayload = { kind: 'cluster', clusterState: cs };
        nextNodes.push({
          id: `cluster:${cluster.key}`,
          lon: c[0],
          lat: c[1],
          label: hasHub ? `中继 · ${cluster.label}` : cluster.label,
          labelPosition: cluster.coLocatedWithSource ? 'bottom' : undefined,
          color: hasHub ? goldColor : !hasOnline ? '#64748b' : hasRelayed ? goldColor : blueColor,
          size: hasHub ? (hasSel ? 8.2 : 7) : hasSel ? 7 : 5.8,
          shape: hasHub ? 'diamond' : 'circle',
          highlighted: hasSel || hasHub,
          priority: (hasHub ? 65 : 25) + (hasSel ? 30 : 0),
          tooltipHtml: formatClusterTooltip(`${cluster.label} · ${count} 个节点`, cs),
          data: clusterPayload,
        });
      }
    }

    if (sourceHost && srcCoord) {
      const code = (sourceHost.iata || '').trim().toUpperCase() || compactShortName(sourceHost.name, 8) || 'SRC';
      nextNodes.push({
        id: `src:${sourceHost.id}`,
        lon: srcCoord[0],
        lat: srcCoord[1],
        label: `SRC · ${code}`,
        labelPosition: 'top',
        color: light ? '#7c3aed' : '#a855f7',
        size: 6.6,
        pulse: true,
        highlighted: true,
        priority: 95,
        tooltipHtml: `<div style="font-weight:600;color:${light ? '#6d28d9' : '#c084fc'}">当前视角起点</div><div style="font-size:11.5px;margin-top:2px">${escapeHtml(sourceHost.name)}</div>`,
      });
    }

    const validPts = hosts
      .filter((h) => h.lat !== 0 || h.lon !== 0)
      .map((h) => ({ lon: h.lon, lat: h.lat }));
    const cam = computeInitialGlobeCamera(
      focusRegion,
      srcCoord ? { lon: srcCoord[0], lat: srcCoord[1] } : undefined,
      validPts
    );
    const rk = `${focusRegion}|${sourceHost?.id || ''}`;
    return { arcs: nextArcs, nodes: nextNodes, cameraTarget: cam, resetKey: rk };
  }, [hosts, rules, sourceHost, srcCoord, cityClusters, coordMap, ruleByPair, directLatencyByHostId, measuredLatencyByPair, selectedPairKey, focusRegion, light]);

  const handlePayload = useCallback(
    (payload?: RelayPathPayload) => {
      if (!payload) return;
      if (payload.kind === 'cluster' && payload.clusterState) {
        setPickedCluster(payload.clusterState);
        return;
      }
      setPickedCluster(null);
      if (!payload.hostAId || !payload.hostBId || payload.kind === 'relay_node') return;
      onSelectPath(payload.hostAId, payload.hostBId);
    },
    [onSelectPath]
  );

  const handleSelectNode = useCallback(
    (node: GlobeNodeItem) => handlePayload(node.data as RelayPathPayload | undefined),
    [handlePayload]
  );

  const handleSelectArc = useCallback(
    (arc: GlobeArcItem) => handlePayload(arc.data as RelayPathPayload | undefined),
    [handlePayload]
  );

  const clusterOverlay =
    pickedCluster && sourceHost ? (
      <div className="absolute bottom-2.5 right-2.5 z-20 w-[272px] max-w-[calc(100%-20px)] rounded-[20px] bg-[var(--hm-surface-elevated)] border border-[var(--hm-border-strong)] backdrop-blur-2xl shadow-[var(--hm-shadow-float)] hm-anim-dialog overflow-hidden text-xs">
        <div className="px-3.5 py-2.5 border-b border-[var(--hm-border)] flex items-center justify-between gap-2">
          <div className="min-w-0">
            <div className="font-semibold tracking-tight text-[var(--hm-text)] truncate">{pickedCluster.title}</div>
            {pickedCluster.coLocatedWithSource && (
              <div className="text-[10px] text-[var(--hm-muted)] mt-0.5">与当前起点位于同城</div>
            )}
          </div>
          <GlassButton
            size="sm"
            icon={<X />}
            onClick={() => setPickedCluster(null)}
            className="w-8 !px-0"
            aria-label="关闭城市节点列表"
          />
        </div>
        <div className="max-h-48 overflow-y-auto p-1.5 space-y-1">
          {pickedCluster.items.map((it) => {
            const isHub = it.role === 'relay_hub';
            return (
              <button
                key={it.host.id}
                type="button"
                disabled={isHub}
                onClick={() => {
                  setPickedCluster(null);
                  onSelectPath(sourceHost.id, it.host.id);
                }}
                className={`w-full text-left px-2.5 py-2 rounded-[12px] flex items-center justify-between gap-2 transition ${
                  isHub
                    ? 'cursor-default bg-hm-caution/10'
                    : 'hover:bg-hm-accent/10 text-[var(--hm-text)]'
                }`}
              >
                <span className="inline-flex items-center gap-1.5 min-w-0">
                  <span
                    className={`size-1.5 rounded-full shrink-0 ${
                      it.host.online ? 'bg-hm-positive' : 'bg-[#8E8E93]'
                    }`}
                  />
                  <span className="truncate font-medium">{it.host.name}</span>
                </span>
                <span className="inline-flex items-center gap-1.5 shrink-0 font-mono text-[10.5px] tabular-nums">
                  {it.role === 'relay_hub' ? (
                    <StatusPill tone="warn" className="!px-2 !py-0 !text-[10px]">
                      中继枢纽
                    </StatusPill>
                  ) : it.role === 'relayed' ? (
                    <StatusPill tone="warn" className="!px-2 !py-0 !text-[10px]">
                      {it.relayMs ? fmtMs(it.relayMs) : '已中继'}
                    </StatusPill>
                  ) : it.role === 'sub_locked' ? (
                    <span className="text-[var(--hm-muted)]">已纳入</span>
                  ) : (
                    <span className="text-hm-accent font-semibold">
                      {it.directMs ? fmtMs(it.directMs) : '配置'}
                    </span>
                  )}
                </span>
              </button>
            );
          })}
        </div>
      </div>
    ) : undefined;

  return (
    <Globe3DCanvas
      arcs={arcs}
      nodes={nodes}
      cameraTarget={focusRegion === 'GLOBAL' ? { ...cameraTarget, zoom: 1 } : cameraTarget}
      cameraResetKey={resetKey}
      height={height}
      light={light}
      interactive
      onSelectNode={handleSelectNode}
      onSelectArc={handleSelectArc}
      extraTopRight={extraTopRight}
      fullBleed={fullBleed}
      paused={paused}
      overlay={clusterOverlay}
    />
  );
};

export const RelayTopologyMap: React.FC<RelayTopologyMapProps> = ({
  sourceHost,
  hosts,
  rules,
  directLatencyByHostId = {},
  measuredLatencyByPair = {},
  focusRegion = 'GLOBAL',
  selectedPairKey,
  onSelectPath,
}) => {
  const [fsOpen, setFsOpen] = useState(false);

  const [light, setLight] = useState<boolean>(() =>
    typeof document !== 'undefined' && document.documentElement.classList.contains('light')
  );
  useEffect(() => {
    const obs = new MutationObserver(() => {
      setLight(document.documentElement.classList.contains('light'));
    });
    obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
    return () => obs.disconnect();
  }, []);

  const handleFullscreenSelect = useCallback(
    (a: string, b: string) => {
      setFsOpen(false);
      onSelectPath(a, b);
    },
    [onSelectPath]
  );

  return (
    <>
      <ViewportGlobeFrame className="hm-relay-globe-stage">
        <RelayTopologyCanvas
          sourceHost={sourceHost}
          hosts={hosts}
          rules={rules}
          directLatencyByHostId={directLatencyByHostId}
          measuredLatencyByPair={measuredLatencyByPair}
          focusRegion={focusRegion}
          selectedPairKey={selectedPairKey}
          height="100%"
          light={light}
          paused={fsOpen}
          onSelectPath={onSelectPath}
          extraTopRight={
            <GlassButton
              size="sm"
              icon={<Maximize2 />}
              onClick={() => setFsOpen(true)}
              className="w-8 !px-0"
              title="全屏查看 3D 中继地球"
              aria-label="全屏查看 3D 中继拓扑地球"
            />
          }
        />
      </ViewportGlobeFrame>

      <ChartFullscreenModal
        open={fsOpen}
        onClose={() => setFsOpen(false)}
        title="全局路径中继 3D 地球拓扑"
      >
        <div className="flex-1 min-h-0 w-full flex flex-col">
          <RelayTopologyCanvas
            sourceHost={sourceHost}
            hosts={hosts}
            rules={rules}
            directLatencyByHostId={directLatencyByHostId}
            measuredLatencyByPair={measuredLatencyByPair}
            focusRegion={focusRegion}
            selectedPairKey={selectedPairKey}
            height="100%"
            light={light}
            onSelectPath={handleFullscreenSelect}
            fullBleed
          />
        </div>
      </ChartFullscreenModal>
    </>
  );
};
