import { useContext, useLayoutEffect, type ReactNode } from 'react';
import { GlobeWindowButton } from './GlobeMainWindow';
import { GlobeViewContext } from './GlobalGlobeStage';
import { GLOBE_REGION_META_MAP } from '../utils/continents';
import type { GlobeRegionKey } from '../utils/globeMath';
import type { WorldGeoSourcePickerConfig } from './WorldGeoMap';
import { GlobalSourceDock } from './GroupedSourceDock';
import { SegmentedControl } from './SegmentedControl';
import { Network, Radio } from 'lucide-react';

interface GlobeToolbarProps {
  navigation: ReactNode;
  source: ReactNode;
  family?: ReactNode;
  selection?: ReactNode;
  options?: ReactNode;
}

export function GlobeToolbar({ navigation, source, family, selection, options }: GlobeToolbarProps) {
  return (
    <div className="hm-globe-toolbar @container/globe-tools min-w-0 space-y-1.5 text-xs">
      <div className="pointer-events-auto flex flex-wrap items-center gap-1.5 hm-globe-strip px-2.5 py-1.5">
        <div className="flex flex-wrap items-center gap-1.5 min-w-0 max-w-full">
          {family}
          <div className="hm-globe-navigation min-w-0 max-w-full">{navigation}</div>
          {selection}
        </div>
        <div className="hm-globe-control-actions flex flex-wrap items-center gap-1.5 min-w-0">
          {options}
          <GlobeWindowButton />
        </div>
      </div>
      {source}
    </div>
  );
}

export function GlobalMapToolbar({ region, onRegionChange, picker, children, observation }: {
  region: GlobeRegionKey;
  onRegionChange: (region: GlobeRegionKey) => void;
  picker: WorldGeoSourcePickerConfig;
  children?: ReactNode;
  observation?: {
    visitor?: boolean;
    topology: 'backbone' | 'source';
    onChange: (mode: 'backbone' | 'source') => void;
    endpoints?: ReactNode;
    notice?: ReactNode;
  };
}) {
  const regions = useContext(GlobeViewContext)?.view?.regions;
  useLayoutEffect(() => {
    if (regions && region !== 'GLOBAL' && !regions.includes(region)) onRegionChange('GLOBAL');
  }, [region, regions, onRegionChange]);

  const navigation = (
    <SegmentedControl size="xs" aria-label="大洲快速定位" value={region} onChange={next => onRegionChange(next === region ? 'GLOBAL' : next)}
      options={[{ value: 'GLOBAL', label: '全球' }, ...(regions ?? []).map(key => ({ value: key, label: GLOBE_REGION_META_MAP[key].shortLabel }))]} />
  );
  if (!observation) return <GlobeToolbar source={<GlobalSourceDock picker={picker} />} options={children} navigation={navigation} />;
  return (
    <div className="hm-globe-toolbar @container/globe-tools min-w-0 text-xs">
      <div className="hm-globe-strip hm-observation-tools pointer-events-auto" data-visitor={observation.visitor || undefined}>
        <SegmentedControl size="xs" aria-label="地图视图" value={observation.topology}
          onChange={next => { if (next !== observation.topology) observation.onChange(next); }}
          options={[
            { value: 'backbone', label: '全网', icon: <Network />, title: '查看全网骨干' },
            { value: 'source', label: '单源', icon: <Radio />, title: '只看当前观测源的线路', disabled: !picker.activeSourceId },
          ]} />
        {observation.endpoints}
        <div className="hm-globe-navigation">{navigation}</div>
        <div className="hm-globe-control-actions flex flex-wrap items-center gap-2">
          {children}
          <GlobeWindowButton />
        </div>
      </div>
      {observation.notice}
    </div>
  );
}
