// HostMoon 内置 WebSSH & SFTP 纯函数工具：二进制帧编解码、修饰键映射、粘贴格式化、POSIX 路径与权限辅助

export const WS_FRAME_DATA = 0x00;
export const WS_FRAME_CONTROL = 0x01;
export const WS_FRAME_PING = 0x02;

export const WEBSSH_MIN_FONT_SIZE = 10;
export const WEBSSH_MAX_FONT_SIZE = 22;
export const WEBSSH_THEME_STORAGE_KEY = 'hm_webssh_theme';
export const WEBSSH_FONT_STORAGE_KEY = 'hm_webssh_font_size';
export const WEBSSH_SPLIT_STORAGE_KEY = 'hm_webssh_split_pct';
export const WEBSSH_SNIPPETS_STORAGE_KEY = 'hm_webssh_snippets';

export type WebSSHTerminalThemeId = 'midnight' | 'obsidian' | 'tokyo' | 'solarized_light';

export interface WebSSHTerminalThemeSpec {
  id: WebSSHTerminalThemeId;
  label: string;
  isLight: boolean;
  chromeBg: string;
  surfaceBg: string;
  borderColor: string;
  previewSwatches: [string, string, string];
  xterm: {
    background: string;
    foreground: string;
    cursor: string;
    cursorAccent: string;
    selectionBackground: string;
    selectionForeground?: string;
    black: string;
    red: string;
    green: string;
    yellow: string;
    blue: string;
    magenta: string;
    cyan: string;
    white: string;
    brightBlack: string;
    brightRed: string;
    brightGreen: string;
    brightYellow: string;
    brightBlue: string;
    brightMagenta: string;
    brightCyan: string;
    brightWhite: string;
  };
}

export const WEBSSH_TERMINAL_THEMES: readonly WebSSHTerminalThemeSpec[] = [
  {
    id: 'midnight',
    label: 'HostMoon 夜幕',
    isLight: false,
    chromeBg: '#0c1018',
    surfaceBg: '#090d14',
    borderColor: 'rgba(255, 255, 255, 0.1)',
    previewSwatches: ['#090d14', '#0a84ff', '#30d158'],
    xterm: {
      background: '#090d14',
      foreground: '#eef2f7',
      cursor: '#64b5ff',
      cursorAccent: '#090d14',
      selectionBackground: 'rgba(10, 132, 255, 0.36)',
      black: '#1c2230',
      red: '#ff5c6c',
      green: '#30d158',
      yellow: '#ffd60a',
      blue: '#4da3ff',
      magenta: '#bf5af2',
      cyan: '#64d2ff',
      white: '#e5e7eb',
      brightBlack: '#6b7280',
      brightRed: '#ff808c',
      brightGreen: '#5ee37d',
      brightYellow: '#ffe45e',
      brightBlue: '#80beff',
      brightMagenta: '#d48df7',
      brightCyan: '#99e2ff',
      brightWhite: '#ffffff',
    },
  },
  {
    id: 'obsidian',
    label: 'OLED 纯黑',
    isLight: false,
    chromeBg: '#08080a',
    surfaceBg: '#000000',
    borderColor: 'rgba(255, 255, 255, 0.12)',
    previewSwatches: ['#000000', '#38bdf8', '#4ade80'],
    xterm: {
      background: '#000000',
      foreground: '#f4f4f5',
      cursor: '#38bdf8',
      cursorAccent: '#000000',
      selectionBackground: 'rgba(56, 189, 248, 0.34)',
      black: '#18181b',
      red: '#f87171',
      green: '#4ade80',
      yellow: '#facc15',
      blue: '#60a5fa',
      magenta: '#c084fc',
      cyan: '#22d3ee',
      white: '#e4e4e7',
      brightBlack: '#71717a',
      brightRed: '#fca5a5',
      brightGreen: '#86efac',
      brightYellow: '#fde047',
      brightBlue: '#93c5fd',
      brightMagenta: '#d8b4fe',
      brightCyan: '#67e8f9',
      brightWhite: '#ffffff',
    },
  },
  {
    id: 'tokyo',
    label: 'Tokyo Night',
    isLight: false,
    chromeBg: '#16161e',
    surfaceBg: '#1a1b26',
    borderColor: 'rgba(192, 202, 245, 0.12)',
    previewSwatches: ['#1a1b26', '#7aa2f7', '#9ece6a'],
    xterm: {
      background: '#1a1b26',
      foreground: '#c0caf5',
      cursor: '#c0caf5',
      cursorAccent: '#1a1b26',
      selectionBackground: 'rgba(122, 162, 247, 0.34)',
      black: '#15161e',
      red: '#f7768e',
      green: '#9ece6a',
      yellow: '#e0af68',
      blue: '#7aa2f7',
      magenta: '#bb9af7',
      cyan: '#7dcfff',
      white: '#a9b1d6',
      brightBlack: '#565f89',
      brightRed: '#ff899d',
      brightGreen: '#b9f27c',
      brightYellow: '#ff9e64',
      brightBlue: '#8db0ff',
      brightMagenta: '#c7a9ff',
      brightCyan: '#b4f9f8',
      brightWhite: '#c0caf5',
    },
  },
  {
    id: 'solarized_light',
    label: '明亮纸感',
    isLight: true,
    chromeBg: '#f3f1ea',
    surfaceBg: '#fbf9f3',
    borderColor: 'rgba(15, 23, 42, 0.11)',
    previewSwatches: ['#fbf9f3', '#007aff', '#1f7a3f'],
    xterm: {
      background: '#fbf9f3',
      foreground: '#1e293b',
      cursor: '#007aff',
      cursorAccent: '#fbf9f3',
      selectionBackground: 'rgba(0, 122, 255, 0.22)',
      black: '#0f172a',
      red: '#dc2626',
      green: '#15803d',
      yellow: '#b45309',
      blue: '#0369a1',
      magenta: '#7e22ce',
      cyan: '#0e7490',
      white: '#e2e8f0',
      brightBlack: '#64748b',
      brightRed: '#ef4444',
      brightGreen: '#16a34a',
      brightYellow: '#d97706',
      brightBlue: '#0284c7',
      brightMagenta: '#9333ea',
      brightCyan: '#0891b2',
      brightWhite: '#ffffff',
    },
  },
];

export function getTerminalTheme(id: string): WebSSHTerminalThemeSpec {
  return WEBSSH_TERMINAL_THEMES.find((t) => t.id === id) ?? WEBSSH_TERMINAL_THEMES[0];
}

export interface WebSSHSnippet {
  id: string;
  label: string;
  command: string;
}

export const DEFAULT_WEBSSH_SNIPPETS: readonly WebSSHSnippet[] = [
  { id: 'sys_disk', label: '磁盘空间', command: 'df -h' },
  { id: 'sys_mem', label: '内存负载', command: 'free -h && uptime' },
  { id: 'net_ports', label: '监听端口', command: 'ss -tulpn' },
  { id: 'sys_log', label: '系统日志', command: 'journalctl -n 80 --no-pager' },
  { id: 'docker_ps', label: 'Docker 容器', command: 'docker ps -a' },
  { id: 'top_mem', label: '内存 Top 10', command: 'ps aux --sort=-%mem | head -n 11' },
];

export function clampTerminalFontSize(size: number): number {
  if (!Number.isFinite(size)) return 13;
  return Math.min(WEBSSH_MAX_FONT_SIZE, Math.max(WEBSSH_MIN_FONT_SIZE, Math.round(size)));
}

export function loadStoredTerminalTheme(storageLike?: Pick<Storage, 'getItem'> | null): WebSSHTerminalThemeId {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const raw = store?.getItem(WEBSSH_THEME_STORAGE_KEY);
    if (raw && WEBSSH_TERMINAL_THEMES.some((t) => t.id === raw)) {
      return raw as WebSSHTerminalThemeId;
    }
  } catch {
    // 忽略存储受限
  }
  return 'midnight';
}

export function saveStoredTerminalTheme(themeId: WebSSHTerminalThemeId, storageLike?: Pick<Storage, 'setItem'> | null): void {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    store?.setItem(WEBSSH_THEME_STORAGE_KEY, themeId);
  } catch {
    // 忽略存储受限
  }
}

export function loadStoredTerminalFontSize(defaultSize: number, storageLike?: Pick<Storage, 'getItem'> | null): number {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const raw = store?.getItem(WEBSSH_FONT_STORAGE_KEY);
    if (raw) {
      const n = Number(raw);
      if (Number.isFinite(n)) return clampTerminalFontSize(n);
    }
  } catch {
    // 忽略存储受限
  }
  return clampTerminalFontSize(defaultSize);
}

export function saveStoredTerminalFontSize(size: number, storageLike?: Pick<Storage, 'setItem'> | null): void {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    store?.setItem(WEBSSH_FONT_STORAGE_KEY, String(clampTerminalFontSize(size)));
  } catch {
    // 忽略存储受限
  }
}

export function loadStoredSplitPct(storageLike?: Pick<Storage, 'getItem'> | null): number {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const raw = store?.getItem(WEBSSH_SPLIT_STORAGE_KEY);
    const n = Number(raw);
    if (Number.isFinite(n) && n >= 26 && n <= 68) return Math.round(n);
  } catch {
    // 忽略存储受限
  }
  return 40;
}

export function saveStoredSplitPct(pct: number, storageLike?: Pick<Storage, 'setItem'> | null): void {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const clamped = Math.min(68, Math.max(26, Math.round(pct)));
    store?.setItem(WEBSSH_SPLIT_STORAGE_KEY, String(clamped));
  } catch {
    // 忽略存储受限
  }
}

export function loadStoredSnippets(storageLike?: Pick<Storage, 'getItem'> | null): WebSSHSnippet[] {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const raw = store?.getItem(WEBSSH_SNIPPETS_STORAGE_KEY);
    if (!raw) return [...DEFAULT_WEBSSH_SNIPPETS];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [...DEFAULT_WEBSSH_SNIPPETS];
    return parsed
      .filter((x): x is WebSSHSnippet => x && typeof x.id === 'string' && typeof x.label === 'string' && typeof x.command === 'string')
      .slice(0, 64);
  } catch {
    return [...DEFAULT_WEBSSH_SNIPPETS];
  }
}

export function saveStoredSnippets(items: readonly WebSSHSnippet[], storageLike?: Pick<Storage, 'setItem'> | null): void {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    store?.setItem(WEBSSH_SNIPPETS_STORAGE_KEY, JSON.stringify(items.slice(0, 64)));
  } catch {
    // 忽略存储受限
  }
}

const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder();

export function encodeWSInputFrame(input: string | Uint8Array): Uint8Array {
  const bytes = typeof input === 'string' ? textEncoder.encode(input) : input;
  const out = new Uint8Array(1 + bytes.length);
  out[0] = WS_FRAME_DATA;
  out.set(bytes, 1);
  return out;
}

export function encodeWSResizeFrame(cols: number, rows: number): Uint8Array {
  const payload = textEncoder.encode(JSON.stringify({ cols: Math.round(cols), rows: Math.round(rows) }));
  const out = new Uint8Array(1 + payload.length);
  out[0] = WS_FRAME_CONTROL;
  out.set(payload, 1);
  return out;
}

export function encodeWSPingFrame(clientTsMs?: number): Uint8Array {
  if (typeof clientTsMs !== 'number' || !Number.isFinite(clientTsMs)) {
    return new Uint8Array([WS_FRAME_PING]);
  }
  const out = new Uint8Array(9);
  out[0] = WS_FRAME_PING;
  const clamped = BigInt(Math.max(0, Math.floor(clientTsMs)));
  const dv = new DataView(out.buffer);
  dv.setUint32(1, Number((clamped >> 32n) & 0xffffffffn), false);
  dv.setUint32(5, Number(clamped & 0xffffffffn), false);
  return out;
}

export type DecodedWSFrame =
  | { kind: 'data'; endSeq: string; data: Uint8Array }
  | { kind: 'control'; payload: Record<string, any> }
  | { kind: 'unknown' };

export function decodeWSFrame(buffer: ArrayBuffer | Uint8Array): DecodedWSFrame {
  const view = buffer instanceof Uint8Array ? buffer : new Uint8Array(buffer);
  if (view.byteLength === 0) return { kind: 'unknown' };
  const tag = view[0];
  if (tag === WS_FRAME_DATA) {
    if (view.byteLength < 9) return { kind: 'unknown' };
    const dv = new DataView(view.buffer, view.byteOffset, view.byteLength);
    const hi = dv.getUint32(1, false);
    const lo = dv.getUint32(5, false);
    const endSeq = ((BigInt(hi) << 32n) | BigInt(lo)).toString();
    return {
      kind: 'data',
      endSeq,
      data: view.subarray(9),
    };
  }
  if (tag === WS_FRAME_CONTROL) {
    try {
      const parsed = JSON.parse(textDecoder.decode(view.subarray(1)));
      if (parsed && typeof parsed === 'object') {
        return { kind: 'control', payload: parsed as Record<string, any> };
      }
    } catch {
      return { kind: 'unknown' };
    }
  }
  return { kind: 'unknown' };
}

/**
 * 将移动端粘滞 Ctrl / Alt 修饰态应用到输入字符：
 * - Ctrl 映射标准 ASCII 控制码（a-z / @ / [ / \ / ] / ^ / _ / ? / 空格）
 * - Alt 追加 ESC (\x1b) 前缀
 */
export function applyTerminalModifiers(input: string, ctrl: boolean, alt: boolean): string {
  if (!input || (!ctrl && !alt)) return input;
  let out = input;
  if (ctrl && out.length === 1) {
    const code = out.charCodeAt(0);
    if (code >= 0x61 && code <= 0x7a) {
      out = String.fromCharCode(code - 0x60);
    } else if (code >= 0x41 && code <= 0x5a) {
      out = String.fromCharCode(code - 0x40);
    } else if (out === ' ' || out === '@' || out === '2') {
      out = '\x00';
    } else if (out === '[' || out === '3') {
      out = '\x1b';
    } else if (out === '\\' || out === '4') {
      out = '\x1c';
    } else if (out === ']' || out === '5') {
      out = '\x1d';
    } else if (out === '^' || out === '6') {
      out = '\x1e';
    } else if (out === '_' || out === '/' || out === '7') {
      out = '\x1f';
    } else if (out === '?' || out === '8') {
      out = '\x7f';
    }
  }
  if (alt && !out.startsWith('\x1b')) {
    out = '\x1b' + out;
  }
  return out;
}

export function hasMultilinePaste(text: string): boolean {
  return /[\r\n]/.test(text);
}

/** 标准化粘贴文本换行符并按需包裹 Bracketed Paste 序列（同时剥离内部伪造结束序列防注入）。 */
export function formatTerminalPaste(
  raw: string,
  opts?: { bracketed?: boolean; stripTrailingNewline?: boolean }
): string {
  let normalized = raw.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  if (opts?.stripTrailingNewline) {
    normalized = normalized.replace(/\n+$/g, '');
  }
  const forPty = normalized.replace(/\n/g, '\r');
  if (opts?.bracketed) {
    const safe = forPty.replace(/\x1b\[201~/g, '');
    return `\x1b[200~${safe}\x1b[201~`;
  }
  return forPty;
}

export function posixShellSingleQuote(raw: string): string {
  return `'${raw.replace(/'/g, `'\\''`)}'`;
}

export function joinPosixPath(dir: string, name: string): string {
  const cleanName = name.trim().replace(/^\/+/, '');
  if (!cleanName) return dir || '/';
  if (name.trim().startsWith('/')) return name.trim().replace(/\/{2,}/g, '/');
  const base = !dir || dir === '/' ? '' : dir.replace(/\/+$/, '');
  return `${base}/${cleanName}`.replace(/\/{2,}/g, '/');
}

export function splitPosixBreadcrumbs(cwd: string): Array<{ label: string; path: string }> {
  const clean = (cwd || '/').trim().replace(/\/{2,}/g, '/');
  const items: Array<{ label: string; path: string }> = [{ label: '/', path: '/' }];
  if (clean === '/' || !clean) return items;
  const parts = clean.replace(/^\/+|\/+$/g, '').split('/').filter(Boolean);
  let acc = '';
  for (const part of parts) {
    acc += `/${part}`;
    items.push({ label: part, path: acc });
  }
  return items;
}

export function formatByteSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B';
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let val = bytes / 1024;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val >= 100 ? val.toFixed(0) : val >= 10 ? val.toFixed(1) : val.toFixed(2)} ${units[idx]}`;
}

export interface PosixPermBits {
  owner: { r: boolean; w: boolean; x: boolean };
  group: { r: boolean; w: boolean; x: boolean };
  other: { r: boolean; w: boolean; x: boolean };
  special: number;
}

export function isValidOctalMode(raw: string): boolean {
  return /^[0-7]{3,4}$/.test(raw.trim());
}

export function octalToPermBits(raw: string): PosixPermBits {
  const clean = raw.trim().padStart(4, '0');
  const v = isValidOctalMode(clean) ? parseInt(clean, 8) : 0o644;
  const special = (v >> 9) & 0o7;
  const u = (v >> 6) & 0o7;
  const g = (v >> 3) & 0o7;
  const o = v & 0o7;
  return {
    special,
    owner: { r: Boolean(u & 4), w: Boolean(u & 2), x: Boolean(u & 1) },
    group: { r: Boolean(g & 4), w: Boolean(g & 2), x: Boolean(g & 1) },
    other: { r: Boolean(o & 4), w: Boolean(o & 2), x: Boolean(o & 1) },
  };
}

export function permBitsToOctal(bits: PosixPermBits): string {
  const toDigit = (p: { r: boolean; w: boolean; x: boolean }) => (p.r ? 4 : 0) + (p.w ? 2 : 0) + (p.x ? 1 : 0);
  const s = bits.special & 0o7;
  return `${s}${toDigit(bits.owner)}${toDigit(bits.group)}${toDigit(bits.other)}`;
}

/** 优先调用原生 Uint8Array.prototype.toBase64，回退时分块转换以避免调用栈溢出与多余数组拷贝。 */
export function bytesToBase64(bytes: Uint8Array): string {
  if (bytes.length === 0) return '';
  const native = (bytes as Uint8Array & { toBase64?: () => string }).toBase64?.();
  if (native !== undefined) return native;
  if (typeof btoa !== 'function') {
    return (globalThis as any).Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString('base64');
  }
  const chunkSize = 0x8000;
  const parts: string[] = [];
  for (let i = 0; i < bytes.length; i += chunkSize) {
    const sub = bytes.subarray(i, Math.min(i + chunkSize, bytes.length));
    parts.push(String.fromCharCode.apply(null, sub as unknown as number[]));
  }
  return btoa(parts.join(''));
}

export function buildWebSSHWebSocketURL(sessionId: string, afterSeq?: string): string {
  const proto = typeof window !== 'undefined' && window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  const host = typeof window !== 'undefined' ? window.location.host : 'localhost';
  const qs = afterSeq && afterSeq !== '0' ? `?after_seq=${encodeURIComponent(afterSeq)}` : '';
  return `${proto}//${host}/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/ws${qs}`;
}
