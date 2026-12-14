import { useMemo, useState } from 'react';
import { X } from 'lucide-react';
import { escapeHtml } from '../../api';
import { computeFitGlobeCamera, greatCircleAngle } from '../../utils/globeMath';
import {
  globalTraceLocations,
  type GlobalTraceLink, type GlobalTraceNode, type GlobalTracePeer,
} from '../../utils/networkGlobalTrace';
import { Globe3DCanvas, type GlobeArcItem, type GlobeNodeItem } from '../Globe3DCanvas';
import { useIsDarkTheme } from '../ui/GlassPrimitives';

interface GlobalTraceGlobeProps {
  source?: GlobalTraceNode | null;
  peers: GlobalTracePeer[];
  selected: ReadonlyMap<string, GlobalTraceLink>;
  onSource: (id: string) => void;
  onToggle: (peer: GlobalTracePeer) => void;
  feedback: string;
  onDismiss: () => void;
  disabled: boolean;
}

function place(node: GlobalTraceNode) {
  return node.iata?.trim().toUpperCase() || (node.name || node.id).slice(0, 6);
}

function tip(name: string, info: string) {
  return `<div style="overflow-wrap:anywhere"><strong>${escapeHtml(name)}</strong><br/>${escapeHtml(info)}</div>`;
}

function hasCanvas() {
  try {
    return !!document.createElement('canvas').getContext('2d');
  } catch {
    return false;
  }
}

export default function GlobalTraceGlobe({ source, peers, selected, onSource, onToggle, feedback, onDismiss, disabled }: GlobalTraceGlobeProps) {
  const light = !useIsDarkTheme();
  const [supported] = useState(hasCanvas);
  const [cityId, setCityId] = useState('');
  const { origin, groups, missing } = useMemo(() => globalTraceLocations(source, peers), [source, peers]);
  const city = groups.find(group => group.id === cityId);
  const colors = light
    ? { source: '#7C3AED', available: '#207AC1', selected: '#007660', blocked: '#79879A' }
    : { source: '#BC9AFF', available: '#64BCFA', selected: '#F7C76B', blocked: '#859BB4' };

  const camera = useMemo(() => {
    const points = origin ? [origin, ...groups] : groups;
    if (!points.length) return { lon: 109, lat: 28, zoom: 0.95 };
    return computeFitGlobeCamera(points, { minZoom: 0.91, maxZoom: 1, maxLat: 65 });
  }, [groups, origin]);

  const { arcs, nodes } = useMemo(() => {
    const arcs: GlobeArcItem[] = [];
    const nodes: GlobeNodeItem[] = [];
    if (source && origin) {
      nodes.push({
        ...origin, id: 'source', label: place(source), labelTone: 'source',
        color: colors.source, size: 6, priority: 100, shape: 'diamond',
        tooltipHtml: tip(source.name || source.id, '当前中心节点'),
      });
    }
    for (const group of groups) {
      const count = group.peers.length;
      const first = group.peers[0].node;
      const active = group.peers.some(peer => selected.has(peer.key));
      const blocked = group.peers.every(peer => peer.candidate.reason);
      nodes.push({
        id: group.id, lon: group.lon, lat: group.lat,
        label: count > 1 ? `${place(first)} ×${count}` : place(first),
        color: blocked ? colors.blocked : active ? colors.selected : colors.available,
        // 让地名参与画布的防重叠布局。强制显示所有选中地名会遮挡密集城市的连线。
        priority: active ? 8 : 0, size: active ? 5 : 4,
        tooltipHtml: tip(count > 1 ? `${place(first)} · ${count} 个对端` : first.name || first.id,
          count > 1 ? '点击选择中心节点' : '点击切换中心节点'),
      });
      if (!source || !origin) continue;

      // 同城节点共用标记，沿大圆法向展开各条连线，使它们能被分别点击。
      const scale = Math.min(0.16, Math.max(0.02, greatCircleAngle(origin, group) * 0.1));
      const step = Math.min(0.085, 0.38 / Math.max(1, count - 1));
      group.peers.forEach(({ key, candidate, node }, index) => {
        const checked = selected.has(key);
        const unavailable = !!candidate.reason;
        arcs.push({
          id: key, from: origin, to: group,
          color: unavailable ? colors.blocked : checked ? colors.selected : colors.available,
          width: checked ? 2.8 : 1.65, opacity: unavailable ? 0.55 : checked ? 1 : 0.78,
          dashed: unavailable, highlighted: checked, animated: checked && !unavailable,
          lateralOffset: (index - (count - 1) / 2) * step / scale,
          tooltipHtml: tip(`${source.name || source.id} ↔ ${node.name || node.id}`,
            candidate.reason || candidate.warning || '点击连线添加或取消'),
        });
      });
    }
    return { arcs, nodes };
  }, [source, origin, groups, selected, colors.source, colors.selected, colors.available, colors.blocked]);

  const hint = !source ? '请在菜单中选择中心节点'
    : !origin ? '中心节点缺少坐标，可在菜单中选择链路'
    : missing ? `${missing} 条同位置或无坐标链路可从菜单选择`
    : !peers.length ? '当前筛选没有可绘制的链路' : '';

  function selectSource(id: string) {
    setCityId('');
    onSource(id);
  }

  return (
    <div role="group" aria-label="双向路由地球图" className="absolute inset-0 flex flex-col">
      {supported ? (
        <div className="relative flex-1 min-h-0">
          <Globe3DCanvas
            fullBleed light={light} height="100%" interactive showAutoRotateToggle={false}
            cameraTarget={camera} cameraResetKey={source?.id}
            arcs={arcs} nodes={nodes} onClickEmpty={() => setCityId('')}
            onSelectArc={disabled ? undefined : (arc) => {
              setCityId('');
              const peer = peers.find(p => p.key === arc.id);
              if (peer && (!peer.candidate.reason || selected.has(peer.key))) onToggle(peer);
            }}
            onSelectNode={(node) => {
              const group = groups.find(g => g.id === node.id);
              if (!group) return;
              if (group.peers.length === 1) selectSource(group.peers[0].node.id);
              else setCityId(group.id);
            }}
          />
          {city && (
            <div className="absolute z-20 bottom-2 right-2 w-64 max-w-[calc(100%-16px)] rounded-xl bg-[var(--hm-surface-solid)] border border-[var(--hm-border)] shadow-[var(--hm-shadow-float)] p-2">
              <div className="flex items-center justify-between pl-2 font-medium">
                选择中心节点
                <button type="button" aria-label="关闭同城节点" className="size-8 grid place-items-center" onClick={() => setCityId('')}>
                  <X className="size-4" />
                </button>
              </div>
              <div className="max-h-32 overflow-y-auto">
                {city.peers.map(({ node }) => (
                  <button key={node.id} type="button" onClick={() => selectSource(node.id)}
                    className="block truncate w-full px-2 py-2 rounded-lg text-left hover:bg-hm-accent/10">
                    {node.name || node.id}
                  </button>
                ))}
              </div>
            </div>
          )}
        </div>
      ) : (
        <p role="status" className="m-auto p-4 text-[var(--hm-muted)]">地球图不可用，请从菜单选择链路。</p>
      )}
      {supported && (
        <div className="flex flex-wrap items-center justify-center gap-x-3 gap-y-1 px-2 pb-3 pt-1 text-[11px] text-[var(--hm-muted)]">
          {arcs.length > 0 && (
            <>
              <span className="inline-flex items-center gap-1"><i className="w-4 border-t-2" style={{ borderColor: colors.available }} />未选</span>
              <span className="inline-flex items-center gap-1"><i className="w-4 border-t-[3px]" style={{ borderColor: colors.selected }} />已选</span>
              {arcs.some(arc => arc.dashed) && (
                <span className="inline-flex items-center gap-1"><i className="w-4 border-t-2 border-dashed" style={{ borderColor: colors.blocked }} />不可用</span>
              )}
            </>
          )}
          {hint && <span className="text-center">{hint}</span>}
        </div>
      )}
      {supported && arcs.length > 0 && (
        <div className="flex items-center justify-center gap-2 px-2 py-2 min-h-9 text-[11px] text-[var(--hm-muted)] border-t border-[var(--hm-border)]">
          <span role="status" className="truncate">{feedback || '点击连线添加或取消，点击节点切换中心'}</span>
          {feedback && <button type="button" aria-label="关闭提示" className="p-1 shrink-0" onClick={onDismiss}><X className="size-3" /></button>}
        </div>
      )}
    </div>
  );
}
