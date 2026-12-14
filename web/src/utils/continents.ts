// hm:if network
import { chinaCity } from './chinaCities.ts';
import type { GlobeContinentRegionKey, GlobeRegionKey } from './globeMath';
// hm:end

export type ContinentKey = 'AS' | 'EU' | 'NA' | 'OC' | 'SA' | 'AF' | 'HOME' | 'OTHER';

export interface ContinentMeta {
  key: ContinentKey;
  label: string;
}

export const CONTINENT_ORDER: readonly ContinentMeta[] = [
  { key: 'AS', label: '亚洲' },
  { key: 'EU', label: '欧洲' },
  { key: 'NA', label: '北美洲' },
  { key: 'OC', label: '大洋洲' },
  { key: 'SA', label: '南美洲' },
  { key: 'AF', label: '非洲' },
  { key: 'HOME', label: '本地内网' },
  { key: 'OTHER', label: '其他' },
] as const;

const COUNTRY_TO_CONTINENT: Record<string, ContinentKey> = {
  // 亚洲
  CN: 'AS', HK: 'AS', MO: 'AS', TW: 'AS', JP: 'AS', KR: 'AS', SG: 'AS',
  MY: 'AS', TH: 'AS', VN: 'AS', PH: 'AS', ID: 'AS', IN: 'AS', PK: 'AS',
  BD: 'AS', LK: 'AS', NP: 'AS', MM: 'AS', KH: 'AS', LA: 'AS', BN: 'AS',
  MN: 'AS', KZ: 'AS', UZ: 'AS', KG: 'AS', TJ: 'AS', TM: 'AS',
  AE: 'AS', SA: 'AS', QA: 'AS', KW: 'AS', BH: 'AS', OM: 'AS', IL: 'AS',
  JO: 'AS', LB: 'AS', IQ: 'AS', IR: 'AS', AM: 'AS', AZ: 'AS', GE: 'AS',
  // 欧洲（含土耳其跨洲机房归欧方便日常网络观测习惯）
  DE: 'EU', NL: 'EU', GB: 'EU', UK: 'EU', FR: 'EU', CH: 'EU', ES: 'EU',
  IT: 'EU', SE: 'EU', FI: 'EU', PL: 'EU', IE: 'EU', BE: 'EU', LU: 'EU',
  AT: 'EU', CZ: 'EU', DK: 'EU', NO: 'EU', IS: 'EU', PT: 'EU', GR: 'EU',
  HU: 'EU', RO: 'EU', BG: 'EU', SK: 'EU', SI: 'EU', HR: 'EU', RS: 'EU',
  UA: 'EU', RU: 'EU', BY: 'EU', LT: 'EU', LV: 'EU', EE: 'EU', MD: 'EU',
  TR: 'EU', CY: 'EU', MT: 'EU', AL: 'EU', MK: 'EU', BA: 'EU', ME: 'EU',
  // 北美洲
  US: 'NA', CA: 'NA', MX: 'NA', PA: 'NA', CR: 'NA', GT: 'NA', PR: 'NA',
  DO: 'NA', JM: 'NA', BS: 'NA', BM: 'NA',
  // 大洋洲
  AU: 'OC', NZ: 'OC', FJ: 'OC', PG: 'OC', GU: 'OC',
  // 南美洲
  BR: 'SA', AR: 'SA', CL: 'SA', CO: 'SA', PE: 'SA', VE: 'SA', EC: 'SA',
  UY: 'SA', PY: 'SA', BO: 'SA',
  // 非洲
  ZA: 'AF', EG: 'AF', NG: 'AF', KE: 'AF', MA: 'AF', TN: 'AF', DZ: 'AF',
  GH: 'AF', ET: 'AF', TZ: 'AF', MU: 'AF', AO: 'AF',
};

const IATA_TO_CONTINENT: Record<string, ContinentKey> = {
  // 亚洲
  PEK: 'AS', PKX: 'AS', SHA: 'AS', PVG: 'AS', CAN: 'AS', SZX: 'AS', CTU: 'AS',
  HGH: 'AS', NKG: 'AS', WUH: 'AS', XIY: 'AS', CKG: 'AS', TSN: 'AS', TAO: 'AS',
  DLC: 'AS', XMN: 'AS', FOC: 'AS', CSX: 'AS', KMG: 'AS', SYX: 'AS', CGO: 'AS',
  HKG: 'AS', MFM: 'AS', TPE: 'AS', KHH: 'AS', NRT: 'AS', HND: 'AS', KIX: 'AS',
  FUK: 'AS', NGO: 'AS', CTS: 'AS', ICN: 'AS', GMP: 'AS', PUS: 'AS', SIN: 'AS',
  KUL: 'AS', BKK: 'AS', DMK: 'AS', MNL: 'AS', SGN: 'AS', HAN: 'AS', DAD: 'AS',
  CGK: 'AS', SUB: 'AS', BOM: 'AS', DEL: 'AS', BLR: 'AS', MAA: 'AS', HYD: 'AS',
  DXB: 'AS', AUH: 'AS', DOH: 'AS', RUH: 'AS', TLV: 'AS', ALA: 'AS',
  // 欧洲
  FRA: 'EU', MUC: 'EU', DUS: 'EU', BER: 'EU', HAM: 'EU', AMS: 'EU', RTM: 'EU',
  LHR: 'EU', LGW: 'EU', MAN: 'EU', DUB: 'EU', CDG: 'EU', ORY: 'EU', MRS: 'EU',
  BRU: 'EU', LUX: 'EU', ZRH: 'EU', GVA: 'EU', VIE: 'EU', PRG: 'EU', MAD: 'EU',
  BCN: 'EU', LIS: 'EU', MXP: 'EU', FCO: 'EU', ARN: 'EU', CPH: 'EU', OSL: 'EU',
  HEL: 'EU', WAW: 'EU', KTW: 'EU', SOF: 'EU', OTP: 'EU', BUD: 'EU', ATH: 'EU',
  IST: 'EU', KBP: 'EU', SVO: 'EU', LED: 'EU', TLL: 'EU', RIX: 'EU', VNO: 'EU',
  // 北美洲
  SJC: 'NA', SFO: 'NA', OAK: 'NA', LAX: 'NA', SAN: 'NA', SEA: 'NA', PAE: 'NA',
  PDX: 'NA', PHX: 'NA', LAS: 'NA', SLC: 'NA', DEN: 'NA', DFW: 'NA', IAH: 'NA',
  AUS: 'NA', ORD: 'NA', MSP: 'NA', DTW: 'NA', ATL: 'NA', CLT: 'NA', IAD: 'NA',
  DCA: 'NA', JFK: 'NA', EWR: 'NA', LGA: 'NA', PHL: 'NA', BOS: 'NA', MIA: 'NA',
  TPA: 'NA', MCO: 'NA', YVR: 'NA', YYC: 'NA', YYZ: 'NA', YUL: 'NA', MEX: 'NA',
  QRO: 'NA',
  // 大洋洲
  SYD: 'OC', MEL: 'OC', BNE: 'OC', PER: 'OC', ADL: 'OC', AKL: 'OC', WLG: 'OC',
  CHC: 'OC',
  // 南美洲
  GRU: 'SA', GIG: 'SA', FOR: 'SA', EZE: 'SA', SCL: 'SA', BOG: 'SA', LIM: 'SA',
  // 非洲
  JNB: 'AF', CPT: 'AF', CAI: 'AF', LOS: 'AF', NBO: 'AF', CMN: 'AF',
};

/** 从名称开头的国旗 Emoji（一对 Regional Indicator 码点）提取 2 位 ISO 国家码 */
function extractCountryFromFlagEmoji(text?: string): string {
  if (!text) return '';
  const cps = Array.from(text).map((ch) => ch.codePointAt(0) ?? 0);
  for (let i = 0; i + 1 < cps.length; i++) {
    const a = cps[i];
    const b = cps[i + 1];
    if (a >= 0x1f1e6 && a <= 0x1f1ff && b >= 0x1f1e6 && b <= 0x1f1ff) {
      return String.fromCharCode(65 + (a - 0x1f1e6), 65 + (b - 0x1f1e6));
    }
  }
  return '';
}

export interface NodeContinentInput {
  countryCode?: string | null;
  iata?: string | null;
  region?: string | null;
  name?: string | null;
  lat?: number | null;
  lon?: number | null;
}

/** 根据国家码 / IATA / 区域 / 国旗 Emoji / 坐标推导节点所属大洲 */
export function resolveContinentKey(input: NodeContinentInput): ContinentKey {
  const region = String(input.region ?? '').trim().toUpperCase();
  const name = String(input.name ?? '').trim();
  if (region === 'HOME' || name.toLowerCase().startsWith('[home]')) {
    return 'HOME';
  }

  const cc = String(input.countryCode ?? '').trim().toUpperCase();
  if (cc && COUNTRY_TO_CONTINENT[cc]) {
    return COUNTRY_TO_CONTINENT[cc];
  }

  const iata = String(input.iata ?? '').trim().toUpperCase();
  // hm:if network
  if (chinaCity(iata)) return 'AS';
  // hm:end
  if (iata && IATA_TO_CONTINENT[iata]) {
    return IATA_TO_CONTINENT[iata];
  }

  const flagCC = extractCountryFromFlagEmoji(name);
  if (flagCC && COUNTRY_TO_CONTINENT[flagCC]) {
    return COUNTRY_TO_CONTINENT[flagCC];
  }

  if (region === 'CN' || region === 'APAC') {
    if (typeof input.lat === 'number' && input.lat < -10 && typeof input.lon === 'number' && input.lon > 110) {
      return 'OC';
    }
    return 'AS';
  }
  if (region === 'EU') {
    if (typeof input.lat === 'number' && input.lat < 33 && typeof input.lon === 'number' && input.lon > -20 && input.lon < 55) {
      return 'AF';
    }
    return 'EU';
  }
  if (region === 'NA') {
    if (typeof input.lat === 'number' && input.lat < 13 && typeof input.lon === 'number' && input.lon < -30) {
      return 'SA';
    }
    return 'NA';
  }

  // 名称中嵌入的三字码兜底
  const m = name.toUpperCase().match(/\b([A-Z]{3})\b/g);
  if (m) {
    for (const token of m) {
      if (IATA_TO_CONTINENT[token]) return IATA_TO_CONTINENT[token];
    }
  }

  return 'OTHER';
}

export interface ContinentGroup<T> {
  key: ContinentKey;
  label: string;
  items: T[];
}

/**
 * 将节点按大洲归类并按固定顺序输出，自动过滤无节点的空大洲。
 * 组内按 IATA 与名称稳定排序，便于快速查找。
 */
export function groupNodesByContinent<T>(
  items: readonly T[],
  getMeta: (item: T) => NodeContinentInput & { sortLabel?: string }
): ContinentGroup<T>[] {
  const buckets = new Map<ContinentKey, Array<{ item: T; iata: string; label: string }>>();
  for (const item of items) {
    const meta = getMeta(item);
    const key = resolveContinentKey(meta);
    const entry = {
      item,
      iata: String(meta.iata ?? '').trim().toUpperCase(),
      label: String(meta.sortLabel ?? meta.name ?? '').trim(),
    };
    const arr = buckets.get(key);
    if (arr) arr.push(entry);
    else buckets.set(key, [entry]);
  }

  const out: ContinentGroup<T>[] = [];
  for (const c of CONTINENT_ORDER) {
    const arr = buckets.get(c.key);
    if (!arr || arr.length === 0) continue;
    arr.sort((a, b) => {
      if (a.iata !== b.iata) {
        if (!a.iata) return 1;
        if (!b.iata) return -1;
        return a.iata.localeCompare(b.iata);
      }
      return a.label.localeCompare(b.label, 'zh-CN');
    });
    out.push({ key: c.key, label: c.label, items: arr.map((x) => x.item) });
  }
  return out;
}

// hm:if network
export interface GlobeRegionMeta {
  key: GlobeContinentRegionKey;
  /** 完整卡片标题，例如「北美 NA」 */
  label: string;
  /** 紧凑中文短名，例如「北美」 */
  shortLabel: string;
  /** 全屏标题前缀 */
  globeTitle: string;
  /** 锁源/特写缩放倍率 */
  lockZoom: number;
}

/**
 * 全球网络五大洲特写顺序：北美、欧洲、亚太（含大洋洲）、南美、非洲。
 * 结合左侧 1 张代表节点卡，最多组成 1 + 5 = 6 列；无节点的地区自动隐藏。
 */
export const GLOBE_CONTINENT_REGIONS: readonly GlobeRegionMeta[] = [
  { key: 'NA', label: '北美 NA', shortLabel: '北美', globeTitle: '北美 3D 地球视角', lockZoom: 1.85 },
  { key: 'EU', label: '欧洲 EU', shortLabel: '欧洲', globeTitle: '欧洲 3D 地球视角', lockZoom: 2.15 },
  { key: 'APAC', label: '亚太 APAC', shortLabel: '亚太', globeTitle: '亚太 3D 地球视角', lockZoom: 1.75 },
  { key: 'SA', label: '南美 SA', shortLabel: '南美', globeTitle: '南美 3D 地球视角', lockZoom: 1.75 },
  { key: 'AF', label: '非洲 AF', shortLabel: '非洲', globeTitle: '非洲 3D 地球视角', lockZoom: 1.7 },
] as const;

export const GLOBE_REGION_META_MAP: Record<GlobeContinentRegionKey, GlobeRegionMeta> = {
  NA: GLOBE_CONTINENT_REGIONS[0],
  EU: GLOBE_CONTINENT_REGIONS[1],
  APAC: GLOBE_CONTINENT_REGIONS[2],
  SA: GLOBE_CONTINENT_REGIONS[3],
  AF: GLOBE_CONTINENT_REGIONS[4],
};

/** 校验是否为合法的 5 大洲代码 */
export function isGlobeContinentRegion(raw: unknown): raw is GlobeContinentRegionKey {
  return raw === 'NA' || raw === 'EU' || raw === 'APAC' || raw === 'SA' || raw === 'AF';
}

/** 校验是否为合法的地球视角代码 */
export function isGlobeRegionKey(raw: unknown): raw is GlobeRegionKey {
  return raw === 'GLOBAL' || isGlobeContinentRegion(raw);
}

/**
 * 将任意节点/探测目标映射到五大洲特写桶之一（NA / EU / APAC / SA / AF）。
 * 优先识别显式大洲码（SA/AF/NA/EU/APAC/CN），并借助国家码/IATA/国旗/经纬度精确细分，
 * 确保南美/非洲节点不会被错误归入 NA/EU。
 */
export function resolveGlobeRegion(input: NodeContinentInput): GlobeContinentRegionKey | null {
  const rawReg = String(input.region ?? '').trim().toUpperCase();
  if (rawReg === 'SA') return 'SA';
  if (rawReg === 'AF') return 'AF';

  const cont = resolveContinentKey(input);
  if (cont === 'NA') return 'NA';
  if (cont === 'EU') return 'EU';
  if (cont === 'AS' || cont === 'OC') return 'APAC';
  if (cont === 'SA') return 'SA';
  if (cont === 'AF') return 'AF';

  if (rawReg === 'CN' || rawReg === 'APAC' || rawReg === 'AS' || rawReg === 'OC') return 'APAC';
  if (rawReg === 'EU') return 'EU';
  if (rawReg === 'NA') return 'NA';

  const lat = input.lat;
  const lon = input.lon;
  if (typeof lat === 'number' && typeof lon === 'number' && Number.isFinite(lat) && Number.isFinite(lon) && (lat !== 0 || lon !== 0)) {
    if (lon < -30) return lat < 13 ? 'SA' : 'NA';
    if (lon <= 55) return lat < 33 ? 'AF' : 'EU';
    return 'APAC';
  }
  return null;
}

/** 依据当前可见节点/目标集合返回非空大洲顺序（最多 5 个），自动隐藏暂无节点的地区 */
export function getActiveGlobeRegions<T>(
  items: readonly T[],
  getMeta: (item: T) => NodeContinentInput
): GlobeContinentRegionKey[] {
  const seen = new Set<GlobeContinentRegionKey>();
  for (const item of items) {
    const r = resolveGlobeRegion(getMeta(item));
    if (r) seen.add(r);
  }
  return GLOBE_CONTINENT_REGIONS.map((m) => m.key).filter((k) => seen.has(k));
}

export function hasGlobeCoordinates({ lat, lon }: NodeContinentInput): boolean {
  return typeof lat === 'number' && typeof lon === 'number' &&
    Math.abs(lat) <= 90 && Math.abs(lon) <= 180 && (lat !== 0 || lon !== 0);
}

/** 只对实际绘制的节点提供定位，排除缺少有效坐标的地区。 */
export function getGlobeFocusRegions(points: readonly NodeContinentInput[]) {
  return getActiveGlobeRegions(points.filter(hasGlobeCoordinates), point => point);
}

export interface DefaultSourceCandidate {
  id: string;
  iata?: string | null;
  region?: string | null;
  online?: boolean;
  hasGlobalNet?: boolean;
  targetCount?: number;
}

/**
 * 统一默认观测源解析规则（与后端 pickDefaultProbeSourceHostID 保持一致）：
 * 1. 显式配置的默认观测源 ID（且位于当前可见候选列表内）；
 * 2. IATA=PEK 且非 HOME（在线/有探测目标优先）；
 * 3. 任意 IATA=PEK；
 * 4. 非 HOME 且有探测目标；
 * 5. 非 HOME 首个；
 * 6. 候选列表首个。
 */
export function pickDefaultSource<T extends DefaultSourceCandidate>(
  candidates: readonly T[],
  configuredId?: string | null
): T | null {
  if (!candidates || candidates.length === 0) return null;
  const want = String(configuredId ?? '').trim();
  if (want) {
    const hit = candidates.find((c) => c.id === want);
    if (hit) return hit;
  }
  const isPEK = (c: T) => String(c.iata ?? '').trim().toUpperCase() === 'PEK';
  const isHome = (c: T) => String(c.region ?? '').trim().toUpperCase() === 'HOME';
  const isOnline = (c: T) => c.online !== false;
  const hasNet = (c: T) => Boolean(c.hasGlobalNet) || Number(c.targetCount ?? 0) > 0;

  return (
    candidates.find((c) => isPEK(c) && !isHome(c) && isOnline(c) && hasNet(c)) ||
    candidates.find((c) => isPEK(c) && !isHome(c) && isOnline(c)) ||
    candidates.find((c) => isPEK(c) && !isHome(c)) ||
    candidates.find((c) => isPEK(c) && isOnline(c)) ||
    candidates.find((c) => isPEK(c)) ||
    candidates.find((c) => !isHome(c) && hasNet(c)) ||
    candidates.find((c) => !isHome(c)) ||
    candidates[0]
  );
}
// hm:end
