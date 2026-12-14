import type { ChinaReturnRouteItem, ChinaReturnSource } from '../components/ChinaReturnGlobe';

export interface ChinaRouteRecord extends ChinaReturnRouteItem {
  key: string;
  protocol: string;
}

export interface ChinaSourceRoutes {
  source: ChinaReturnSource;
  routes: ChinaRouteRecord[];
  awaitingTrace?: boolean;
}

export interface ChinaChartRoute {
  key: string;
  sourceHostId?: string;
  sourceAccentColor?: string;
  onOpenRouteTrace?: () => void;
  onRemove?: () => void;
  hidden?: boolean;
}

/** Retain only sources represented by a chart. A late response for a different source cannot replace its geometry. */
export function chinaRouteSelection(
  lines: readonly ChinaChartRoute[], current: ChinaSourceRoutes | undefined, previous: ReadonlyMap<string, ChinaSourceRoutes>,
) {
  const catalogs = new Map<string, ChinaSourceRoutes>();
  const retainedKeys = new Set(lines.map(line => line.key));
  const selected = new Map(lines.filter(line => !line.hidden).map(line => [line.key, line]));
  for (const id of new Set(lines.map(line => line.sourceHostId))) {
    if (!id) continue;
    const saved = previous.get(id);
    if (id === current?.source.id && current.routes.length) {
      const liveKeys = new Set(current.routes.map(r => r.key));
      const missing = saved?.routes.filter(r => retainedKeys.has(r.key) && !liveKeys.has(r.key)) ?? [];
      // On return to a pinned source its target list may arrive before its trace response.
      const known = current.awaitingTrace && saved ? new Map(saved.routes.map(r => [r.key, r])) : undefined;
      const records = known ? current.routes.map(r => known.get(r.key) ?? r) : current.routes;
      catalogs.set(id, { source: current.source, routes: missing.length ? [...records, ...missing] : records });
    } else if (saved) {
      catalogs.set(id, saved);
    }
  }
  const routes: ChinaReturnRouteItem[] = [];
  for (const { source, routes: records } of catalogs.values()) {
    if (!Number.isFinite(source.lat) || !Number.isFinite(source.lon) || !(source.lat || source.lon)) continue;
    const focused = records.filter(r => selected.has(r.key));
    const variants = new Set(focused.map(r => `${r.family}|${r.protocol}`));
    for (const record of records) {
      if (!variants.has(`${record.family}|${record.protocol}`)) continue;
      const line = selected.get(record.key);
      routes.push({
        ...record,
        origin: source,
        active: Boolean(line),
        sourceColor: line?.sourceAccentColor,
        onOpenTrace: line?.onOpenRouteTrace,
        onToggleSelect: line?.onRemove,
      });
    }
  }
  return { catalogs, routes: lines.length ? routes : null };
}
