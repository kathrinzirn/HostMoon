import { useEffect, useId, useState } from 'react';
import { Check, Copy, MapPin, Pencil, RotateCcw } from 'lucide-react';
import { apiFetch, fmtMs } from '../../api';
import type { TraceHistoryHop } from '../../utils/networkTraceHistory';
import { copyWithToast } from '../ui/GlassSurface';

const geoPath = '/api/v1/network/geo-overrides';

interface Coordinates { lat: number; lon: number }
interface City extends Coordinates { code: string; label: string }
interface GeoOverride extends Coordinates { ip: string; iata: string }

export function TraceHopAddress({ ip }: { ip: string }) {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);

  return (
    <button type="button" className="hm-route-ip text-left font-mono whitespace-normal" title="复制 IP" aria-label={`复制 IP ${ip}`}
      onClick={async () => setCopied(await copyWithToast(ip, '已复制 IP 地址'))}>
      <span>{ip}</span>
      {copied ? <Check size={12} className="text-hm-ok" /> : <Copy size={11} className="text-[var(--hm-muted)]" />}
    </button>
  );
}

interface ActionsProps {
  hop: TraceHistoryHop;
  onOverridesChanged?: () => void;
}

export function TraceHopActions({ hop, onOverridesChanged }: ActionsProps) {
  const [editing, setEditing] = useState(false);
  const { ip, geo_overridden, min_rtt_ms: min, max_rtt_ms: max } = hop;
  const showMax = max != null && Number.isFinite(max) && max > 0;
  const showMin = min != null && Number.isFinite(min) && min >= 0 && (min > 0 || showMax);
  if (!showMin && !showMax && !geo_overridden && !(ip && onOverridesChanged)) return null;
  const badge = geo_overridden ? (
    <span className="inline-flex items-center gap-1 text-hm-warn" title={hop.orig_location && `原位置 · ${hop.orig_location}`}>
      <MapPin size={12} />已标定 {hop.geo_override_iata}
    </span>
  ) : null;

  return (
    <>
      <div className="hm-route-hop-tools">
        {ip && onOverridesChanged ? (
          <button type="button" aria-expanded={editing} disabled={editing} onClick={() => setEditing(true)}
            aria-label={`${geo_overridden ? '修改' : '标定'}第 ${hop.ttl} 跳 IP ${ip} 的地理位置`}>
            {badge || <><Pencil size={11} />标定位置</>}
          </button>
        ) : badge}
        <span className="ml-auto flex flex-wrap justify-end gap-x-2 empty:hidden">
          {showMin && <span className="whitespace-nowrap">最低 {fmtMs(min, true)}</span>}
          {showMax && <span className="whitespace-nowrap">最高 {fmtMs(max)}</span>}
        </span>
      </div>
      {editing && ip && onOverridesChanged && (
        <GeoEditor hop={hop} ip={ip} onClose={() => setEditing(false)} onOverridesChanged={onOverridesChanged} />
      )}
    </>
  );
}

function GeoEditor({ hop, ip, onClose, onOverridesChanged }: Required<ActionsProps> & { ip: string; onClose: () => void }) {
  const listId = useId();
  const [catalog, setCatalog] = useState<City[]>();
  const [current, setCurrent] = useState<GeoOverride>();
  const originalCode = hop.geo_override_iata?.toUpperCase() || '';
  const originalLocation = hop.geo_overridden ? hop.orig_location : hop.location;
  const [code, setCode] = useState(originalCode);
  const [location, setLocation] = useState<string>();
  const [lat, setLat] = useState<string>();
  const [lon, setLon] = useState<string>();
  const [saving, setSaving] = useState<'PUT' | 'DELETE'>();
  const [error, setError] = useState('');

  // 仅在管理员主动编辑时查目录，已有标定优先回填该 IP 的自定义坐标。
  useEffect(() => {
    const controller = new AbortController();
    apiFetch<{ iata_catalog: City[]; items: GeoOverride[] }>(geoPath, { signal: controller.signal, cache: 'no-store' })
      .then(res => {
        if (controller.signal.aborted) return;
        setCurrent(res.items?.find(item => item.ip === ip));
        setCatalog(res.iata_catalog || []);
      })
      .catch(() => { if (!controller.signal.aborted) setCatalog([]); });
    return () => controller.abort();
  }, [ip]);

  const city = catalog?.find(item => item.code === code);
  const saved = current?.iata === code ? current : undefined;
  const latitude = lat ?? String(saved?.lat ?? city?.lat ?? '');
  const longitude = lon ?? String(saved?.lon ?? city?.lon ?? '');
  const text = location ?? (code === originalCode ? hop.location : city?.label) ?? '';

  async function save(method: 'PUT' | 'DELETE') {
    if (saving) return;
    const coordinates: Partial<Coordinates> = {};
    if (method === 'PUT') {
      if (!/^[A-Z]{2,6}$/.test(code)) return setError('IATA 代码应为 2 至 6 个英文字母');
      if (latitude || longitude || (catalog?.length && !city)) {
        const latValue = Number(latitude);
        const lonValue = Number(longitude);
        if (!latitude || !longitude || !Number.isFinite(latValue) || !Number.isFinite(lonValue) ||
          Math.abs(latValue) > 90 || Math.abs(lonValue) > 180 || (latValue === 0 && lonValue === 0)) {
          return setError('请输入有效经纬度，纬度须在 ±90° 内，经度须在 ±180° 内，且不能同时为零');
        }
        if (!city || city.lat !== latValue || city.lon !== lonValue) {
          coordinates.lat = latValue;
          coordinates.lon = lonValue;
        }
      }
    }
    setSaving(method);
    setError('');
    try {
      const payload = { ip, iata: code, location_text: text.trim(), ...coordinates };
      if (method === 'PUT') await apiFetch(geoPath, { method, body: JSON.stringify(payload) });
      else await apiFetch(`${geoPath}?ip=${encodeURIComponent(ip)}`, { method });
    } catch (err) {
      setError(err instanceof Error ? err.message : '更新位置标定失败');
      setSaving(undefined);
      return;
    }
    onClose();
    onOverridesChanged();
  }

  return (
    <form className="hm-route-geo" noValidate onSubmit={e => { e.preventDefault(); void save('PUT'); }}
      onChange={() => setError('')} aria-label={`标定 ${ip} 的地理位置`}>
      <fieldset disabled={!!saving} className="min-w-0 space-y-2">
        <p>标定将应用到该 IP 的所有路由和地球视图。{originalLocation && `原位置为${originalLocation}。`}</p>
        <div className="hm-route-geo-fields">
          <label>IATA 代码
            <input className="hm-input font-mono" autoFocus required maxLength={6} list={listId} placeholder="如 HKG"
              value={code} onChange={e => {
                setCode(e.target.value.replace(/[^a-z]/gi, '').toUpperCase());
                setLat(undefined);
                setLon(undefined);
              }} />
          </label>
          <label>位置说明
            <input className="hm-input" maxLength={120} placeholder={city?.label || '留空使用默认名称'}
              value={text} onChange={e => setLocation(e.target.value)} />
          </label>
        </div>
        <datalist id={listId}>
          {catalog?.map(item => <option key={item.code} value={item.code}>{item.label}</option>)}
        </datalist>
        {!catalog ? <p role="status">正在读取 IATA 目录…</p>
          : !catalog.length ? <p role="status">目录暂不可用，保存时将校验代码。</p>
          : city ? <p className="text-hm-ok">
            {city.label} · {city.lat}°, {city.lon}°
            {text !== city.label && <button type="button" className="ml-2 cursor-pointer text-hm-accent" onClick={() => setLocation(city.label)}>填入名称</button>}
          </p>
          : code.length >= 2 && <p className="text-hm-warn">此代码使用自定义经纬度。</p>}
        <div className="grid grid-cols-2 gap-2">
          <label>纬度
            <input className="hm-input font-mono" type="number" step="any" min={-90} max={90} placeholder="±90°"
              value={latitude} onChange={e => setLat(e.target.value)} />
          </label>
          <label>经度
            <input className="hm-input font-mono" type="number" step="any" min={-180} max={180} placeholder="±180°"
              value={longitude} onChange={e => setLon(e.target.value)} />
          </label>
        </div>
        {error && <p role="alert" className="text-hm-error">{error}</p>}
        <div className="flex flex-wrap items-center justify-end gap-1.5">
          {hop.geo_overridden && (
            <button type="button" className="hm-pill-btn h-7 px-2.5 mr-auto text-hm-warn" onClick={() => void save('DELETE')}>
              <RotateCcw size={12} />{saving === 'DELETE' ? '恢复中…' : '恢复自动'}
            </button>
          )}
          <button type="button" className="hm-pill-btn h-7 px-2.5" onClick={onClose}>取消</button>
          <button className="hm-pill-btn h-7 px-2.5 hm-primary" disabled={!catalog} type="submit">{saving === 'PUT' ? '保存中…' : '保存'}</button>
        </div>
      </fieldset>
    </form>
  );
}
