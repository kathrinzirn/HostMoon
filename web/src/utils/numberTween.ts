/**
 * 高性能数值变动补间纯函数与全局共享单 rAF 调度器：
 * - 零 React 重渲染：直接写入 Text 节点或 HTMLElement.textContent
 * - 单一共享 rAF：无论同时刷新多少个指标卡片，全站仅运行 1 个 requestAnimationFrame，结束即停（0 后台空转）
 * - 智能跨单位平滑：支持 bps/Kbps/Mbps/Gbps、B/s..GB/s、B..PB、KiB..PiB、µs/ms/s、K/M/B 跨量级连续换算，不撑宽卡片
 * - 严格防误伤：自动排除日期、时钟、IPv4/IPv6/MAC、版本号、端口号、ASN、HTTP 状态码、内部 ID、相对时间与倒计时
 */

export const DEFAULT_NUMBER_TWEEN_MS = 540;
export const MAX_CONCURRENT_NUMBER_TWEENS: number =
  typeof window !== 'undefined' && window.matchMedia?.('(pointer: coarse)').matches ? 32 : 120;

export type UnitFamily = 'bit_rate' | 'byte_rate' | 'bytes_dec' | 'bytes_bin' | 'latency' | 'compact';

interface UnitDef {
  family: UnitFamily;
  factor: number;
  label: string;
}

interface UnitStep {
  factor: number;
  label: string;
}

const UNIT_LADDER: Record<UnitFamily, readonly UnitStep[]> = {
  bit_rate: [
    { factor: 1, label: 'bps' },
    { factor: 1e3, label: 'Kbps' },
    { factor: 1e6, label: 'Mbps' },
    { factor: 1e9, label: 'Gbps' },
    { factor: 1e12, label: 'Tbps' },
  ],
  byte_rate: [
    { factor: 1, label: 'B/s' },
    { factor: 1e3, label: 'KB/s' },
    { factor: 1e6, label: 'MB/s' },
    { factor: 1e9, label: 'GB/s' },
    { factor: 1e12, label: 'TB/s' },
  ],
  bytes_dec: [
    { factor: 1, label: 'B' },
    { factor: 1e3, label: 'KB' },
    { factor: 1e6, label: 'MB' },
    { factor: 1e9, label: 'GB' },
    { factor: 1e12, label: 'TB' },
    { factor: 1e15, label: 'PB' },
  ],
  bytes_bin: [
    { factor: 1, label: 'B' },
    { factor: 1024, label: 'KiB' },
    { factor: 1024 ** 2, label: 'MiB' },
    { factor: 1024 ** 3, label: 'GiB' },
    { factor: 1024 ** 4, label: 'TiB' },
    { factor: 1024 ** 5, label: 'PiB' },
  ],
  latency: [
    { factor: 1e-3, label: 'µs' },
    { factor: 1, label: 'ms' },
    { factor: 1e3, label: 's' },
  ],
  compact: [
    { factor: 1e3, label: 'K' },
    { factor: 1e6, label: 'M' },
    { factor: 1e9, label: 'G' },
  ],
};

const UNIT_LOOKUP: Record<string, UnitDef> = {
  bps: { family: 'bit_rate', factor: 1, label: 'bps' },
  Kbps: { family: 'bit_rate', factor: 1e3, label: 'Kbps' },
  kbps: { family: 'bit_rate', factor: 1e3, label: 'Kbps' },
  Mbps: { family: 'bit_rate', factor: 1e6, label: 'Mbps' },
  mbps: { family: 'bit_rate', factor: 1e6, label: 'Mbps' },
  Gbps: { family: 'bit_rate', factor: 1e9, label: 'Gbps' },
  gbps: { family: 'bit_rate', factor: 1e9, label: 'Gbps' },
  Tbps: { family: 'bit_rate', factor: 1e12, label: 'Tbps' },
  'B/s': { family: 'byte_rate', factor: 1, label: 'B/s' },
  'KB/s': { family: 'byte_rate', factor: 1e3, label: 'KB/s' },
  'MB/s': { family: 'byte_rate', factor: 1e6, label: 'MB/s' },
  'GB/s': { family: 'byte_rate', factor: 1e9, label: 'GB/s' },
  'TB/s': { family: 'byte_rate', factor: 1e12, label: 'TB/s' },
  B: { family: 'bytes_dec', factor: 1, label: 'B' },
  KB: { family: 'bytes_dec', factor: 1e3, label: 'KB' },
  MB: { family: 'bytes_dec', factor: 1e6, label: 'MB' },
  GB: { family: 'bytes_dec', factor: 1e9, label: 'GB' },
  TB: { family: 'bytes_dec', factor: 1e12, label: 'TB' },
  PB: { family: 'bytes_dec', factor: 1e15, label: 'PB' },
  KiB: { family: 'bytes_bin', factor: 1024, label: 'KiB' },
  MiB: { family: 'bytes_bin', factor: 1024 ** 2, label: 'MiB' },
  GiB: { family: 'bytes_bin', factor: 1024 ** 3, label: 'GiB' },
  TiB: { family: 'bytes_bin', factor: 1024 ** 4, label: 'TiB' },
  PiB: { family: 'bytes_bin', factor: 1024 ** 5, label: 'PiB' },
  us: { family: 'latency', factor: 1e-3, label: 'µs' },
  'µs': { family: 'latency', factor: 1e-3, label: 'µs' },
  ms: { family: 'latency', factor: 1, label: 'ms' },
  s: { family: 'latency', factor: 1e3, label: 's' },
  K: { family: 'compact', factor: 1e3, label: 'K' },
  M: { family: 'compact', factor: 1e6, label: 'M' },
};

// 匹配独立数值（排除紧贴字母/下划线/冒号前缀如 P95/IPv4/:443/v1，排除字母-数字线路代号如 Arelion-163），
// 并可选捕获紧随其后的已知物理单位（排除紧跟其它字母如 24h/30d/3m/95th）。
const TOKEN_RE =
  /(?<![A-Za-z0-9_:])([+-]?)(?:(?:\d{1,3}(?:,\d{3})+)|\d+)(?:\.\d+)?(\s*)(Tbps|Gbps|Mbps|Kbps|gbps|mbps|kbps|bps|TB\/s|GB\/s|MB\/s|KB\/s|B\/s|PiB|TiB|GiB|MiB|KiB|PB|TB|GB|MB|KB|ms|µs|us|s|B|K|M)?(?![A-Za-z0-9_/])/g;

const RE_DATE = /\b\d{4}[-/年.]\d{1,2}[-/月.]\d{1,2}/;
const RE_MONTH_TIME = /\b\d{1,2}[-/]\d{1,2}\s+\d{1,2}:\d{2}/;
const RE_CLOCK = /\b\d{1,2}:\d{2}(?::\d{2})?\b/;
const RE_IPV4 = /\b\d{1,3}(?:\.\d{1,3}){3}(?:\/\d{1,2})?\b/;
const RE_IPV6 = /[0-9a-fA-F]{0,4}:[0-9a-fA-F]{0,4}:[0-9a-fA-F:]+/;
const RE_MAC = /\b[0-9a-fA-F]{2}(?::[0-9a-fA-F]{2}){5}\b/;
const RE_SEMVER = /\bv?\d+\.\d+\.\d+/i;
const RE_PORT_ONLY = /^:\d{1,5}$/;
const RE_ASN = /\bAS\d+\b/i;
const RE_HTTP_STATUS = /\bHTTP\s*\d{3}\b/i;
const RE_HEX = /\b0x[0-9a-fA-F]+\b/;
const RE_INTERNAL_ID = /\b(?:host|inc|run|inst|fld|svc|tok|rule|grant|job|case|key|id)_[a-zA-Z0-9_-]+/i;
const RE_REL_TIME = /\d+\s*(?:秒|分钟|小时|天|周|个月|年)[前后]/;
const RE_UPTIME = /(?:^|\s)(?:Up\s+)?(?:\d+d\s+\d+h|\d+h\s+\d+m|\d+m\s+\d+s)(?:\s|$)/;
const RE_PAGE_NUM = /^第\s*\d+(?:\s*\/\s*\d+)?\s*页$/;
const RE_HASH_LONG = /\b[0-9a-f]{8,}\b/i;
const RE_CPU_CORES = /^\d+\s*(?:核|v?CPU|cores?)$/i;
const RE_STEP_HOP = /^#\d+$|^\d+\s*跳$/;

const PLACEHOLDER_TOKENS = new Set([
  '—',
  '-',
  '--',
  'N/A',
  'n/a',
  '超时',
  '中断',
  '不可用',
  '等待中',
  '探测中',
  '未测',
  // hm:if network
  '测速中...',
  // hm:end
  '加载中',
  '加载中...',
  '无数据',
  'ICMP 不可用',
]);

/** 判断文本是否为日期/时间/IP/版本号/端口/ASN/相对时间等不应做数字补间的非指标文案 */
export function isSkippedNumericText(text: string): boolean {
  if (!text) return true;
  if (text.length > 72 || text.includes('\n') || text.includes('\r')) return true;
  const trimmed = text.trim();
  if (!trimmed || !/\d/.test(trimmed)) return true;
  if (
    RE_DATE.test(trimmed) ||
    RE_MONTH_TIME.test(trimmed) ||
    RE_CLOCK.test(trimmed) ||
    RE_IPV4.test(trimmed) ||
    RE_IPV6.test(trimmed) ||
    RE_MAC.test(trimmed) ||
    RE_SEMVER.test(trimmed) ||
    RE_PORT_ONLY.test(trimmed) ||
    RE_ASN.test(trimmed) ||
    RE_HTTP_STATUS.test(trimmed) ||
    RE_HEX.test(trimmed) ||
    RE_INTERNAL_ID.test(trimmed) ||
    RE_REL_TIME.test(trimmed) ||
    RE_UPTIME.test(trimmed) ||
    RE_PAGE_NUM.test(trimmed) ||
    RE_HASH_LONG.test(trimmed) ||
    RE_CPU_CORES.test(trimmed) ||
    RE_STEP_HOP.test(trimmed)
  ) {
    return true;
  }
  return false;
}

/** 判断父容器短文本上下文是否属于相对时间、端口、IP、日期或版本号（拦截 React 拆分的相邻 Text 节点） */
export function isSkippedNumericContext(parentText: string | null | undefined): boolean {
  if (!parentText) return false;
  if (parentText.length > 56 || parentText.includes('\n')) return false;
  const trimmed = parentText.trim();
  if (!trimmed) return false;
  return (
    RE_REL_TIME.test(trimmed) ||
    RE_DATE.test(trimmed) ||
    RE_MONTH_TIME.test(trimmed) ||
    RE_CLOCK.test(trimmed) ||
    RE_IPV4.test(trimmed) ||
    RE_IPV6.test(trimmed) ||
    RE_MAC.test(trimmed) ||
    RE_SEMVER.test(trimmed) ||
    RE_PORT_ONLY.test(trimmed) ||
    RE_ASN.test(trimmed) ||
    RE_HTTP_STATUS.test(trimmed) ||
    RE_UPTIME.test(trimmed) ||
    RE_PAGE_NUM.test(trimmed)
  );
}

/** 判断是否为「占位符/状态词 ↔ 真实数值」切换（不滚数字，但适合播放轻柔微亮淡入） */
export function isSoftRevealTransition(prevText: string, nextText: string): boolean {
  const a = prevText.trim();
  const b = nextText.trim();
  if (!a || !b || a === b) return false;
  if (a.length > 40 || b.length > 40) return false;
  const aPlaceholder = PLACEHOLDER_TOKENS.has(a);
  const bPlaceholder = PLACEHOLDER_TOKENS.has(b);
  if (aPlaceholder && !bPlaceholder && !isSkippedNumericText(b)) return true;
  if (bPlaceholder && !aPlaceholder && !isSkippedNumericText(a)) return true;
  return false;
}

interface ParsedToken {
  value: number;
  decimals: number;
  useGrouping: boolean;
  explicitPlus: boolean;
  unitSpace: string;
  unitRaw: string;
  unitDef: UnitDef | null;
  rawNumber: string;
}

interface ParsedText {
  statics: string[];
  tokens: ParsedToken[];
}

function parseNumericTokens(text: string): ParsedText | null {
  TOKEN_RE.lastIndex = 0;
  const statics: string[] = [];
  const tokens: ParsedToken[] = [];
  let cursor = 0;
  let m: RegExpExecArray | null;

  while ((m = TOKEN_RE.exec(text)) !== null) {
    const full = m[0];
    const sign = m[1] || '';
    const space = m[2] || '';
    const unitRaw = m[3] || '';
    const start = m.index;

    // 排除「字母/数字-数字」线路或型号代号（例如 Arelion-163、CUP-9929、SHA-4837）被误判为负数或独立指标
    if (sign === '-' && start > 0 && /[A-Za-z0-9_]/.test(text[start - 1])) {
      continue;
    }
    if (!sign && start >= 2 && text[start - 1] === '-' && /[A-Za-z0-9_]/.test(text[start - 2])) {
      continue;
    }
    // 排除紧随小数点后的片段（如 .163）
    if (start > 0 && text[start - 1] === '.') {
      continue;
    }

    const numPart = full.slice(0, full.length - space.length - unitRaw.length);
    const cleaned = numPart.replace(/,/g, '');
    const value = Number(cleaned);
    if (!Number.isFinite(value)) continue;

    // 单字母 compact 单位 K/M 若前有空格（如 "12 M" 非 "12M"），仅当无空格时视为 compact 缩写，避免误伤普通字母
    let resolvedUnitRaw = unitRaw;
    let resolvedSpace = space;
    let unitDef: UnitDef | null = null;
    if (unitRaw) {
      const def = UNIT_LOOKUP[unitRaw] ?? null;
      if (def && def.family === 'compact' && space.length > 0) {
        resolvedUnitRaw = '';
        resolvedSpace = '';
      } else if (def) {
        unitDef = def;
      }
    }

    const consumedEnd = start + numPart.length + resolvedSpace.length + resolvedUnitRaw.length;
    const dotIdx = cleaned.indexOf('.');
    const decimals = dotIdx >= 0 ? cleaned.length - dotIdx - 1 : 0;
    const useGrouping = numPart.includes(',');
    const explicitPlus = sign === '+';

    statics.push(text.slice(cursor, start));
    tokens.push({
      value,
      decimals,
      useGrouping,
      explicitPlus,
      unitSpace: resolvedSpace,
      unitRaw: resolvedUnitRaw,
      unitDef,
      rawNumber: numPart,
    });
    cursor = consumedEnd;
    TOKEN_RE.lastIndex = consumedEnd;

    if (tokens.length > 4) return null;
  }

  if (tokens.length === 0) return null;
  statics.push(text.slice(cursor));
  return { statics, tokens };
}

function resolveCompatibleFamily(a: UnitDef | null, b: UnitDef | null): UnitFamily | null {
  if (!a || !b) return null;
  if (a.family === b.family) return a.family;
  // "B" 同时兼容十进制 KB/MB/GB/TB 与二进制 KiB/MiB/GiB/TiB
  if (a.label === 'B' && b.family === 'bytes_bin') return 'bytes_bin';
  if (b.label === 'B' && a.family === 'bytes_bin') return 'bytes_bin';
  return null;
}

function formatNumberPlain(
  val: number,
  decimals: number,
  useGrouping: boolean,
  explicitPlus: boolean
): string {
  const safeVal = Math.abs(val) < 1e-9 ? 0 : val;
  const fixed = decimals > 0 ? safeVal.toFixed(decimals) : String(Math.round(safeVal));
  const negative = fixed.startsWith('-');
  const body = negative ? fixed.slice(1) : fixed;
  let formattedBody = body;
  if (useGrouping) {
    const dot = body.indexOf('.');
    const intPart = dot >= 0 ? body.slice(0, dot) : body;
    const fracPart = dot >= 0 ? body.slice(dot) : '';
    formattedBody = intPart.replace(/\B(?=(\d{3})+(?!\d))/g, ',') + fracPart;
  }
  if (negative) return `-${formattedBody}`;
  if (explicitPlus && safeVal > 0) return `+${formattedBody}`;
  return formattedBody;
}

function formatAdaptiveUnit(
  baseValue: number,
  family: UnitFamily,
  unitSpace: string,
  explicitPlus: boolean,
  useGrouping: boolean,
  targetDecimals: number
): string {
  const ladder = UNIT_LADDER[family];
  const sign = baseValue < 0 ? '-' : explicitPlus && baseValue > 0 ? '+' : '';
  const abs = Math.abs(baseValue);

  if (abs < 1e-9) {
    return `0${unitSpace}${ladder[0].label}`;
  }

  let stepIdx = 0;
  for (let i = ladder.length - 1; i >= 0; i -= 1) {
    if (abs >= ladder[i].factor) {
      stepIdx = i;
      break;
    }
  }
  const step = ladder[stepIdx];
  const scaled = abs / step.factor;

  let dec = targetDecimals;
  if (family === 'bytes_dec' || family === 'bytes_bin') {
    dec = stepIdx === 0 ? 0 : scaled >= 100 ? 0 : scaled >= 10 ? 1 : 2;
  } else if (family === 'bit_rate' || family === 'byte_rate') {
    dec = stepIdx === 0 ? 0 : scaled >= 100 ? 0 : 1;
  } else if (family === 'latency') {
    dec = step.label === 's' ? 2 : scaled >= 100 ? 0 : 1;
  } else if (family === 'compact') {
    dec = scaled >= 100 ? 0 : scaled >= 10 ? 1 : 2;
  }

  const numStr = formatNumberPlain(scaled, dec, useGrouping, false);
  return `${sign}${numStr}${unitSpace}${step.label}`;
}

export interface TweenTokenSegment {
  changed: boolean;
  /** 静态原样文本（changed === false 时使用） */
  staticText: string;
  /** 同单位插值起点/终点；跨单位自适应模式下为物理基础单位值 */
  from: number;
  to: number;
  adaptiveFamily: UnitFamily | null;
  decimals: number;
  useGrouping: boolean;
  explicitPlus: boolean;
  unitSpace: string;
  unitRaw: string;
}

export interface TextTweenPlan {
  statics: string[];
  segments: TweenTokenSegment[];
  targetText: string;
  direction: 'up' | 'down' | 'neutral';
}

/** 规划两个文本之间的数值补间方案；若结构不兼容、无变化或命中排除规则则返回 null */
export function planTextTween(prevText: string, nextText: string): TextTweenPlan | null {
  if (prevText === nextText) return null;
  if (isSkippedNumericText(prevText) || isSkippedNumericText(nextText)) return null;

  const a = parseNumericTokens(prevText);
  const b = parseNumericTokens(nextText);
  if (!a || !b) return null;
  if (a.tokens.length !== b.tokens.length) return null;

  for (let i = 0; i < a.statics.length; i += 1) {
    if (a.statics[i] !== b.statics[i]) return null;
  }

  const segments: TweenTokenSegment[] = [];
  let anyChanged = false;
  let primaryDelta = 0;

  for (let i = 0; i < b.tokens.length; i += 1) {
    const ta = a.tokens[i];
    const tb = b.tokens[i];

    // 同单位（或均无单位）
    if (ta.unitRaw === tb.unitRaw) {
      const delta = tb.value - ta.value;
      if (Math.abs(delta) > 1e-6) {
        anyChanged = true;
        if (primaryDelta === 0) primaryDelta = delta;
        segments.push({
          changed: true,
          staticText: '',
          from: ta.value,
          to: tb.value,
          adaptiveFamily: null,
          decimals: tb.decimals,
          useGrouping: tb.useGrouping,
          explicitPlus: tb.explicitPlus,
          unitSpace: tb.unitSpace,
          unitRaw: tb.unitRaw,
        });
      } else {
        segments.push({
          changed: false,
          staticText: `${tb.rawNumber}${tb.unitSpace}${tb.unitRaw}`,
          from: tb.value,
          to: tb.value,
          adaptiveFamily: null,
          decimals: tb.decimals,
          useGrouping: tb.useGrouping,
          explicitPlus: tb.explicitPlus,
          unitSpace: tb.unitSpace,
          unitRaw: tb.unitRaw,
        });
      }
      continue;
    }

    // 跨单位：必须属于兼容物理单位家族（如 Kbps ↔ Mbps、MB ↔ GB、B ↔ GiB、ms ↔ s、K ↔ M）
    const fam = resolveCompatibleFamily(ta.unitDef, tb.unitDef);
    if (!fam || !ta.unitDef || !tb.unitDef) return null;

    const fromBase = ta.value * ta.unitDef.factor;
    const toBase = tb.value * tb.unitDef.factor;
    const baseDelta = toBase - fromBase;
    if (Math.abs(baseDelta) > 1e-9) {
      anyChanged = true;
      if (primaryDelta === 0) primaryDelta = baseDelta;
      segments.push({
        changed: true,
        staticText: '',
        from: fromBase,
        to: toBase,
        adaptiveFamily: fam,
        decimals: tb.decimals,
        useGrouping: tb.useGrouping,
        explicitPlus: tb.explicitPlus,
        unitSpace: tb.unitSpace,
        unitRaw: tb.unitRaw,
      });
    } else {
      segments.push({
        changed: false,
        staticText: `${tb.rawNumber}${tb.unitSpace}${tb.unitRaw}`,
        from: tb.value,
        to: tb.value,
        adaptiveFamily: null,
        decimals: tb.decimals,
        useGrouping: tb.useGrouping,
        explicitPlus: tb.explicitPlus,
        unitSpace: tb.unitSpace,
        unitRaw: tb.unitRaw,
      });
    }
  }

  if (!anyChanged) return null;

  return {
    statics: b.statics,
    segments,
    targetText: nextText,
    direction: primaryDelta > 0 ? 'up' : primaryDelta < 0 ? 'down' : 'neutral',
  };
}

/** Apple 风格 easeOutQuart：起步迅速响应刷新，尾段丝滑刹车落定 */
export function easeOutQuart(t: number): number {
  if (t <= 0) return 0;
  if (t >= 1) return 1;
  const inv = 1 - t;
  return 1 - inv * inv * inv * inv;
}

/** 渲染补间第 progress ∈ [0, 1] 帧字符串；progress >= 1 精确返回原始 targetText */
export function formatTweenFrame(plan: TextTweenPlan, progress: number): string {
  if (progress >= 1) return plan.targetText;
  const e = easeOutQuart(progress);
  let out = plan.statics[0];
  for (let i = 0; i < plan.segments.length; i += 1) {
    const seg = plan.segments[i];
    if (!seg.changed) {
      out += seg.staticText;
    } else {
      const cur = seg.from + (seg.to - seg.from) * e;
      if (seg.adaptiveFamily) {
        out += formatAdaptiveUnit(
          cur,
          seg.adaptiveFamily,
          seg.unitSpace,
          seg.explicitPlus,
          seg.useGrouping,
          seg.decimals
        );
      } else {
        out += `${formatNumberPlain(cur, seg.decimals, seg.useGrouping, seg.explicitPlus)}${seg.unitSpace}${seg.unitRaw}`;
      }
    }
    out += plan.statics[i + 1];
  }
  return out;
}

// MediaQueryList 会实时更新。多台节点同帧上报时复用查询，避免每个指标各建一个监听对象。
let reducedMotionQuery: MediaQueryList | undefined;
export function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false;
  reducedMotionQuery ??= window.matchMedia('(prefers-reduced-motion: reduce)');
  return reducedMotionQuery.matches;
}

// ---------------------------------------------------------------------------
// 全局共享单一 rAF 补间调度器（0 后台空转、切后台立即落定）
// ---------------------------------------------------------------------------

export interface SharedTweenHandle {
  startMs: number;
  durationMs: number;
  /** 返回 false 表示宿主已卸载，调度器自动注销 */
  onStep: (progress: number) => boolean;
  onFinish?: () => void;
}

export interface SharedTweenBatchHooks {
  onBeforeBatch?: () => void;
  onAfterBatch?: () => void;
}

const activeTweens = new Map<object, SharedTweenHandle>();
const batchHooks = new Set<SharedTweenBatchHooks>();
let sharedRafId = 0;
let visListenerBound = false;

export function registerSharedTweenBatchHooks(hooks: SharedTweenBatchHooks): () => void {
  batchHooks.add(hooks);
  return () => {
    batchHooks.delete(hooks);
  };
}

function runBeforeBatchHooks(): void {
  if (batchHooks.size === 0) return;
  for (const hooks of batchHooks) {
    try {
      hooks.onBeforeBatch?.();
    } catch {
      // 忽略批次前置回调异常
    }
  }
}

function runAfterBatchHooks(): void {
  if (batchHooks.size === 0) return;
  for (const hooks of batchHooks) {
    try {
      hooks.onAfterBatch?.();
    } catch {
      // 忽略批次后置回调异常
    }
  }
}

function flushAllTweensToEnd(): void {
  if (sharedRafId !== 0 && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(sharedRafId);
    sharedRafId = 0;
  }
  const entries = Array.from(activeTweens.entries());
  activeTweens.clear();
  if (entries.length === 0) return;
  try {
    runBeforeBatchHooks();
    for (let i = 0; i < entries.length; i += 1) {
      const [, task] = entries[i];
      try {
        task.onStep(1);
        task.onFinish?.();
      } catch {
        // 忽略已分离节点异常
      }
    }
  } finally {
    runAfterBatchHooks();
  }
}

function ensureVisibilityListener(): void {
  if (visListenerBound || typeof document === 'undefined') return;
  visListenerBound = true;
  reducedMotionQuery?.addEventListener?.('change', (event) => {
    if (event.matches) flushAllTweensToEnd();
  });
  document.addEventListener('visibilitychange', () => {
    if (document.hidden && activeTweens.size > 0) {
      flushAllTweensToEnd();
    }
  });
}

function tickSharedTweens(now: number): void {
  sharedRafId = 0;
  if (activeTweens.size === 0) return;

  if (typeof document !== 'undefined' && document.hidden) {
    flushAllTweensToEnd();
    return;
  }

  try {
    runBeforeBatchHooks();
    for (const [key, task] of activeTweens) {
      const elapsed = Math.max(0, now - task.startMs);
      const progress = task.durationMs <= 0 ? 1 : Math.min(1, elapsed / task.durationMs);
      let alive = true;
      try {
        alive = task.onStep(progress);
      } catch {
        alive = false;
      }
      if (!alive || progress >= 1) {
        activeTweens.delete(key);
        if (alive) {
          try {
            task.onFinish?.();
          } catch {
            // 忽略收尾回调异常
          }
        }
      }
    }
  } finally {
    runAfterBatchHooks();
  }

  if (activeTweens.size > 0 && typeof requestAnimationFrame === 'function') {
    sharedRafId = requestAnimationFrame(tickSharedTweens);
  }
}

export function scheduleSharedTween(
  key: object,
  durationMs: number,
  onStep: (progress: number) => boolean,
  onFinish?: () => void
): void {
  if (
    typeof requestAnimationFrame !== 'function' ||
    durationMs <= 0 ||
    prefersReducedMotion() ||
    (typeof document !== 'undefined' && document.hidden)
  ) {
    activeTweens.delete(key);
    onStep(1);
    onFinish?.();
    return;
  }

  ensureVisibilityListener();
  activeTweens.set(key, {
    startMs: performance.now(),
    durationMs,
    onStep,
    onFinish,
  });

  if (sharedRafId === 0) {
    sharedRafId = requestAnimationFrame(tickSharedTweens);
  }
}

export function cancelSharedTween(key: object): void {
  activeTweens.delete(key);
  if (activeTweens.size === 0 && sharedRafId !== 0 && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(sharedRafId);
    sharedRafId = 0;
  }
}

export function getActiveTweenCount(): number {
  return activeTweens.size;
}
