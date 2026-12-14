import { chinaCities, chinaCity, chinaCityFromName } from './chinaCities.ts';

/** 口岸只用于入境识别，探测终点可取城市目录中的任意 IATA。 */
export type ChinaGatewayIATA = 'PEK' | 'SHA' | 'CAN';
export type ChinaReturnISP = '电信' | '联通' | '移动' | '教育网';
export type NormalizedRouteTier = 'premium' | 'direct' | 'transit' | 'unknown';

export const CHINA_RETURN_ISPS: ReadonlyArray<{
  name: ChinaReturnISP;
  shortName: string;
  asn: string;
}> = [
  { name: '电信', shortName: '电信', asn: 'AS4134' },
  { name: '联通', shortName: '联通', asn: 'AS4837' },
  { name: '移动', shortName: '移动', asn: 'AS9808' },
  { name: '教育网', shortName: '教育', asn: 'AS4538' },
] as const;

export const CHINA_RETURN_ROTATE_MS = 4200;

/** 同一协议下，各运营商共用有目标的城市列。配置存在即可，尚无样本的目标也要保留。 */
export function chinaTargetCities(routes: ReadonlyArray<{ iata: string }>) {
  const provided = new Set(routes.map(r => r.iata));
  return chinaCities.filter(city => provided.has(city.iata));
}

/** 判定名称是否为中国四网回国运营商 */
export function isChinaReturnIspName(name?: string): name is ChinaReturnISP {
  return name === '电信' || name === '联通' || name === '移动' || name === '教育网';
}

/** 依据 routeTier 与 routeLabel 归一化线路等级（与全站 Premium / Direct / Tier-1 徽章体系一致） */
export function normalizeChinaRouteTier(
  routeTier?: string,
  routeLabel?: string,
  traceSuccess?: boolean
): NormalizedRouteTier {
  if (!traceSuccess && !routeLabel) return 'unknown';
  const tier = String(routeTier || '').trim().toLowerCase();
  const label = String(routeLabel || '').trim().toUpperCase();
  if (
    tier === 'premium' ||
    label.includes('GIA') ||
    label.includes('CN2') ||
    label.includes('9929') ||
    label.includes('CMIN2')
  ) {
    return 'premium';
  }
  if (
    tier === 'transit' ||
    label.includes('LUMEN') ||
    label.includes('COGENT') ||
    label.includes('TATA') ||
    label.includes('NTT') ||
    label.includes('TELIA') ||
    label.includes('ARELION') ||
    label.includes('GTT') ||
    label.includes('PCCW') ||
    label.includes('HE-') ||
    label.includes('HURRICANE') ||
    label.includes('ZAYO') ||
    label.includes('LEVEL3')
  ) {
    return 'transit';
  }
  if (
    tier === 'direct' ||
    label.includes('163') ||
    label.includes('4837') ||
    label.includes('CMI') ||
    label.includes('CMNET') ||
    label.includes('CTG') ||
    label.includes('10099') ||
    label.includes('CERNET')
  ) {
    return 'direct';
  }
  return traceSuccess ? 'direct' : 'unknown';
}

/** 统一线路等级色彩：Premium 琥珀金 / Direct 澄澈蓝 / Tier-1 灰黑色 */
export function routeTierColor(tier: NormalizedRouteTier, light: boolean): string {
  switch (tier) {
    case 'premium':
      return light ? '#D97706' : '#FFB340';
    case 'direct':
      return light ? '#007AFF' : '#38BDF8';
    case 'transit':
      return light ? '#334155' : '#94A3B8';
    default:
      return light ? '#CBD5E1' : '#475569';
  }
}

export function routeTierName(tier: NormalizedRouteTier): string {
  switch (tier) {
    case 'premium':
      return 'Premium';
    case 'direct':
      return 'Direct';
    case 'transit':
      return 'Tier-1';
    default:
      return '待追踪';
  }
}

export interface ChinaRouteWaypointLike {
  label: string;
  code?: string;
  lat: number;
  lon: number;
}

export interface ChinaRouteEntryInput {
  iata: string;
  traceSuccess?: boolean;
  routeLabel?: string;
  waypoints?: ReadonlyArray<ChinaRouteWaypointLike>;
}

const GATEWAY_ORDER: readonly ChinaGatewayIATA[] = ['PEK', 'SHA', 'CAN'] as const;
const cityOrder = new Map(chinaCities.map((city, index) => [city.iata, index]));

/** 国内互测（包括非口岸城市）不标注“入境口岸”。 */
export function isChinaMainlandGatewaySource(source?: { iata?: string; lat?: number; lon?: number }): boolean {
  return Boolean(chinaCity(source?.iata));
}

function matchGatewayIATA(iata?: string): ChinaGatewayIATA | null {
  return GATEWAY_ORDER.find(gateway => gateway === iata) ?? null;
}

/**
 * 识别单条回国路由进入中国内地的第一跳国际口岸城市（PEK / SHA / CAN）：
 * - 自动跳过香港(HKG)/澳门(MFM)/台湾(TPE/KHH)及所有境外城市；
 * - 首个已识别的内地城市是口岸时才标注，避免把后续国内中转误作入境；
 * - 仅在没有内地中转且已追踪到口岸目标时，才以终点作为入境第一跳；
 * - 尚未追踪（无 traceSuccess / routeLabel / waypoints）返回 null。
 */
export function resolveChinaEntryGateway(route: ChinaRouteEntryInput): ChinaGatewayIATA | null {
  const wps = Array.isArray(route.waypoints) ? route.waypoints : [];
  const hasTrace = Boolean(route.traceSuccess || route.routeLabel || wps.length > 0);
  if (!hasTrace) return null;

  for (const wp of wps) {
    const city = chinaCity(wp.code) ?? chinaCityFromName(wp.label);
    if (city) return matchGatewayIATA(city.iata);
  }
  return matchGatewayIATA(chinaCity(route.iata)?.iata);
}

export interface ChinaIspGatewaySummary {
  /** 有序的入境第一跳口岸列表（按承载城市数降序，平手按 PEK/SHA/CAN 排序） */
  gateways: ChinaGatewayIATA[];
  /** 每个入境口岸承载的目标城市列表（如 SHA -> ['PEK', 'SHA', 'CAN']） */
  carriedByGateway: Record<ChinaGatewayIATA, string[]>;
  /** 每条目标城市对应的入境口岸 */
  entryByDest: Partial<Record<string, ChinaGatewayIATA>>;
}

/**
 * 汇总同一运营商下所有回国路由的入境第一跳口岸：
 * - 例如去北京/上海/广州全部经由上海入境时，gateways 仅为 ['SHA']，
 *   carriedByGateway.SHA = ['PEK', 'SHA', 'CAN']，地球与矩阵仅重点标注上海！
 */
export function summarizeIspEntryGateways(
  routes: ReadonlyArray<ChinaRouteEntryInput>,
  disabled = false
): ChinaIspGatewaySummary {
  const carriedByGateway: Record<ChinaGatewayIATA, string[]> = {
    PEK: [],
    SHA: [],
    CAN: [],
  };
  const entryByDest: ChinaIspGatewaySummary['entryByDest'] = {};

  if (disabled) {
    return { gateways: [], carriedByGateway, entryByDest };
  }

  for (const r of routes) {
    const gw = resolveChinaEntryGateway(r);
    if (!gw) continue;
    entryByDest[r.iata] = gw;
    if (!carriedByGateway[gw].includes(r.iata)) {
      carriedByGateway[gw].push(r.iata);
    }
  }

  // 按矩阵中的城市顺序汇总，多源对比时同一城市仅出现一次。
  for (const gw of GATEWAY_ORDER) {
    carriedByGateway[gw].sort((a, b) => (cityOrder.get(a) ?? Infinity) - (cityOrder.get(b) ?? Infinity));
  }

  const gateways = GATEWAY_ORDER.filter((gw) => carriedByGateway[gw].length > 0).sort((a, b) => {
    const diff = carriedByGateway[b].length - carriedByGateway[a].length;
    return diff !== 0 ? diff : GATEWAY_ORDER.indexOf(a) - GATEWAY_ORDER.indexOf(b);
  });

  return { gateways, carriedByGateway, entryByDest };
}

/** 获取途经点的标准 IATA 三字码展示文本（无 code 时回退原 label） */
export function formatWaypointIATA(wp: { code?: string; label: string }): string {
  const code = String(wp.code || '').trim().toUpperCase();
  return code || String(wp.label || '').trim();
}

/** 格式化单条路由的简洁 IATA 途经路径（如「via HKG → SHA」/「Direct」/「待追踪」） */
export function formatChinaViaPath(
  waypoints?: ReadonlyArray<{ label: string; code?: string }>,
  hasTrace?: boolean,
  maxCities = 4
): string {
  const list = Array.isArray(waypoints)
    ? waypoints.filter((w) => Boolean(w?.code || w?.label))
    : [];
  if (list.length > 0) {
    const codes = list.slice(0, maxCities).map((w) => formatWaypointIATA(w));
    const suffix = list.length > maxCities ? ` 等${list.length}跳` : '';
    return `via ${codes.join(' → ')}${suffix}`;
  }
  return hasTrace ? 'Direct' : '待追踪';
}

/** 从趋势图曲线元信息解析对应的中国四网 { isp, iata, family }，用于图表悬停与地图路径联动高亮 */
export function resolveChinaRouteFromLine(line: {
  label?: string;
  targetName?: string;
  targetIATA?: string;
  family?: string;
} | null | undefined): { isp: ChinaReturnISP; iata: string; family: 'ipv4' | 'ipv6' } | null {
  if (!line) return null;
  const targetLabel = (line.label || '').split('→').at(-1);
  const text = `${line.targetName || ''} ${targetLabel || ''}`.trim();
  const upper = text.toUpperCase();

  let isp: ChinaReturnISP | null = null;
  if (text.includes('电信')) isp = '电信';
  else if (text.includes('联通')) isp = '联通';
  else if (text.includes('移动')) isp = '移动';
  else if (text.includes('教育网') || upper.includes('CERNET')) isp = '教育网';
  if (!isp) return null;

  const iata = (chinaCity(line.targetIATA) ?? chinaCityFromName(line.targetName) ??
    chinaCityFromName(targetLabel))?.iata;
  if (!iata) return null;

  const family: 'ipv4' | 'ipv6' =
    String(line.family || '').trim().toLowerCase() === 'ipv6' ? 'ipv6' : 'ipv4';
  return { isp, iata, family };
}
