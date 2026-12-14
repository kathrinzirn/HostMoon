// 网络监控图表标题、协议栈标签与多线对比图例的统一格式化纯工具（零重复信息、跨源友好）

const REPEAT_PROTO_PAREN_RE =
  /\s*[（(]\s*(?:ipv?[46]|v[46]|tcp|icmp|tls)(?:[\s·/_+-]+(?:ipv?[46]|v[46]|tcp|icmp|tls))*\s*[）)]\s*$/i;
const REPEAT_PROTO_TAIL_RE = /\s+(?:ipv?[46]|v[46])$/i;

/**
 * 清理目标名称中自带的重复协议/协议栈后缀：
 * 例："北京联通 (IPV4)" -> "北京联通"，"上海移动 (IPv6 TCP)" -> "上海移动"，
 * 保留主机名本身（如 "🇩🇪xTom > FRA.Grit"）不受影响。
 */
export function cleanTargetName(rawName?: string): string {
  let s = (rawName || '').trim();
  if (!s) return '';
  // 循环剥离尾部多层重复标注（如 "(IPv4) (TCP)"）
  for (let i = 0; i < 3; i++) {
    const next = s.replace(REPEAT_PROTO_PAREN_RE, '').replace(REPEAT_PROTO_TAIL_RE, '').trim();
    if (next === s) break;
    s = next;
  }
  return s || (rawName || '').trim();
}

/** 统一协议栈展示名称：ipv6 -> IPv6，其余 -> IPv4 */
export function formatFamilyLabel(family?: string): 'IPv4' | 'IPv6' {
  return String(family || '').trim().toLowerCase() === 'ipv6' ? 'IPv6' : 'IPv4';
}

/** 统一协议与协议栈胶囊文案：TCP · IPv4 / TCP · IPv6 / ICMP · IPv4 / TLS · IPv6 */
export function formatProtocolFamilyTag(protocol?: string, family?: string): string {
  const proto = String(protocol || 'tcp').trim().toUpperCase() || 'TCP';
  return `${proto} · ${formatFamilyLabel(family)}`;
}

/**
 * 构造无重复信息的图表主标题：
 * - 有源节点名时：`${sourceName} → ${cleanTarget}`（例：`🇩🇪xTom > FRA.Grit → 北京联通`）
 * - 无源节点名时：`${cleanTarget}`
 * 不再附加 `(IPV4) · TCP·v4 · 直连` 等冗余文字（协议栈由独立胶囊展示，中继仅在非直连时单独提示）。
 */
export function formatChartLineTitle(sourceName?: string, targetName?: string): string {
  const src = (sourceName || '').trim();
  const dst = cleanTargetName(targetName);
  if (src && dst) return `${src} → ${dst}`;
  return dst || src;
}

export interface CompactLegendInput {
  key: string;
  label: string;
  sourceHostId?: string;
  sourceHostName?: string;
  targetName?: string;
  protocol?: string;
  family?: string;
  routeMode?: string;
  relayHostName?: string;
  pinned?: boolean;
}

export interface CompactLegendItem {
  key: string;
  /** 精简无冗余的图例展示名（用于图表上方图例胶囊） */
  shortLabel: string;
  /** 完整无歧义名称（用于 Tooltip、hover title 与统计表格） */
  fullLabel: string;
  /** 传给 ECharts series.name 的全局唯一名称（保证 Tooltip 100% 不串线） */
  seriesName: string;
  /** 简洁副徽标（如仅在双栈/多协议混排时提示 IPv4/IPv6 或 TCP/ICMP） */
  tag?: string;
  pinned: boolean;
}

/**
 * 为同屏叠加图与延迟分布直方图生成零冗余、永不重名的紧凑图例标签：
 * - 单源场景：省略重复源节点名，仅显示干净目标名（如 "上海教育网"、"上海移动"）；
 * - 跨源场景（含固定来自不同源的曲线）：前缀展示源节点名（如 "🇩🇪xTom > FRA.Grit → 北京联通"）；
 * - 仅当同源同目标存在双栈（IPv4+IPv6）或全集混有不同协议（TCP+ICMP）时，才附加协议/协议栈区分；
 * - 仅当经过中继时才附加中继标识，直连一律不赘述。
 */
export function buildCompactLegendItems(items: ReadonlyArray<CompactLegendInput>): CompactLegendItem[] {
  const sourceSet = new Set<string>();
  const protoSet = new Set<string>();
  const targetFamilies = new Map<string, Set<string>>();

  for (const it of items) {
    const srcId = (it.sourceHostId || it.sourceHostName || '').trim();
    if (srcId) sourceSet.add(srcId);
    const p = String(it.protocol || 'tcp').trim().toLowerCase();
    if (p) protoSet.add(p);
    const fam = formatFamilyLabel(it.family);
    const pairKey = `${srcId}|${cleanTargetName(it.targetName || it.label)}`;
    let fSet = targetFamilies.get(pairKey);
    if (!fSet) {
      fSet = new Set<string>();
      targetFamilies.set(pairKey, fSet);
    }
    fSet.add(fam);
  }

  const hasMultiSource = sourceSet.size > 1;
  const hasMultiProto = protoSet.size > 1;
  const usedShort = new Map<string, number>();

  return items.map((it) => {
    const srcName = (it.sourceHostName || '').trim();
    const srcId = (it.sourceHostId || srcName).trim();
    const dstName = cleanTargetName(it.targetName || it.label);
    const fam = formatFamilyLabel(it.family);
    const proto = String(it.protocol || 'tcp').trim().toUpperCase();
    const pairKey = `${srcId}|${dstName}`;
    const needFamilyDisambig = (targetFamilies.get(pairKey)?.size || 0) > 1;
    const isRelay = it.routeMode === 'relay';

    const baseShort = hasMultiSource && srcName ? `${srcName} → ${dstName}` : dstName || it.label;
    const tagParts: string[] = [];
    if (hasMultiProto) tagParts.push(proto);
    if (needFamilyDisambig) tagParts.push(fam);
    if (isRelay) tagParts.push(it.relayHostName ? `经 ${it.relayHostName}` : '中继');
    const tag = tagParts.length > 0 ? tagParts.join(' · ') : undefined;

    const fullParts = [formatChartLineTitle(srcName, dstName) || it.label, `${proto} · ${fam}`];
    if (isRelay) fullParts.push(it.relayHostName ? `经 ${it.relayHostName}` : '中继');
    const fullLabel = fullParts.join(' · ');

    // 保障 seriesName 绝对唯一（防止 ECharts 内部按 series.name 合并冲突）
    const candidateSeries = tag ? `${baseShort} (${tag})` : baseShort;
    const prevCnt = usedShort.get(candidateSeries) || 0;
    usedShort.set(candidateSeries, prevCnt + 1);
    const seriesName = prevCnt === 0 ? candidateSeries : `${candidateSeries} #${prevCnt + 1}`;

    return {
      key: it.key,
      shortLabel: baseShort,
      fullLabel,
      seriesName,
      tag,
      pinned: Boolean(it.pinned),
    };
  });
}

/** 跨源对比时的源节点专属区分色板（高对比、明暗主题均清晰可辨） */
export const SOURCE_ACCENT_PALETTE = [
  '#38bdf8', // sky
  '#a855f7', // purple
  '#10b981', // emerald
  '#f59e0b', // amber
  '#fb7185', // rose
  '#22d3ee', // cyan
  '#6366f1', // indigo
  '#f97316', // orange
];

/**
 * 判断一组面板是否处于跨源对比状态，并为每个不同源节点稳定分配专属区分色。
 * 按源节点首次出现顺序稳定着色，保证同一源节点在延迟卡、叠图、测速卡间视觉一致。
 */
export function buildCrossSourceMeta(
  sourceIds: ReadonlyArray<string | undefined>
): { isCrossSource: boolean; sourceCount: number; colorBySourceId: Map<string, string> } {
  const colorBySourceId = new Map<string, string>();
  for (const raw of sourceIds) {
    const id = (raw || '').trim();
    if (!id || colorBySourceId.has(id)) continue;
    colorBySourceId.set(id, SOURCE_ACCENT_PALETTE[colorBySourceId.size % SOURCE_ACCENT_PALETTE.length]);
  }
  return {
    isCrossSource: colorBySourceId.size > 1,
    sourceCount: colorBySourceId.size,
    colorBySourceId,
  };
}

/**
 * 为直方图面板生成顺序无关、幂等去重的组合固定键。
 * 无论选线先后顺序如何，相同线路集合永远产出同一 pinKey。
 */
export function buildHistogramPinKey(lineKeys: ReadonlyArray<string>): string {
  const uniq = Array.from(new Set(lineKeys.map((k) => k.trim()).filter(Boolean))).sort();
  return uniq.join('||');
}

/**
 * 为已固定的直方图卡片生成清晰无冗余的默认标题：
 * - 单线：`源 → 目标`（例如 `🇩🇪xTom > FRA.Grit → 北京联通`）
 * - 同源双线：`源 · 目标1 / 目标2`
 * - 同源多线：`源 · N 条线路`
 * - 跨源多线：`跨源 M 台 · N 条线路`
 */
export function formatHistogramPinTitle(
  items: ReadonlyArray<{ sourceHostId?: string; sourceHostName?: string; targetName?: string; label?: string }>,
  fallback = '延迟分布直方图'
): string {
  if (items.length === 0) return fallback;
  if (items.length === 1) {
    const it = items[0];
    return formatChartLineTitle(it.sourceHostName, it.targetName) || it.label || fallback;
  }
  const sourceIds = new Set<string>();
  const sourceNames: string[] = [];
  for (const it of items) {
    const sid = (it.sourceHostId || it.sourceHostName || '').trim();
    if (sid && !sourceIds.has(sid)) {
      sourceIds.add(sid);
      if (it.sourceHostName?.trim()) sourceNames.push(it.sourceHostName.trim());
    }
  }
  if (sourceIds.size === 1) {
    const srcName = sourceNames[0] || '';
    if (items.length === 2) {
      const d1 = cleanTargetName(items[0].targetName || items[0].label);
      const d2 = cleanTargetName(items[1].targetName || items[1].label);
      if (srcName && d1 && d2 && d1 !== d2) return `${srcName} · ${d1} / ${d2}`;
    }
    return srcName ? `${srcName} · ${items.length} 条线路` : `${items.length} 条线路分布`;
  }
  if (sourceIds.size > 1) {
    return `跨源 ${sourceIds.size} 台 · ${items.length} 条线路`;
  }
  return `${items.length} 条线路分布`;
}

/**
 * 格式化 Agent TLS 真连接采样的冷建连与中继排队耗时拆解（供 SmokePingChart Tooltip 展示）：
 * - 仅展示 >0 的 TCP / TLS 握手耗时；
 * - 仅在 routeMode === 'relay' 且中继排队耗时 >=0 时附加中继排队参考耗时；
 * - 全无有效拆解时返回空字符串。
 */
export function formatTLSTooltipBreakdown(
  tcpConnectMs?: number | null,
  tlsHandshakeMs?: number | null,
  relayQueueMs?: number | null,
  routeMode?: string
): string {
  const fmt = (ms: number) => `${ms.toFixed(ms >= 100 ? 0 : 1)} ms`;
  const parts: string[] = [];
  if (typeof tcpConnectMs === 'number' && Number.isFinite(tcpConnectMs) && tcpConnectMs > 0) {
    parts.push(`TCP ${fmt(tcpConnectMs)}`);
  }
  if (typeof tlsHandshakeMs === 'number' && Number.isFinite(tlsHandshakeMs) && tlsHandshakeMs > 0) {
    parts.push(`TLS ${fmt(tlsHandshakeMs)}`);
  }
  if (
    routeMode === 'relay' &&
    typeof relayQueueMs === 'number' &&
    Number.isFinite(relayQueueMs) &&
    relayQueueMs >= 0
  ) {
    parts.push(`中继排队 ${fmt(relayQueueMs)}`);
  }
  return parts.join(' · ');
}




/** 构造与 3D 地球联动的全局稳定目标 key */
export function buildPublicGlobalTargetKey(t: {
  public_target_id?: string;
  target_id?: string;
  protocol?: string;
  family?: string;
}): string {
  const id = String(t.public_target_id || t.target_id || '').trim();
  const proto = String(t.protocol || '').trim().toLowerCase();
  const fam = String(t.family || 'ipv4').trim().toLowerCase();
  return `${id}|${proto}|${fam}`;
}
