import { useLayoutEffect, useMemo, useRef } from 'react';
import { chinaRouteSelection, type ChinaChartRoute, type ChinaSourceRoutes } from '../utils/chinaRouteSelection';

/** Keep route snapshots for pinned chart sources while another source is loading or selected. */
export function useChinaRouteSelection(lines: readonly ChinaChartRoute[], current: ChinaSourceRoutes | undefined) {
  const saved = useRef(new Map<string, ChinaSourceRoutes>());
  const selection = useMemo(() => chinaRouteSelection(lines, current, saved.current), [lines, current]);
  useLayoutEffect(() => { saved.current = selection.catalogs; }, [selection]);
  return selection.routes;
}
