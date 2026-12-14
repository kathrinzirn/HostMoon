// 纯前端网络配色工具（零图表与组件依赖，确保游客首屏与矩阵组件可独立拆包）

// 网络监控与趋势图共用的 10 级丢包率色阶
export const LOSS_COLOR_STOPS: Array<{ label: string; maxLoss: number; color: string; lightColor?: string }> = [
  { label: '0%', maxLoss: 0, color: '#26FF00', lightColor: '#16c60c' },
  { label: '≤1%', maxLoss: 1, color: '#00F5B8', lightColor: '#00b894' },
  { label: '≤3%', maxLoss: 3, color: '#00DDEB', lightColor: '#00a8c6' },
  { label: '≤5%', maxLoss: 5, color: '#00B8FF', lightColor: '#0284c7' },
  { label: '≤10%', maxLoss: 10, color: '#0059FF', lightColor: '#1d4ed8' },
  { label: '≤15%', maxLoss: 15, color: '#5E00FF', lightColor: '#6d28d9' },
  { label: '≤20%', maxLoss: 20, color: '#7E00FF', lightColor: '#7e22ce' },
  { label: '≤50%', maxLoss: 50, color: '#DD00FF', lightColor: '#c026d3' },
  { label: '≤95%', maxLoss: 95, color: '#FF0000', lightColor: '#dc2626' },
  { label: '>95%', maxLoss: 100, color: '#A00000', lightColor: '#991b1b' },
];

export function lossRateColor(lossPct: number | null | undefined, light = false): string {
  if (lossPct === null || lossPct === undefined || !Number.isFinite(lossPct) || lossPct < 0) {
    return '#9CA3AF';
  }
  for (const stop of LOSS_COLOR_STOPS) {
    if (lossPct <= stop.maxLoss) {
      return light && stop.lightColor ? stop.lightColor : stop.color;
    }
  }
  return light ? '#991b1b' : '#A00000';
}

/** 界面文字丢包率「过高」标红阈值（%） */
export const LOSS_HIGH_THRESHOLD_PCT = 2;

/** 统一丢包率文本格式：无丢包及低丢包统一保留 1 位小数（0.0%），满丢包紧凑显示 100% */
export function formatLossPct(lossPct: number | null | undefined, decimals = 1): string {
  if (lossPct === null || lossPct === undefined || !Number.isFinite(lossPct) || lossPct < 0) {
    return '—';
  }
  if (lossPct <= 0) {
    return `${(0).toFixed(decimals)}%`;
  }
  if (lossPct >= 99.95) {
    return '100%';
  }
  return `${lossPct.toFixed(decimals)}%`;
}

/** 界面文字丢包率高可读配色：正常使用主文字色（浅色深黑/深色亮白），过高（>=2%）使用醒目红色；抑制告警时保持中性主文字色 */
export function lossTextClassName(
  lossPct: number | null | undefined,
  suppressAlert = false
): string {
  if (lossPct === null || lossPct === undefined || !Number.isFinite(lossPct) || lossPct < 0) {
    return 'text-[var(--hm-muted)]';
  }
  if (!suppressAlert && lossPct >= LOSS_HIGH_THRESHOLD_PCT) {
    return 'text-rose-400 font-semibold';
  }
  return 'text-[var(--hm-text)]';
}

/** 同屏叠加趋势图的 5 档丢包加深等级（0=无丢包，1=≤5%，2=≤15%，3=≤40%，4=>40%） */
export const OVERLAY_LOSS_TIER_LABELS = ['0%', '≤5%', '≤15%', '≤40%', '>40%'] as const;

export function getLossDepthTier(lossPct: number | null | undefined): 0 | 1 | 2 | 3 | 4 {
  if (lossPct === null || lossPct === undefined || !Number.isFinite(lossPct) || lossPct <= 0) {
    return 0;
  }
  if (lossPct <= 5) return 1;
  if (lossPct <= 15) return 2;
  if (lossPct <= 40) return 3;
  return 4;
}

export function lossDepthStrokeWidth(tier: 0 | 1 | 2 | 3 | 4): number {
  switch (tier) {
    case 1:
      return 2.0;
    case 2:
      return 2.4;
    case 3:
      return 2.8;
    case 4:
      return 3.2;
    default:
      return 1.4;
  }
}

function hexToHsl(hex: string): [number, number, number] | null {
  const clean = hex.trim().replace(/^#/, '');
  const full =
    clean.length === 3
      ? clean
          .split('')
          .map((c) => c + c)
          .join('')
      : clean;
  if (!/^[0-9a-fA-F]{6}$/.test(full)) return null;
  const r = parseInt(full.slice(0, 2), 16) / 255;
  const g = parseInt(full.slice(2, 4), 16) / 255;
  const b = parseInt(full.slice(4, 6), 16) / 255;
  const max = Math.max(r, g, b);
  const min = Math.min(r, g, b);
  const l = (max + min) / 2;
  let h = 0;
  let s = 0;
  if (max !== min) {
    const d = max - min;
    s = l > 0.5 ? d / (2 - max - min) : d / (max + min);
    switch (max) {
      case r:
        h = ((g - b) / d + (g < b ? 6 : 0)) / 6;
        break;
      case g:
        h = ((b - r) / d + 2) / 6;
        break;
      default:
        h = ((r - g) / d + 4) / 6;
        break;
    }
  }
  return [h * 360, s * 100, l * 100];
}

function hslToHex(h: number, s: number, l: number): string {
  const hn = ((h % 360) + 360) % 360;
  const sn = Math.max(0, Math.min(100, s)) / 100;
  const ln = Math.max(0, Math.min(100, l)) / 100;
  const c = (1 - Math.abs(2 * ln - 1)) * sn;
  const x = c * (1 - Math.abs(((hn / 60) % 2) - 1));
  const m = ln - c / 2;
  let r = 0;
  let g = 0;
  let b = 0;
  if (hn < 60) [r, g, b] = [c, x, 0];
  else if (hn < 120) [r, g, b] = [x, c, 0];
  else if (hn < 180) [r, g, b] = [0, c, x];
  else if (hn < 240) [r, g, b] = [0, x, c];
  else if (hn < 300) [r, g, b] = [x, 0, c];
  else [r, g, b] = [c, 0, x];
  const toByte = (v: number) => Math.round((v + m) * 255).toString(16).padStart(2, '0');
  return `#${toByte(r)}${toByte(g)}${toByte(b)}`;
}

/**
 * 在曲线各自的基准色系上按该时点丢包率逐级加深（不改色相、确保多线归属清晰可辨）：
 * - 0% 丢包保持原基准色；
 * - 浅色模式大幅沉降亮度（直至浓墨深色），在白底上对比度随丢包加重递增；
 * - 深色模式同步拉高饱和并适度沉降（配合加粗与微光晕），兼顾“加深加重”观感与深底辨识度。
 */
export function darkenColorForLoss(
  baseHex: string,
  lossPct: number | null | undefined,
  light = false
): string {
  const tier = getLossDepthTier(lossPct);
  if (tier === 0) return baseHex;
  const hsl = hexToHsl(baseHex);
  if (!hsl) return baseHex;
  const [h, s, l] = hsl;
  if (light) {
    const factors = [1, 0.72, 0.54, 0.38, 0.22] as const;
    const floors = [0, 36, 26, 18, 11] as const;
    const satBoost = [0, 8, 12, 15, 16] as const;
    const nextL = Math.max(floors[tier], Math.min(l - 6 * tier, l * factors[tier]));
    const nextS = Math.min(100, s + satBoost[tier]);
    return hslToHex(h, nextS, nextL);
  }
  const factors = [1, 0.78, 0.64, 0.52, 0.4] as const;
  const floors = [0, 42, 34, 27, 21] as const;
  const satBoost = [0, 10, 14, 18, 20] as const;
  const nextL = Math.max(floors[tier], Math.min(l - 5 * tier, l * factors[tier]));
  const nextS = Math.min(100, s + satBoost[tier]);
  return hslToHex(h, nextS, nextL);
}

/** 为指定基准色生成 0~4 级丢包色阶数组 */
export function buildLossDepthRamp(baseHex: string, light = false): [string, string, string, string, string] {
  return [
    baseHex,
    darkenColorForLoss(baseHex, 3, light),
    darkenColorForLoss(baseHex, 10, light),
    darkenColorForLoss(baseHex, 25, light),
    darkenColorForLoss(baseHex, 80, light),
  ];
}

const TIER1_PREFIXES = [
  'TATA', 'NTT', 'ARELION', 'TELIA', 'LUMEN', 'COGENT', 'GTT', 'HE', 'PCCW', 'SPARKLE',
  'ZAYO', 'ORANGE', 'DTAG', 'SPRINT', 'AT&T', 'VERIZON', 'IIJ', 'SOFTBANK',
  'KDDI', 'KT', 'RETN', 'TELSTRA', 'SINGTEL', 'VODAFONE', 'BHARTI', 'SUPERONLINE',
];

function isTier1Label(lblUpper: string): boolean {
  for (const p of TIER1_PREFIXES) {
    if (lblUpper === p || lblUpper.startsWith(p + '-')) {
      return true;
    }
  }
  return false;
}

/** 统一的中国四网与国际 Tier-1 线路三档配色：精品金色 / 运营商普通优化蓝色 / Tier-1 与未知灰色 */
export function routeBadgeClass(label?: string, tier?: string): string {
  const lbl = (label || '').trim().toUpperCase();
  if (tier === 'transit' || isTier1Label(lbl)) {
    return 'hm-chip-neutral';
  }
  if (
    lbl === 'CTGGIA' ||
    lbl === 'CTG-GIA' ||
    lbl.startsWith('CN2 GIA') ||
    lbl.startsWith('CMIN2') ||
    lbl.includes('CMIN2') ||
    lbl.startsWith('CUP') ||
    lbl.includes('9929') ||
    tier === 'premium'
  ) {
    return 'bg-amber-500/15 text-amber-300 border-amber-500/40';
  }
  if (
    tier === 'direct' ||
    lbl.startsWith('CTG-') ||
    lbl.startsWith('CUG') ||
    lbl === 'CMI' ||
    lbl.startsWith('CN2 GT') ||
    lbl === '163' ||
    lbl === '4837' ||
    lbl === 'CMNET' ||
    lbl === 'CERNET' ||
    lbl === 'CERNET2'
  ) {
    return 'bg-sky-500/15 text-sky-300 border-sky-500/40';
  }
  return 'hm-chip-neutral';
}

const PREMIUM_ASNS = new Set(['4809', '58807', '9929', '23764', '64079', '10099']);
const DIRECT_DOMESTIC_ASNS = new Set([
  '4134', '4837', '9808', '58453', '4538', '24348',
  '4808', '4811', '4812', '4813', '4816', '4847', '17621', '17622', '17623',
  '56040', '56041', '56042', '56044', '56046', '56047', '56048',
]);

/**
 * 路由跳点 AS 编号三档字体着色：
 * - 精品网及国际精品跨境骨干（CN2 / CMIN2 / 9929 / CTG[AS23764, AS64079] / CUG[AS10099]）：金色
 *   （注意：整条线路标签 `routeBadgeClass` 中 `CTG-163`、`CUG-4837` 仍保持蓝色直连色）
 * - 国内普通骨干及常规直连网（163 / 4837 / CMNET / CMI / CERNET 等）：蓝色
 * - 其他国际或第三方运营商：黑色（浅色模式深黑 / 深色模式默认高对比度主文字色）
 */
export type HopTier = 'premium' | 'direct';

export function hopAsnTier(asn?: string, tag?: string): HopTier | undefined {
  const num = String(asn || '')
    .trim()
    .toUpperCase()
    .replace(/^AS/, '');
  const t = String(tag || '').trim().toUpperCase();

  if (
    t === 'CN2' ||
    t === 'CN2 GIA' ||
    t === 'CMIN2' ||
    t === '9929' ||
    t === 'CTG' ||
    t === 'CTGGIA' ||
    t === 'CTG-GIA' ||
    t === '10099' ||
    t === 'CUG' ||
    t === 'CUP' ||
    PREMIUM_ASNS.has(num)
  ) {
    return 'premium';
  }

  if (
    t === 'CMI' ||
    t === '163' ||
    t === '4837' ||
    t === 'CMNET' ||
    t === 'CERNET' ||
    t === 'CERNET2' ||
    DIRECT_DOMESTIC_ASNS.has(num)
  ) {
    return 'direct';
  }
}

export function hopAsnTextClass(asn?: string, tag?: string): string {
  const tier = hopAsnTier(asn, tag);
  if (tier === 'premium') return 'text-amber-400';
  if (tier === 'direct') return 'text-sky-400';
  return 'text-[var(--hm-text)]';
}

/**
 * 路由逐跳高亮标签胶囊三档配色（与 `hopAsnTextClass` 保持一致）：
 * - 精品网（CN2 / CMIN2 / 9929 / CTG / 10099 / CUG）：琥珀金色
 * - 国内普通骨干及常规直连网（CMI / 163 / 4837 / CMNET / CERNET / CERNET2）：蓝色
 * - 其他国际 Tier-1 / IXP：中性灰色
 */
export function hopTagClass(tag?: string): string {
  const t = String(tag || '').trim().toUpperCase();
  if (!t) return '';
  if (t === 'CN2' || t === 'CMIN2' || t === '9929' || t === 'CTG' || t === '10099' || t === 'CUG') {
    return 'bg-[#FF9500]/14 text-[#B25000] border-[#FF9500]/32 dark:bg-[#FF9F0A]/16 dark:text-[#FF9F0A] dark:border-[#FF9F0A]/36';
  }
  if (
    t === 'CMI' ||
    t === '163' ||
    t === '4837' ||
    t === 'CMNET' ||
    t === 'CERNET' ||
    t === 'CERNET2'
  ) {
    return 'bg-[#007AFF]/12 text-[#0066D6] border-[#007AFF]/28 dark:bg-[#0A84FF]/18 dark:text-[#64B5FF] dark:border-[#0A84FF]/34';
  }
  return 'hm-chip-neutral';
}

/**
 * 判断一条路由追踪记录是否发生了真实的线路主标注变动。
 * 排除 changed_from 为空、追踪失败以及 changed_from 与 route_label 相同（如 "4837 → 4837"）的无变动记录。
 */
export function hasMeaningfulRouteChange(
  changedFrom?: string,
  routeLabel?: string,
  success = true
): boolean {
  if (!success) return false;
  const from = (changedFrom || '').trim();
  const curr = (routeLabel || '').trim();
  if (!from || !curr) return false;
  return from.toLowerCase() !== curr.toLowerCase();
}

/** 规范化历史品牌名（Telia -> Arelion） */
export function normalizeCarrierNames(text?: string): string {
  if (!text) return '';
  return text.replace(/\bTelia\b/gi, 'Arelion');
}

/**
 * 构建用于路由详情提示的完整路径（如 "NTT → Arelion → 4837"）：
 * 优先使用后端基于完整跳点计算的 route_path，其次兜底解析 route_signature，最后回退 route_label。
 */
export function formatFullRoutePath(
  routePath?: string,
  routeSignature?: string,
  routeLabel?: string
): string {
  const rp = normalizeCarrierNames((routePath || '').trim());
  if (rp) return rp;
  const sig = normalizeCarrierNames((routeSignature || '').trim());
  const sep = sig.indexOf('|');
  if (sep >= 0 && sep + 1 < sig.length) {
    const rawTokens = sig
      .slice(sep + 1)
      .split('>')
      .map((s) => s.trim())
      .filter(Boolean);
    const dedup: string[] = [];
    for (const t of rawTokens) {
      if (dedup.length === 0 || dedup[dedup.length - 1].toLowerCase() !== t.toLowerCase()) {
        dedup.push(t);
      }
    }
    if (dedup.length > 0) return dedup.join(' → ');
  }
  return normalizeCarrierNames((routeLabel || '').trim());
}
