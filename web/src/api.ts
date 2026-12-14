// 强类型 API 客户端、安全转义与通用遥测格式化工具

// hm:if network
import type { LinkIncidentItem, NetSeriesMetaPayload } from './utils/linkHealth';

export interface NetworkSeriesMetaRecord {
  baselineP50Ms?: number;
  baselineMadMs?: number;
  incidents?: LinkIncidentItem[];
}

export function parseNetworkSeriesResponse(res: unknown): {
  samples: any[];
  meta?: NetworkSeriesMetaRecord;
} {
  if (Array.isArray(res)) {
    return { samples: res };
  }
  if (res && typeof res === 'object') {
    const obj = res as NetSeriesMetaPayload<any>;
    const samples = Array.isArray(obj.samples) ? obj.samples : [];
    const baselineP50Ms =
      typeof obj.baseline_p50_ms === 'number' && Number.isFinite(obj.baseline_p50_ms) && obj.baseline_p50_ms > 0
        ? obj.baseline_p50_ms
        : undefined;
    const baselineMadMs =
      typeof obj.baseline_mad_ms === 'number' && Number.isFinite(obj.baseline_mad_ms) && obj.baseline_mad_ms >= 0
        ? obj.baseline_mad_ms
        : undefined;
    const incidents = Array.isArray(obj.incidents) && obj.incidents.length > 0 ? obj.incidents : undefined;
    return {
      samples,
      meta:
        baselineP50Ms !== undefined || baselineMadMs !== undefined || incidents !== undefined
          ? { baselineP50Ms, baselineMadMs, incidents }
          : undefined,
    };
  }
  return { samples: [] };
}
// hm:end

export interface ApiFetchOptions extends RequestInit {
  /** 跳过全局 401 自动登出（如初始 auth/me 检测或登录请求） */
  skipAuthRedirect?: boolean;
  /** 自动附加 Idempotency-Key 请求头防重复提交 */
  idempotent?: boolean;
  /** 可选覆盖 GET 内存缓存 TTL（ms），传 0 表示跳过 TTL 缓存读取 */
  cacheTtlMs?: number;
}

// hm:if network
export interface NetworkSeriesBatchItem {
  key?: string;
  target_id: string;
  source_host_id?: string;
  from_ms: number;
  to_ms: number;
  max_points?: number;
  include_meta?: boolean;
  protocol?: string;
  family?: string;
  route_mode?: string;
}

export interface PublicNetworkSeriesBatchItem {
  key?: string;
  source_public_id: string;
  public_target_id: string;
  from_ms: number;
  to_ms: number;
  max_points?: number;
  include_meta?: boolean;
  protocol?: string;
  family?: string;
}
// hm:end

type UnauthorizedHandler = (reason: string) => void;
let unauthorizedHandler: UnauthorizedHandler | null = null;

export function onUnauthorized(handler: UnauthorizedHandler | null): void {
  unauthorizedHandler = handler;
}

interface ApiCacheEntry {
  data: unknown;
  etag?: string;
  expiresAt: number;
}

interface InflightEntry {
  promise: Promise<unknown>;
  controller: AbortController;
  waiters: number;
}

const MAX_API_CACHE_ENTRIES = 120;
// hm:if network
const BATCH_SERIES_CHUNK_SIZE = 48;
// hm:end
const TTL_STATIC_MS = 5 * 60 * 1000; // 5min：系统信息/分组/地理目录
// hm:if network
const TTL_SERIES_MS = 12 * 1000; // 12s：网络时序/骨干/追踪
// hm:end
const TTL_OVERVIEW_MS = 10 * 1000;
const TTL_DYNAMIC_MS = 8 * 1000;

/** 手动刷新与实时轮询直接重验证，仍可合并并发 GET 和复用 304。 */
export const REVALIDATE = { cacheTtlMs: 0 } as const;

const READONLY_POST_PATHS = new Set<string>([
  // hm:if network
  '/api/v1/network/series/batch',
  '/api/public/network/series/batch',
  // hm:end
  '/api/v1/alerts/rules/preview',
]);

const getCache = new Map<string, ApiCacheEntry>();
const inflightGets = new Map<string, InflightEntry>();
// hm:if network
let seriesGeneration = 0;
let batchAdminSupported = true;
let batchPublicSupported = true;
// hm:end

function extractPathname(path: string): string {
  const qIdx = path.indexOf('?');
  return qIdx >= 0 ? path.slice(0, qIdx) : path;
}

const API_V1_PREFIX = '/api/v1/';
const DYNAMIC_RESOURCES = new Set([
  'alerts', 'runs', 'hosts',
]);

/**
 * 解析 GET 请求缓存策略：
 * - 返回 -1：敏感/流式/下载路径，完全跳过缓存、ETag 与并发去重
 * - 返回 0：不直接命中新鲜 TTL，但允许并发去重与 ETag/304 复用
 * - 返回 >0：内存 LRU 缓存 TTL（ms）
 */
function resolveGetCacheTtlMs(path: string): number {
  const pathname = extractPathname(path);
  const v1Sub = pathname.startsWith(API_V1_PREFIX) ? pathname.slice(API_V1_PREFIX.length) : '';
  if (
    v1Sub.startsWith('auth/') ||
    v1Sub.startsWith('ssh/') ||
    pathname.endsWith('/stream') ||
    pathname.includes('/download') ||
    pathname.includes('/export') ||
    pathname.includes('/backup')
  ) {
    return -1;
  }
  if (v1Sub === 'system/info' || v1Sub === 'folders') {
    return TTL_STATIC_MS;
  }
  // hm:if network
  if (pathname.includes('/series') || pathname.includes('/backbone') || pathname.includes('/traces')) {
    return TTL_SERIES_MS;
  }
  // hm:end
  if (/\/(overview|fleet|summary)/.test(pathname)) {
    return TTL_OVERVIEW_MS;
  }
  if (DYNAMIC_RESOURCES.has(v1Sub.split('/', 1)[0]) || pathname.includes('/metrics')) {
    return TTL_DYNAMIC_MS;
  }
  return 0;
}

function readCacheEntry(key: string): ApiCacheEntry | undefined {
  const hit = getCache.get(key);
  if (!hit) return undefined;
  // LRU 刷新至队尾
  getCache.delete(key);
  getCache.set(key, hit);
  return hit;
}

function writeCacheEntry(key: string, entry: ApiCacheEntry): void {
  if (getCache.has(key)) {
    getCache.delete(key);
  }
  getCache.set(key, entry);
  while (getCache.size > MAX_API_CACHE_ENTRIES) {
    const oldest = getCache.keys().next().value;
    if (oldest === undefined) break;
    getCache.delete(oldest);
  }
}

/** 主动失效 GET API 内存缓存；不传 prefix 时清空全量缓存 */
export function invalidateApiCache(prefix?: string): void {
  // 在途读允许原调用方完成，但后续读不能加入旧请求，旧请求也不能把过期结果写回。
  for (const entries of [getCache, inflightGets]) {
    if (!prefix) {
      entries.clear();
      continue;
    }
    for (const key of entries.keys()) {
      if (key.startsWith(prefix)) entries.delete(key);
    }
  }
  // hm:if network
  seriesGeneration++;
  // hm:end
}

function createAbortError(): Error {
  if (typeof DOMException !== 'undefined') {
    return new DOMException('The operation was aborted.', 'AbortError');
  }
  const err = new Error('The operation was aborted.');
  err.name = 'AbortError';
  return err;
}

function isAbortError(err: unknown): boolean {
  return Boolean(err && typeof err === 'object' && (err as { name?: string }).name === 'AbortError');
}

function isBinaryOrFormBody(body: BodyInit | null | undefined): boolean {
  if (!body) return false;
  if (typeof FormData !== 'undefined' && body instanceof FormData) return true;
  if (typeof Blob !== 'undefined' && body instanceof Blob) return true;
  if (typeof URLSearchParams !== 'undefined' && body instanceof URLSearchParams) return true;
  if (body instanceof ArrayBuffer || ArrayBuffer.isView(body)) return true;
  return false;
}

async function parseResponseBody(res: Response): Promise<any> {
  if (res.status === 204 || res.status === 205 || res.status === 304) {
    return null;
  }
  const contentType = (res.headers.get('content-type') || '').toLowerCase();
  const isJson = contentType.includes('application/json') || contentType.includes('+json');

  // 只有完整的成功响应可以交给缓存。错误页保留 HTTP 状态，网络中断和取消原样上抛。
  let text = '';
  try {
    if (res.ok && isJson) return await res.json();
    text = await res.text();
    if (!text) return null;
    return JSON.parse(text);
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
    if (!res.ok) return { error: text };
    throw new Error('服务器返回的 JSON 不完整或格式有误，请重试', { cause: error });
  }
}

function maybeNotifyUnauthorized(path: string, status: number, skipAuthRedirect?: boolean): void {
  if (
    status === 401 &&
    !skipAuthRedirect &&
    !path.startsWith('/api/v1/auth/login') &&
    !path.startsWith('/api/public/')
  ) {
    invalidateApiCache();
    unauthorizedHandler?.('会话已过期，请重新登录');
  }
}

function makeHttpError(status: number, data: any): Error & { status: number; code?: unknown } {
  const err: any = new Error(data?.error || `HTTP ${status}`);
  err.status = status;
  err.code = data?.code;
  return err;
}

function awaitSharedInflight<T>(
  cacheKey: string,
  entry: InflightEntry,
  signal?: AbortSignal | null,
): Promise<T> {
  if (signal?.aborted) {
    return Promise.reject(createAbortError());
  }
  entry.waiters += 1;

  if (!signal) {
    return entry.promise.finally(() => {
      entry.waiters = Math.max(0, entry.waiters - 1);
    }) as Promise<T>;
  }

  return new Promise<T>((resolve, reject) => {
    let settled = false;
    const release = () => {
      signal.removeEventListener('abort', onAbort);
      entry.waiters = Math.max(0, entry.waiters - 1);
      if (entry.waiters === 0 && inflightGets.get(cacheKey) === entry) {
        inflightGets.delete(cacheKey);
        entry.controller.abort();
      }
    };
    const onAbort = () => {
      if (settled) return;
      settled = true;
      release();
      reject(createAbortError());
    };
    signal.addEventListener('abort', onAbort, { once: true });
    entry.promise.then(
      (val) => {
        if (settled) return;
        settled = true;
        signal.removeEventListener('abort', onAbort);
        entry.waiters = Math.max(0, entry.waiters - 1);
        resolve(val as T);
      },
      (err) => {
        if (settled) return;
        settled = true;
        signal.removeEventListener('abort', onAbort);
        entry.waiters = Math.max(0, entry.waiters - 1);
        reject(err);
      },
    );
  });
}

export function genIdempotencyKey(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  return `hm_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`;
}

/** 严格 HTML 转义，杜绝 ECharts tooltip 等 innerHTML 注入 XSS */
export function escapeHtml(input: unknown): string {
  return String(input ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

/** 兼容非 HTTPS（如 lan_only 内网 HTTP）的安全剪贴板复制 */
export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // 降级到 textarea 复制
  }
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.top = '-9999px';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand('copy');
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}

export async function apiFetch<T = any>(path: string, init?: ApiFetchOptions): Promise<T> {
  const { headers: initHeaders, skipAuthRedirect, idempotent, cacheTtlMs, signal, ...rest } = init || {};
  const method = String(rest.method || 'GET').toUpperCase();
  const isGet = method === 'GET';
  const isHead = method === 'HEAD';
  const merged = new Headers(initHeaders || undefined);

  // GET / HEAD 请求免设 Content-Type，减少无意义的请求头与预检开销
  if (!isGet && !isHead && !merged.has('Content-Type') && !isBinaryOrFormBody(rest.body)) {
    merged.set('Content-Type', 'application/json');
  }
  if (idempotent && !merged.has('Idempotency-Key')) {
    merged.set('Idempotency-Key', genIdempotencyKey());
  }

  const bypassCache = rest.cache === 'no-store' || rest.cache === 'reload';
  const defaultTtl = isGet ? resolveGetCacheTtlMs(path) : -1;
  const effectiveTtl =
    typeof cacheTtlMs === 'number' && Number.isFinite(cacheTtlMs)
      ? Math.max(0, cacheTtlMs)
      : defaultTtl;
  const canUseGetLayer =
    isGet &&
    !bypassCache &&
    defaultTtl >= 0 &&
    !merged.has('If-None-Match') &&
    !merged.has('Authorization');

  if (canUseGetLayer) {
    if (signal?.aborted) {
      throw createAbortError();
    }
    const now = Date.now();
    const cached = readCacheEntry(path);
    if (cached && effectiveTtl > 0 && now < cached.expiresAt) {
      return cached.data as T;
    }

    const existing = inflightGets.get(path);
    if (existing) {
      try {
        return await awaitSharedInflight<T>(path, existing, signal);
      } catch (err: any) {
        if (!isAbortError(err) && typeof err?.status === 'number') {
          maybeNotifyUnauthorized(path, err.status, skipAuthRedirect);
        }
        throw err;
      }
    }

    const sharedController = new AbortController();
    const reqHeaders = new Headers(merged);
    if (cached?.etag) {
      reqHeaders.set('If-None-Match', cached.etag);
    }

    const entry: InflightEntry = {
      controller: sharedController,
      waiters: 0,
      promise: (async () => {
        const res = await fetch(path, {
          credentials: 'include',
          ...rest,
          method: 'GET',
          headers: reqHeaders,
          signal: sharedController.signal,
        });

        if (res.status === 304 && cached) {
          const nextEtag = res.headers.get('etag') || cached.etag;
          const nextTtl = effectiveTtl > 0 ? effectiveTtl : Math.max(0, defaultTtl);
          if (inflightGets.get(path)?.controller === sharedController) {
            writeCacheEntry(path, {
              data: cached.data,
              etag: nextEtag,
              expiresAt: nextTtl > 0 ? Date.now() + nextTtl : 0,
            });
          }
          return cached.data;
        }

        const data = await parseResponseBody(res);
        if (!res.ok) {
          throw makeHttpError(res.status, data);
        }

        const etag = res.headers.get('etag') || undefined;
        const storeTtl = effectiveTtl > 0 ? effectiveTtl : Math.max(0, defaultTtl);
        if ((storeTtl > 0 || etag) && inflightGets.get(path)?.controller === sharedController) {
          writeCacheEntry(path, {
            data,
            etag,
            expiresAt: storeTtl > 0 ? Date.now() + storeTtl : 0,
          });
        }
        return data;
      })(),
    };

    inflightGets.set(path, entry);
    entry.promise.then(
      () => {
        if (inflightGets.get(path) === entry) inflightGets.delete(path);
      },
      () => {
        if (inflightGets.get(path) === entry) inflightGets.delete(path);
      },
    );

    try {
      return await awaitSharedInflight<T>(path, entry, signal);
    } catch (err: any) {
      if (!isAbortError(err) && typeof err?.status === 'number') {
        maybeNotifyUnauthorized(path, err.status, skipAuthRedirect);
      }
      throw err;
    }
  }

  const res = await fetch(path, {
    credentials: 'include',
    ...rest,
    method,
    signal,
    headers: merged,
  });

  const data = isHead ? null : await parseResponseBody(res);
  if (!res.ok) {
    maybeNotifyUnauthorized(path, res.status, skipAuthRedirect);
    throw makeHttpError(res.status, data);
  }

  // 非 GET/HEAD 写请求成功后自动失效 GET 内存缓存
  const reqPathname = extractPathname(path);
  if (
    !isGet &&
    !isHead &&
    !READONLY_POST_PATHS.has(reqPathname) &&
    // hm:if webssh
    !reqPathname.startsWith('/api/v1/ssh/web/sessions') &&
    // hm:end
    !reqPathname.endsWith('/preview-window')
  ) {
    invalidateApiCache();
  }
  return data as T;
}

// hm:if network
function buildAdminSeriesUrl(item: NetworkSeriesBatchItem): string {
  const qs = new URLSearchParams();
  if (item.source_host_id) qs.set('source_host_id', item.source_host_id);
  qs.set('target_id', item.target_id);
  qs.set('from_ms', String(item.from_ms));
  qs.set('to_ms', String(item.to_ms));
  if (item.max_points !== undefined) qs.set('max_points', String(item.max_points));
  if (item.include_meta) qs.set('include_meta', '1');
  if (item.protocol) qs.set('protocol', item.protocol);
  if (item.family) qs.set('family', item.family);
  if (item.route_mode) qs.set('route_mode', item.route_mode);
  return `/api/v1/network/series?${qs.toString()}`;
}

function buildPublicSeriesUrl(item: PublicNetworkSeriesBatchItem): string {
  const qs = new URLSearchParams({
    source_public_id: item.source_public_id,
    public_target_id: item.public_target_id,
    from_ms: String(item.from_ms),
    to_ms: String(item.to_ms),
  });
  if (item.max_points !== undefined) qs.set('max_points', String(item.max_points));
  if (item.include_meta) qs.set('include_meta', '1');
  if (item.protocol) qs.set('protocol', item.protocol);
  if (item.family) qs.set('family', item.family);
  return `/api/public/network/series?${qs.toString()}`;
}

function isBatchErrorResult(val: unknown): boolean {
  return Boolean(
    val &&
      typeof val === 'object' &&
      !Array.isArray(val) &&
      typeof (val as { error?: unknown }).error === 'string' &&
      (val as { error: string }).error.length > 0 &&
      !('samples' in (val as Record<string, unknown>)),
  );
}

/**
 * 批量拉取管理端网络探测时序（POST /api/v1/network/series/batch）：
 * - 优先复用单条 GET 内存 TTL 缓存，仅对未命中项打包请求
 * - 超过 48 条自动分片并发请求并合并 results
 * - 若服务端返回 404/405，自动降级为并发单条 GET /api/v1/network/series
 */
export async function fetchNetworkSeriesBatch<T = any>(
  items: NetworkSeriesBatchItem[],
  signal?: AbortSignal,
): Promise<Record<string, T>> {
  if (!items.length) return {};
  if (signal?.aborted) throw createAbortError();

  const out: Record<string, T> = {};
  const now = Date.now();
  const misses: Array<{ key: string; url: string; item: NetworkSeriesBatchItem }> = [];
  const generation = seriesGeneration;

  for (let i = 0; i < items.length; i += 1) {
    const item = items[i];
    const key =
      item.key ||
      `${item.source_host_id || ''}::${item.target_id}::${item.protocol || ''}::${item.family || ''}::${item.route_mode || ''}`;
    const url = buildAdminSeriesUrl(item);
    const cached = readCacheEntry(url);
    if (cached && now < cached.expiresAt) {
      out[key] = cached.data as T;
    } else {
      misses.push({ key, url, item: { ...item, key } });
    }
  }

  if (!misses.length) return out;

  const fallbackSingle = async (slice: typeof misses) => {
    const settled = await Promise.allSettled(
      slice.map(async (m) => {
        const res = await apiFetch<T>(m.url, { signal });
        return [m.key, res] as const;
      }),
    );
    if (signal?.aborted) throw createAbortError();
    settled.forEach((r, idx) => {
      const targetKey = slice[idx].key;
      if (r.status === 'fulfilled') {
        out[r.value[0]] = r.value[1];
      } else if (!isAbortError(r.reason)) {
        out[targetKey] = {
          error: (r.reason as { message?: string })?.message || '请求失败',
        } as unknown as T;
      }
    });
  };

  if (!batchAdminSupported) {
    await fallbackSingle(misses);
    return out;
  }

  const chunks: Array<typeof misses> = [];
  for (let i = 0; i < misses.length; i += BATCH_SERIES_CHUNK_SIZE) {
    chunks.push(misses.slice(i, i + BATCH_SERIES_CHUNK_SIZE));
  }

  await Promise.all(
    chunks.map(async (chunk) => {
      try {
        const payload = await apiFetch<{ results?: Record<string, T> }>(
          '/api/v1/network/series/batch',
          {
            method: 'POST',
            signal,
            body: JSON.stringify({ items: chunk.map((c) => c.item) }),
          },
        );
        const results = payload?.results;
        if (!results || typeof results !== 'object') {
          await fallbackSingle(chunk);
          return;
        }
        const expireAt = Date.now() + TTL_SERIES_MS;
        for (const c of chunk) {
          if (Object.prototype.hasOwnProperty.call(results, c.key)) {
            const val = results[c.key];
            out[c.key] = val;
            if (generation === seriesGeneration && !signal?.aborted && !isBatchErrorResult(val)) {
              writeCacheEntry(c.url, { data: val, expiresAt: expireAt });
            }
          }
        }
      } catch (err: any) {
        if (isAbortError(err) || signal?.aborted) throw err;
        if (err?.status === 404 || err?.status === 405) {
          batchAdminSupported = false;
          await fallbackSingle(chunk);
          return;
        }
        throw err;
      }
    }),
  );

  return out;
}

/**
 * 批量拉取游客公开面板网络探测时序（POST /api/public/network/series/batch）：
 * - 优先复用单条 GET 内存 TTL 缓存，仅对未命中项打包请求
 * - 超过 48 条自动分片并发请求并合并 results
 * - 若服务端返回 404/405，自动降级为并发单条 GET /api/public/network/series
 */
export async function fetchPublicNetworkSeriesBatch<T = any>(
  items: PublicNetworkSeriesBatchItem[],
  signal?: AbortSignal,
): Promise<Record<string, T>> {
  if (!items.length) return {};
  if (signal?.aborted) throw createAbortError();

  const out: Record<string, T> = {};
  const now = Date.now();
  const misses: Array<{ key: string; url: string; item: PublicNetworkSeriesBatchItem }> = [];
  const generation = seriesGeneration;

  for (let i = 0; i < items.length; i += 1) {
    const item = items[i];
    const key =
      item.key ||
      `${item.source_public_id}::${item.public_target_id}::${item.protocol || ''}::${item.family || ''}`;
    const url = buildPublicSeriesUrl(item);
    const cached = readCacheEntry(url);
    if (cached && now < cached.expiresAt) {
      out[key] = cached.data as T;
    } else {
      misses.push({ key, url, item: { ...item, key } });
    }
  }

  if (!misses.length) return out;

  const fallbackSingle = async (slice: typeof misses) => {
    const settled = await Promise.allSettled(
      slice.map(async (m) => {
        const res = await apiFetch<T>(m.url, { skipAuthRedirect: true, signal });
        return [m.key, res] as const;
      }),
    );
    if (signal?.aborted) throw createAbortError();
    settled.forEach((r, idx) => {
      const targetKey = slice[idx].key;
      if (r.status === 'fulfilled') {
        out[r.value[0]] = r.value[1];
      } else if (!isAbortError(r.reason)) {
        out[targetKey] = {
          error: (r.reason as { message?: string })?.message || '请求失败',
        } as unknown as T;
      }
    });
  };

  if (!batchPublicSupported) {
    await fallbackSingle(misses);
    return out;
  }

  const chunks: Array<typeof misses> = [];
  for (let i = 0; i < misses.length; i += BATCH_SERIES_CHUNK_SIZE) {
    chunks.push(misses.slice(i, i + BATCH_SERIES_CHUNK_SIZE));
  }

  await Promise.all(
    chunks.map(async (chunk) => {
      try {
        const payload = await apiFetch<{ results?: Record<string, T> }>(
          '/api/public/network/series/batch',
          {
            method: 'POST',
            skipAuthRedirect: true,
            signal,
            body: JSON.stringify({ items: chunk.map((c) => c.item) }),
          },
        );
        const results = payload?.results;
        if (!results || typeof results !== 'object') {
          await fallbackSingle(chunk);
          return;
        }
        const expireAt = Date.now() + TTL_SERIES_MS;
        for (const c of chunk) {
          if (Object.prototype.hasOwnProperty.call(results, c.key)) {
            const val = results[c.key];
            out[c.key] = val;
            if (generation === seriesGeneration && !signal?.aborted && !isBatchErrorResult(val)) {
              writeCacheEntry(c.url, { data: val, expiresAt: expireAt });
            }
          }
        }
      } catch (err: any) {
        if (isAbortError(err) || signal?.aborted) throw err;
        if (err?.status === 404 || err?.status === 405) {
          batchPublicSupported = false;
          await fallbackSingle(chunk);
          return;
        }
        throw err;
      }
    }),
  );

  return out;
}
// hm:end

export function fmtBytes(bytes?: number, binary = false): string {
  if (!bytes || bytes <= 0 || !Number.isFinite(bytes)) return '0 B';
  const base = binary ? 1024 : 1000;
  const units = binary ? ['B', 'KiB', 'MiB', 'GiB', 'TiB'] : ['B', 'KB', 'MB', 'GB', 'TB'];
  let idx = 0;
  let val = bytes;
  while (val >= base && idx < units.length - 1) {
    val /= base;
    idx++;
  }
  return `${val.toFixed(val >= 100 ? 0 : val >= 10 ? 1 : 2)} ${units[idx]}`;
}

export function fmtBps(bps?: number): string {
  if (!bps || bps <= 0 || !Number.isFinite(bps)) return '0 bps';
  const units = ['bps', 'Kbps', 'Mbps', 'Gbps'];
  let idx = 0;
  let val = bps;
  while (val >= 1000 && idx < units.length - 1) {
    val /= 1000;
    idx++;
  }
  return `${val.toFixed(val >= 100 ? 0 : 1)} ${units[idx]}`;
}

export function fmtUptime(sec?: number): string {
  if (!sec || sec <= 0) return '—';
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  return `${m}m`;
}

export function fmtMs(ms?: number, allowZero = false): string {
  if (ms === undefined || ms === null || !Number.isFinite(ms)) return '—';
  if (allowZero ? ms < 0 : ms <= 0) return '—';
  return `${ms.toFixed(ms >= 100 ? 0 : 1)} ms`;
}

// hm:if network
/** 网络目标延迟展示：彻底避免 100% 丢包或无成功样本时显示 0.0 ms */
export function fmtLatency(ms?: number, lossPct?: number, statusCode?: string): string {
  if (statusCode === 'icmp_unavailable') return 'ICMP 不可用';
  if ((lossPct !== undefined && lossPct >= 100) || ms === undefined || ms === null || ms <= 0) {
    return '超时';
  }
  return fmtMs(ms);
}

export function isProbeTimeout(ms?: number, lossPct?: number, statusCode?: string): boolean {
  if (statusCode === 'icmp_unavailable') return true;
  return (lossPct !== undefined && lossPct >= 100) || ms === undefined || ms === null || ms <= 0;
}
// hm:end


function padTime2(n: number): string {
  return n < 10 ? `0${n}` : String(n);
}

function formatDateLocal(d: Date): string {
  return `${d.getFullYear()}/${padTime2(d.getMonth() + 1)}/${padTime2(d.getDate())} ${padTime2(d.getHours())}:${padTime2(d.getMinutes())}:${padTime2(d.getSeconds())}`;
}


export const zhCollator = new Intl.Collator('zh-CN');
export const zhNumericCollator = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' });

export function fmtTime(iso?: string | number | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return String(iso);
  return formatDateLocal(d);
}


export function fmtRelativeTime(ts?: number | string | null): string {
  if (!ts) return '从未上报';
  const ms = typeof ts === 'number' ? ts : new Date(ts).getTime();
  if (!Number.isFinite(ms) || ms <= 0) return '从未上报';
  const diffSec = Math.max(0, Math.floor((Date.now() - ms) / 1000));
  if (diffSec < 60) return `${diffSec} 秒前`;
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)} 分钟前`;
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)} 小时前`;
  return `${Math.floor(diffSec / 86400)} 天前`;
}

/** 在线节点样本超过 45 秒视为陈旧。未采集到样本时不按时间判定。 */
export function hostDataStaleAt(latestTsMs?: number | null, staleThresholdMs = 45_000): number {
  const timestamp = Number(latestTsMs);
  return timestamp > 0 ? timestamp + staleThresholdMs + 1 : Infinity;
}

export function isHostDataStale(online: boolean, latestTsMs?: number | null, staleThresholdMs?: number): boolean {
  return !online || Date.now() >= hostDataStaleAt(latestTsMs, staleThresholdMs);
}

// hm:if network
export function latencyColor(
  ms?: number,
  loss = 0,
  statusCode?: string,
  suppressAlert = false
): string {
  if (statusCode === 'icmp_unavailable') return '#94a3b8';
  if (suppressAlert) {
    if (!ms || ms <= 0) return '#94a3b8';
    if (ms > 220) return '#f59e0b';
    if (ms > 100) return '#38bdf8';
    return '#10b981';
  }
  if (loss >= 20 || !ms || ms <= 0) return '#f43f5e';
  if (loss >= 5 || ms > 220) return '#f59e0b';
  if (ms > 100) return '#38bdf8';
  return '#10b981';
}
// hm:end

export function healthColor(score?: number): string {
  if (score === undefined || score <= 0) return 'var(--hm-muted)';
  if (score >= 85) return 'var(--hm-ok)';
  if (score >= 65) return 'var(--hm-accent)';
  if (score >= 45) return 'var(--hm-warn)';
  return 'var(--hm-error)';
}
