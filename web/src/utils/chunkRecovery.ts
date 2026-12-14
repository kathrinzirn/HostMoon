/**
 * 动态模块（Vite code-splitting chunk）加载失败自愈与长驻页面版本漂移检测。
 *
 * 覆盖场景：
 * 1. 标签页长时间静置期间服务端发版，旧入口 JS 请求已被替换的哈希 chunk（404）；
 * 2. 设备休眠唤醒或网络瞬断导致动态 import() 首次拉取失败；
 * 3. 前置访问控制会话过期导致资源请求被 302 跳转（opaqueredirect）；
 * 4. Safari / 移动端从 bfcache 恢复旧页面（pageshow.persisted）。
 */

export interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export interface ChunkReloadRecord {
  ts: number;
  windowStart: number;
  count: number;
  entry: string;
}

export interface PendingNavState {
  nav: string;
  hostId: string | null;
  ts: number;
}

export type ServerBuildProbeStatus = 'current' | 'outdated' | 'reload-required' | 'unknown';

const RELOAD_STORAGE_KEY = 'hm_chunk_reload_v1';
const PENDING_NAV_STORAGE_KEY = 'hm_pending_nav_v1';
const RELOAD_COOLDOWN_MS = 20_000;
const RELOAD_WINDOW_MS = 120_000;
const MAX_RELOADS_PER_WINDOW = 2;
const PENDING_NAV_TTL_MS = 30_000;
const HIDDEN_PROBE_MIN_MS = 60_000;
const PROBE_COOLDOWN_MS = 15_000;
const PROBE_TIMEOUT_MS = 4_000;
const RELOAD_SETTLE_TIMEOUT_MS = 4_000;
const ENTRY_SCRIPT_RE = /(?:^|["'(=/\s])(assets\/index-[A-Za-z0-9_-]+\.js)(?:[?#"'&\s>]|$)/;

const STRICT_CHUNK_ERROR_PATTERNS: readonly RegExp[] = [
  /failed to fetch dynamically imported module/i,
  /error loading dynamically imported module/i,
  /importing a module script failed/i,
  /failed to load module script/i,
  /unable to preload css/i,
  /loading (?:css )?chunk [\w-]+ failed/i,
  /chunkloaderror/i,
  /dynamically imported module/i,
  /expected a javascript(?:-or-wasm)? module script/i,
];

const GENERIC_NETWORK_PATTERNS: readonly RegExp[] = [
  /^load failed$/i,
  /^failed to fetch$/i,
  /networkerror when attempting to fetch resource/i,
  /the internet connection appears to be offline/i,
];

let installed = false;
let reloadInFlight = false;
let serverBuildOutdated = false;
let hiddenSinceMs: number | null = null;
let lastProbeAtMs = 0;
let inflightProbe: Promise<ServerBuildProbeStatus> | null = null;
let currentNavSnapshot: { nav: string; hostId: string | null } = { nav: 'overview', hostId: null };
let lazyRetryEpoch = 0;

function getSessionStorageSafe(): StorageLike | null {
  try {
    if (typeof window === 'undefined' || !window.sessionStorage) return null;
    return window.sessionStorage;
  } catch {
    return null;
  }
}

export function getLazyRetryEpoch(): number {
  return lazyRetryEpoch;
}

export function bumpLazyRetryEpoch(): number {
  lazyRetryEpoch += 1;
  return lazyRetryEpoch;
}

function collectErrorStrings(err: unknown, depth = 0, out: string[] = []): string[] {
  if (err == null || depth > 3) return out;
  if (typeof err === 'string') {
    if (err.trim()) out.push(err.trim());
    return out;
  }
  if (typeof err === 'object') {
    const rec = err as { name?: unknown; message?: unknown; cause?: unknown; reason?: unknown };
    if (typeof rec.name === 'string' && rec.name.trim()) out.push(rec.name.trim());
    if (typeof rec.message === 'string' && rec.message.trim()) out.push(rec.message.trim());
    if (rec.cause !== undefined && rec.cause !== err) collectErrorStrings(rec.cause, depth + 1, out);
    if (rec.reason !== undefined && rec.reason !== err) collectErrorStrings(rec.reason, depth + 1, out);
  }
  return out;
}

/**
 * 判断异常是否属于动态模块 / CSS 预加载失败。
 * 默认仅匹配明确的模块加载报错，避免误判普通组件渲染 TypeError；
 * 在动态 import() 包装器内部可开启 includeGenericNetwork 捕获 Safari/Firefox 瞬断文案。
 */
const markedChunkErrors = new WeakSet<object>();

export function markAsChunkLoadError(err: unknown): void {
  if (err !== null && (typeof err === 'object' || typeof err === 'function')) {
    markedChunkErrors.add(err as object);
  }
}

export function isChunkLoadError(
  err: unknown,
  options: { includeGenericNetwork?: boolean } = {},
): boolean {
  if (err !== null && (typeof err === 'object' || typeof err === 'function') && markedChunkErrors.has(err as object)) {
    return true;
  }
  const parts = collectErrorStrings(err);
  if (parts.length === 0) return false;
  for (const text of parts) {
    if (STRICT_CHUNK_ERROR_PATTERNS.some((re) => re.test(text))) {
      return true;
    }
    if (options.includeGenericNetwork && GENERIC_NETWORK_PATTERNS.some((re) => re.test(text))) {
      return true;
    }
  }
  return false;
}

export function extractEntryScriptSrc(htmlOrUrl: string): string {
  if (!htmlOrUrl) return '';
  const m = ENTRY_SCRIPT_RE.exec(htmlOrUrl);
  return m ? m[1] : '';
}

export function getCurrentEntryScript(): string {
  if (typeof document === 'undefined') return '';
  const scripts = document.querySelectorAll<HTMLScriptElement>('script[type="module"][src]');
  for (const s of scripts) {
    const hit = extractEntryScriptSrc(s.getAttribute('src') || s.src || '');
    if (hit) return hit;
  }
  return '';
}

function readReloadRecord(storage: StorageLike | null): ChunkReloadRecord | null {
  if (!storage) return null;
  try {
    const raw = storage.getItem(RELOAD_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<ChunkReloadRecord>;
    if (
      typeof parsed.ts !== 'number' ||
      typeof parsed.windowStart !== 'number' ||
      typeof parsed.count !== 'number' ||
      typeof parsed.entry !== 'string'
    ) {
      return null;
    }
    return {
      ts: parsed.ts,
      windowStart: parsed.windowStart,
      count: parsed.count,
      entry: parsed.entry,
    };
  } catch {
    return null;
  }
}

export function clearStaleChunkReloadMark(storage: StorageLike | null, currentEntry: string): void {
  if (!storage || !currentEntry) return;
  const rec = readReloadRecord(storage);
  if (rec && rec.entry && rec.entry !== currentEntry) {
    try {
      storage.removeItem(RELOAD_STORAGE_KEY);
    } catch {
      // ignore
    }
  }
}

export function shouldAttemptChunkReload(
  storage: StorageLike | null,
  currentEntry: string,
  nowMs: number = Date.now(),
): boolean {
  if (!storage) return false;
  const rec = readReloadRecord(storage);
  if (!rec) return true;
  // 已成功切换到新入口脚本，解除历史冷却限制
  if (currentEntry && rec.entry && rec.entry !== currentEntry) {
    return true;
  }
  if (nowMs - rec.ts < RELOAD_COOLDOWN_MS) {
    return false;
  }
  if (nowMs - rec.windowStart < RELOAD_WINDOW_MS && rec.count >= MAX_RELOADS_PER_WINDOW) {
    return false;
  }
  return true;
}

export function markChunkReloadAttempt(
  storage: StorageLike | null,
  currentEntry: string,
  nowMs: number = Date.now(),
): void {
  if (!storage) return;
  const prev = readReloadRecord(storage);
  const sameWindow =
    prev !== null &&
    prev.entry === currentEntry &&
    nowMs - prev.windowStart < RELOAD_WINDOW_MS;
  const next: ChunkReloadRecord = {
    ts: nowMs,
    windowStart: sameWindow ? prev.windowStart : nowMs,
    count: sameWindow ? prev.count + 1 : 1,
    entry: currentEntry,
  };
  try {
    storage.setItem(RELOAD_STORAGE_KEY, JSON.stringify(next));
  } catch {
    // ignore
  }
}

export function setCurrentNavSnapshot(nav: string, hostId: string | null): void {
  currentNavSnapshot = { nav, hostId };
}

export function savePendingNav(
  nav: string,
  hostId: string | null,
  storage: StorageLike | null = getSessionStorageSafe(),
  nowMs: number = Date.now(),
): void {
  if (!storage || !nav) return;
  try {
    const payload: PendingNavState = { nav, hostId, ts: nowMs };
    storage.setItem(PENDING_NAV_STORAGE_KEY, JSON.stringify(payload));
  } catch {
    // ignore
  }
}

export function consumePendingNav(
  storage: StorageLike | null = getSessionStorageSafe(),
  nowMs: number = Date.now(),
): { nav: string; hostId: string | null } | null {
  if (!storage) return null;
  try {
    const raw = storage.getItem(PENDING_NAV_STORAGE_KEY);
    if (!raw) return null;
    storage.removeItem(PENDING_NAV_STORAGE_KEY);
    const parsed = JSON.parse(raw) as Partial<PendingNavState>;
    if (typeof parsed.nav !== 'string' || typeof parsed.ts !== 'number') return null;
    if (nowMs < parsed.ts || nowMs - parsed.ts > PENDING_NAV_TTL_MS) return null;
    return {
      nav: parsed.nav,
      hostId: typeof parsed.hostId === 'string' && parsed.hostId ? parsed.hostId : null,
    };
  } catch {
    return null;
  }
}

export function isServerBuildOutdated(): boolean {
  return serverBuildOutdated;
}

export async function checkServerBuildVersion(force = false): Promise<ServerBuildProbeStatus> {
  if (serverBuildOutdated) return 'outdated';
  if (typeof window === 'undefined' || typeof fetch !== 'function') return 'unknown';
  if (typeof navigator !== 'undefined' && navigator.onLine === false) return 'unknown';
  const now = Date.now();
  if (!force && now - lastProbeAtMs < PROBE_COOLDOWN_MS) return 'unknown';
  if (inflightProbe) return inflightProbe;

  lastProbeAtMs = now;
  const currentEntry = getCurrentEntryScript();
  const run = (async (): Promise<ServerBuildProbeStatus> => {
    const controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    const timer = controller ? window.setTimeout(() => controller.abort(), PROBE_TIMEOUT_MS) : 0;
    try {
      const resp = await fetch('/', {
        method: 'GET',
        cache: 'no-store',
        credentials: 'same-origin',
        redirect: 'manual',
        headers: { Accept: 'text/html' },
        signal: controller?.signal,
      });
      if (resp.type === 'opaqueredirect' || (resp.status >= 300 && resp.status < 400)) {
        return 'reload-required';
      }
      if (!resp.ok) return 'unknown';
      const ct = (resp.headers.get('content-type') || '').toLowerCase();
      if (ct && !ct.includes('text/html')) return 'unknown';
      const html = await resp.text();
      const latestEntry = extractEntryScriptSrc(html);
      if (!latestEntry || !currentEntry) return 'unknown';
      if (latestEntry !== currentEntry) {
        serverBuildOutdated = true;
        return 'outdated';
      }
      return 'current';
    } catch {
      return 'unknown';
    } finally {
      if (timer) window.clearTimeout(timer);
      inflightProbe = null;
    }
  })();

  inflightProbe = run;
  return run;
}

export function triggerChunkReload(options: {
  nav?: string;
  hostId?: string | null;
  force?: boolean;
} = {}): boolean {
  if (typeof window === 'undefined') return false;
  if (reloadInFlight) return true;
  if (!options.force && typeof navigator !== 'undefined' && navigator.onLine === false) {
    return false;
  }
  const storage = getSessionStorageSafe();
  const currentEntry = getCurrentEntryScript();
  if (!options.force && !shouldAttemptChunkReload(storage, currentEntry)) {
    return false;
  }
  reloadInFlight = true;
  const targetNav = options.nav ?? currentNavSnapshot.nav;
  const targetHostId = options.nav !== undefined ? (options.hostId ?? null) : currentNavSnapshot.hostId;
  savePendingNav(targetNav, targetHostId, storage);
  if (!options.force) {
    markChunkReloadAttempt(storage, currentEntry);
  }
  window.location.reload();
  return true;
}

function waitMs(ms: number): Promise<void> {
  return new Promise((resolve) => {
    setTimeout(resolve, ms);
  });
}

export interface LoadWithChunkRecoveryDeps {
  probeServer?: () => Promise<ServerBuildProbeStatus>;
  reload?: () => boolean;
  delay?: (ms: number) => Promise<void>;
  retryDelayMs?: number;
  reloadSettleTimeoutMs?: number;
  isOutdated?: () => boolean;
}

/**
 * 包装动态 import()：
 * - 非模块加载异常直接透传；
 * - 若已知服务端存在新版本或前置鉴权重定向，立即触发整页重载并在过渡期挂起避免闪烁错误框；
 * - 否则延迟短暂间隔重试一次以消化休眠唤醒/网络瞬断，仍失败时在冷却保护下自动重载。
 */
export async function loadWithChunkRecovery<T>(
  loader: () => Promise<T>,
  deps: LoadWithChunkRecoveryDeps = {},
): Promise<T> {
  const probeServer = deps.probeServer ?? (() => checkServerBuildVersion(true));
  const reload = deps.reload ?? (() => triggerChunkReload());
  const delay = deps.delay ?? waitMs;
  const retryDelayMs = deps.retryDelayMs ?? 350;
  const reloadSettleTimeoutMs = deps.reloadSettleTimeoutMs ?? RELOAD_SETTLE_TIMEOUT_MS;
  const isOutdated = deps.isOutdated ?? isServerBuildOutdated;

  const tryReloadOrThrow = (err: unknown): Promise<never> => {
    markAsChunkLoadError(err);
    if (reload()) {
      return new Promise<never>((_resolve, reject) => {
        setTimeout(() => {
          reloadInFlight = false;
          reject(err);
        }, reloadSettleTimeoutMs);
      });
    }
    return Promise.reject(err);
  };

  try {
    return await loader();
  } catch (firstErr) {
    if (!isChunkLoadError(firstErr, { includeGenericNetwork: true })) {
      throw firstErr;
    }
    if (isOutdated()) {
      return tryReloadOrThrow(firstErr);
    }
    const probe = await probeServer();
    if (probe === 'outdated' || probe === 'reload-required') {
      return tryReloadOrThrow(firstErr);
    }
    await delay(retryDelayMs);
    try {
      return await loader();
    } catch (secondErr) {
      if (!isChunkLoadError(secondErr, { includeGenericNetwork: true })) {
        throw secondErr;
      }
      return tryReloadOrThrow(secondErr);
    }
  }
}

export function installChunkRecovery(): void {
  if (installed || typeof window === 'undefined') return;
  installed = true;

  clearStaleChunkReloadMark(getSessionStorageSafe(), getCurrentEntryScript());

  // Vite 在 import() 抛错前先发此事件。JS 交给调用方先重试或局部降级，
  // 避免预热可选控件失败时刷新未提交的表单。CSS 已被 Vite 标记为请求过，重试 JS 不会补拉它。
  window.addEventListener('vite:preloadError', (event) => {
    const error = (event as Event & { payload?: unknown }).payload;
    markAsChunkLoadError(error);
    if (error instanceof Error && /unable to preload css/i.test(error.message) && triggerChunkReload()) {
      event.preventDefault();
    }
  });
  window.addEventListener('unhandledrejection', (event) => {
    if (markedChunkErrors.has(event.reason) && triggerChunkReload()) {
      event.preventDefault();
    }
  });

  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'hidden') {
        hiddenSinceMs = Date.now();
        return;
      }
      const hiddenFor = hiddenSinceMs === null ? 0 : Date.now() - hiddenSinceMs;
      hiddenSinceMs = null;
      if (hiddenFor >= HIDDEN_PROBE_MIN_MS) {
        void checkServerBuildVersion(false);
      }
    });
  }

  // 从浏览器 bfcache 恢复久置页面时静默检查入口版本
  window.addEventListener('pageshow', (event) => {
    if (event.persisted) {
      void checkServerBuildVersion(true);
    }
  });
}
