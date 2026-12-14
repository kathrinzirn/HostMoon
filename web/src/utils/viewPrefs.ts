// HostMoon 前端视图与筛选偏好持久化工具（统一 localStorage 读写、白名单校验与动态列表回退）

export interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem?: (key: string) => void;
}

export interface PersistedTimeRangeValue {
  fromExpr: string;
  toExpr: string;
  label?: string;
}

export const VIEW_PREF_KEYS = {
  // 节点总览页
  OVERVIEW_PROFILE_FILTER: 'hm_overview_profile_filter',
  OVERVIEW_FOLDER_FILTER: 'hm_overview_folder_filter',
  OVERVIEW_REGION_FILTER: 'hm_overview_region_filter',
  OVERVIEW_VIEW: 'hm_overview_view',
  OVERVIEW_TABLE_SORT: 'hm_overview_table_sort',
  OVERVIEW_COLLAPSED_GROUPS: 'hm_overview_collapsed_groups',

  // hm:if network
  // 全球网络页
  NETWORK_SUB_TAB: 'hm_network_sub_tab',
  NETWORK_SRC_HOST_ID: 'hm_network_src_host_id',
  NETWORK_APPLIED_DEFAULT_SRC_ID: 'hm_network_applied_default_src_id',
  NETWORK_RELAY_SOURCE_HOST_ID: 'hm_network_relay_source_host_id',
  NETWORK_PROTO: 'hm_network_proto',
  NETWORK_TARGET_SCOPE: 'hm_network_target_scope',
  NETWORK_FAMILY: 'hm_network_family',
  NETWORK_METRIC_STAT: 'hm_network_metric_stat',
  NETWORK_CHINA_PROTO: 'hm_network_china_proto',
  NETWORK_CHINA_CHART_MODE: 'hm_network_china_chart_mode',
  NETWORK_GEO_DETAIL_TAB: 'hm_network_geo_detail_tab',
  NETWORK_GEO_PIN_CHART_MODE: 'hm_network_geo_pin_chart_mode',
  NETWORK_TARGET_CATEGORY: 'hm_network_target_category',
  NETWORK_TIME_RANGE: 'hm_network_time_range',
  NETWORK_REFRESH_SEC: 'hm_network_refresh_sec',
  // hm:end



  // 主机详情页
  HOST_DETAIL_TIME_RANGE: 'hm_host_detail_time_range',
} as const;

const RELATIVE_TIME_EXPR_RE = /^now((?:[+-]\d+[smhdwM])*)(?:\/([mhdw]))?$/;

function resolveStorage(storageLike?: StorageLike | null): StorageLike | null {
  if (storageLike !== undefined) return storageLike;
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

/** 读取字符串偏好；允许空字符串作为有效值（仅 null 视为缺失），可选白名单校验 */
export function readPrefString<T extends string = string>(
  key: string,
  fallback: T,
  allowed?: readonly T[],
  storageLike?: StorageLike | null
): T {
  const store = resolveStorage(storageLike);
  if (!store) return fallback;
  try {
    const raw = store.getItem(key);
    if (raw === null) return fallback;
    if (allowed && !(allowed as readonly string[]).includes(raw)) {
      return fallback;
    }
    return raw as T;
  } catch {
    return fallback;
  }
}

/** 写入字符串偏好；存储受限时静默忽略 */
export function writePrefString(
  key: string,
  value: string,
  storageLike?: StorageLike | null
): void {
  const store = resolveStorage(storageLike);
  if (!store) return;
  try {
    store.setItem(key, value);
  } catch {
    // 忽略隐身模式或配额受限异常
  }
}

/** 读取数字枚举偏好 */
export function readPrefNumber<T extends number = number>(
  key: string,
  fallback: T,
  allowed?: readonly T[],
  storageLike?: StorageLike | null
): T {
  const store = resolveStorage(storageLike);
  if (!store) return fallback;
  try {
    const raw = store.getItem(key);
    if (raw === null || raw.trim() === '') return fallback;
    const num = Number(raw);
    if (!Number.isFinite(num)) return fallback;
    if (allowed && !(allowed as readonly number[]).includes(num)) {
      return fallback;
    }
    return num as T;
  } catch {
    return fallback;
  }
}

/** 写入数字偏好 */
export function writePrefNumber(
  key: string,
  value: number,
  storageLike?: StorageLike | null
): void {
  if (!Number.isFinite(value)) return;
  writePrefString(key, String(value), storageLike);
}

/** 读取并校验 JSON 对象偏好 */
export function readPrefJSON<T>(
  key: string,
  fallback: T,
  parse: (raw: unknown) => T | undefined,
  storageLike?: StorageLike | null
): T {
  const store = resolveStorage(storageLike);
  if (!store) return fallback;
  try {
    const raw = store.getItem(key);
    if (!raw) return fallback;
    const parsed = parse(JSON.parse(raw));
    return parsed !== undefined ? parsed : fallback;
  } catch {
    return fallback;
  }
}

/** 写入 JSON 对象偏好；value 为 null 或 undefined 时清除存储键 */
export function writePrefJSON(
  key: string,
  value: unknown,
  storageLike?: StorageLike | null
): void {
  const store = resolveStorage(storageLike);
  if (!store) return;
  try {
    if (value === null || value === undefined) {
      if (typeof store.removeItem === 'function') {
        store.removeItem(key);
      } else {
        store.setItem(key, '');
      }
      return;
    }
    store.setItem(key, JSON.stringify(value));
  } catch {
    // 忽略隐身模式或配额受限异常
  }
}

/** 判断是否为 Grafana 风格相对时间表达式（如 now / now-6h / now/d / now-1d/d） */
export function isRelativeTimeExpr(expr: string): boolean {
  return RELATIVE_TIME_EXPR_RE.test((expr || '').trim());
}

/** 读取持久化的相对时间窗；损坏或非相对时间表达式时安全回退默认值 */
export function readPrefTimeRange(
  key: string,
  fallback: PersistedTimeRangeValue,
  storageLike?: StorageLike | null
): PersistedTimeRangeValue {
  return readPrefJSON<PersistedTimeRangeValue>(
    key,
    fallback,
    (raw) => {
      if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
      const obj = raw as Record<string, unknown>;
      const fromExpr = typeof obj.fromExpr === 'string' ? obj.fromExpr.trim() : '';
      const toExpr = typeof obj.toExpr === 'string' ? obj.toExpr.trim() : '';
      if (!isRelativeTimeExpr(fromExpr) || !isRelativeTimeExpr(toExpr)) return undefined;
      const label = typeof obj.label === 'string' && obj.label.trim() ? obj.label.trim() : undefined;
      return label ? { fromExpr, toExpr, label } : { fromExpr, toExpr };
    },
    storageLike
  );
}

/** 持久化时间窗：仅保存相对时间表达式，避免临时框选的绝对历史区间在下次打开时失效 */
export function writePrefTimeRange(
  key: string,
  value: PersistedTimeRangeValue,
  storageLike?: StorageLike | null
): boolean {
  const fromExpr = (value?.fromExpr || '').trim();
  const toExpr = (value?.toExpr || '').trim();
  if (!isRelativeTimeExpr(fromExpr) || !isRelativeTimeExpr(toExpr)) {
    return false;
  }
  const payload: PersistedTimeRangeValue = value.label
    ? { fromExpr, toExpr, label: value.label }
    : { fromExpr, toExpr };
  writePrefJSON(key, payload, storageLike);
  return true;
}

/** 动态枚举列表加载完成后校验持久化筛选值，若选项已删除则安全回退默认值 */
export function reconcileDynamicFilter(
  current: string,
  validValues: readonly string[],
  fallback: string,
  specialValues: readonly string[] = []
): string {
  if (specialValues.includes(current)) return current;
  if (validValues.includes(current)) return current;
  return fallback;
}
