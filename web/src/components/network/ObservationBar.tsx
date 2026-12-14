import { useMemo } from 'react';
import { ArrowRight, ArrowRightLeft, Route } from 'lucide-react';
import { fmtLatency } from '../../api';
import { groupNodesByContinent, hasGlobeCoordinates } from '../../utils/continents';
import { stripIPFamilyLabel } from '../../utils/globeDedupe';
import { compareHealthState, effectiveAlertState, healthStateMeta, isAlertState, type LinkHealthInfo } from '../../utils/linkHealth';
import { formatFamilyLabel } from '../../utils/networkLabels';
import type { GlobalTraceFamily } from '../../utils/networkGlobalTrace';
import { recordedFamilies, type ObservationLine, type TraceFamilyIndex } from '../../utils/networkObservation';
import { SelectDropdown } from '../SelectDropdown';
import type { WorldGeoSourcePickerConfig } from '../WorldGeoMap';

interface Target extends ObservationLine {
  p50_ms?: number;
  mean_ms?: number;
  status?: string;
  loss_pct?: number;
  city?: string;
  lat?: number;
  lon?: number;
  health?: LinkHealthInfo;
}

interface Props {
  picker: WorldGeoSourcePickerConfig;
  targets: ReadonlyMap<string, Target[]>;
  targetKey?: string;
  history?: TraceFamilyIndex;
  loading: boolean;
  failed: boolean;
  onPick: (key: string) => void;
  onTrace: (key: string, family: GlobalTraceFamily) => void;
  traceFamily?: GlobalTraceFamily;
  showingTrace: boolean;
}

function targetHint(lines: Target[], history: GlobalTraceFamily[]) {
  const parts: string[] = [];
  if (history.length) parts.push('MTR ' + history.map(f => f === 'ipv4' ? 'v4' : 'v6').join('/'));
  for (const family of ['ipv4', 'ipv6']) {
    const stack = lines.filter(t => (t.family || 'ipv4') === family);
    if (!stack.length) continue;
    const line = stack.reduce((current, next) =>
      compareHealthState(effectiveAlertState(next.health), effectiveAlertState(current.health)) > 0 ? next : current);
    const state = effectiveAlertState(line.health);
    const latency = fmtLatency(line.p50_ms || line.mean_ms, line.loss_pct, line.status);
    const protocol = stack.length > 1 && line.protocol ? line.protocol.toUpperCase() + ' ' : '';
    parts.push(formatFamilyLabel(family) + ' ' + (isAlertState(state) ? protocol + healthStateMeta(state).shortLabel : latency));
  }
  if (!lines.some(hasGlobeCoordinates)) parts.push('无坐标');
  return parts.join(' · ');
}

function Endpoint({ source, name, placeholder }: { source?: boolean; name?: string; placeholder: string }) {
  const short = name?.split(/\s*>\s*/).at(-1);
  return (
    <span className="hm-endpoint-label">
      {name && <span className="hm-endpoint-role">{source ? '观测源' : '目标'}</span>}
      {name ? <>
        <span className="hm-endpoint-full truncate">{name}</span>
        <span className="hm-endpoint-short truncate">{short || name}</span>
      </> : <span className="truncate text-[var(--hm-muted)]">{placeholder}</span>}
    </span>
  );
}

export function ObservationBar({ picker, targets, targetKey, history, loading, failed, onPick, onTrace, traceFamily, showingTrace }: Props) {
  const { availableSources, activeSourceId, onSelectSource } = picker;
  const sources = useMemo(() => groupNodesByContinent(availableSources, s => s).flatMap(group =>
    group.items.map(s => {
      const alert = s.worst_state && (isAlertState(s.worst_state) || s.worst_state === 'recovering');
      return {
        value: s.id, label: s.name, group: group.label,
        sublabel: [s.iata, alert && healthStateMeta(s.worst_state).label,
          s.alert_count && s.alert_count > 0 ? s.alert_count + ' 条异常' : ''].filter(Boolean).join(' · '),
      };
    })), [availableSources]);
  const source = sources.find(s => s.value === activeSourceId);
  const choices = useMemo(() => Array.from(targets, ([value, lines]) => {
    const first = lines[0];
    const families = recordedFamilies(history, first.target_host_id);
    return {
      value, label: stripIPFamilyLabel(first.target_name || first.target_id), host: first.target_host_id,
      group: first.city || first.iata || '其他', sublabel: targetHint(lines, families), families,
    };
  }).sort((a, b) => a.group.localeCompare(b.group, 'zh-CN') || a.label.localeCompare(b.label, 'zh-CN')), [targets, history]);
  const target = choices.find(t => t.value === targetKey);
  const reverse = target?.host && sources.some(s => s.value === target.host) ? target.host : undefined;
  const recorded = choices.flatMap(t => t.families.map(family => ({
    value: JSON.stringify([t.value, family]), key: t.value, family, label: t.label, sublabel: formatFamilyLabel(family),
  })));
  const shortcut = target?.families.find(f => f === traceFamily) ?? target?.families[0];
  const placeholder = loading ? '加载中…' : failed ? '加载失败' : choices.length ? '选择目标' : '暂无目标';
  const srcTitle = source ? '切换观测源 · ' + source.label : '选择观测源';
  const dstTitle = target ? '切换观测目标 · ' + target.label : '选择观测目标';

  return (
    <div className="hm-observation-bar" role="group" aria-label="观测链路">
      <SelectDropdown searchable sheetTitle="选择观测源" aria-label={srcTitle} title={srcTitle}
        className="hm-endpoint" menuClassName="!min-w-[min(290px,calc(100vw-24px))]"
        triggerLabel={<Endpoint source name={source?.label} placeholder="选择观测源" />}
        value={activeSourceId || ''} disabled={!sources.length} options={sources} onChange={onSelectSource} />
      {reverse ? (
        <button type="button" className="hm-swap-endpoints" aria-label="对调观测源和目标"
          title="对调观测源和目标" onClick={() => onSelectSource(reverse)}>
          <ArrowRightLeft size={15} />
        </button>
      ) : <span className="hm-swap-endpoints" aria-hidden="true"><ArrowRight size={16} /></span>}
      <SelectDropdown searchable sheetTitle="选择观测目标" aria-label={dstTitle} title={dstTitle}
        className="hm-endpoint" menuClassName="!min-w-[min(314px,calc(100vw-24px))]"
        triggerLabel={<Endpoint name={target?.label} placeholder={placeholder} />}
        value={targetKey || ''} disabled={!choices.length || loading} options={choices} onChange={onPick} />
      {target && shortcut && !showingTrace ? (
        <button type="button" className="hm-trace-shortcut" onClick={() => onTrace(target.value, shortcut)}
          title={'查看双向路由历史 · ' + target.families.map(formatFamilyLabel).join(' / ')}
          aria-label="查看当前链路的 MTR 历史">
          <Route size={14} />MTR
        </button>
      ) : (!targetKey || shortcut) && recorded.length > 0 ? (
        <SelectDropdown title="有记录的双向路由" aria-label="按 MTR 历史选择链路" sheetTitle="有记录的双向路由"
          triggerLabel={<><Route size={14} />MTR</>} align="right"
          value={showingTrace && targetKey ? JSON.stringify([targetKey, traceFamily]) : ''} options={recorded}
          className="hm-trace-menu" menuClassName="!min-w-[min(270px,calc(100vw-24px))]"
          onChange={value => {
            const item = recorded.find(t => t.value === value);
            if (item) onTrace(item.key, item.family);
          }} />
      ) : null}
    </div>
  );
}
