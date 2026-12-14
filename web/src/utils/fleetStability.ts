const objectFingerprintCache = new WeakMap<object, string>();

/**
 * 轻量确定性对象指纹拼接（零 JSON.stringify 编解码与转义开销，复用同一对象引用时走 WeakMap O(1) 命中）。
 */
function fingerprintField(value: unknown): string {
  if (value === null || value === undefined) return '';
  if (typeof value !== 'object') return String(value);
  const cached = objectFingerprintCache.get(value);
  if (cached !== undefined) return cached;
  let fp: string;
  if (Array.isArray(value)) {
    fp = '[';
    for (let i = 0; i < value.length; i++) {
      if (i > 0) fp += ',';
      const item = value[i];
      if (item === null || item === undefined) fp += 'n';
      else if (typeof item === 'boolean') fp += item ? '1' : '0';
      else if (typeof item === 'number') fp += Number.isFinite(item) ? `#${item}` : 'n';
      else if (typeof item === 'string') fp += `s${item.length}:${item}`;
      else if (typeof item === 'object') fp += fingerprintField(item);
      else fp += 'n';
    }
    fp += ']';
  } else {
    const rec = value as Record<string, unknown>;
    fp = '{';
    let first = true;
    for (const key in rec) {
      if (!Object.prototype.hasOwnProperty.call(rec, key)) continue;
      const v = rec[key];
      if (v === undefined || typeof v === 'function' || typeof v === 'symbol') continue;
      if (!first) fp += ',';
      first = false;
      if (v === null) fp += `${key}:n`;
      else if (typeof v === 'boolean') fp += v ? `${key}:1` : `${key}:0`;
      else if (typeof v === 'number') fp += Number.isFinite(v) ? `${key}:#${v}` : `${key}:n`;
      else if (typeof v === 'string') fp += `${key}:s${v.length}:${v}`;
      else if (typeof v === 'object') fp += `${key}:${fingerprintField(v)}`;
    }
    fp += '}';
  }
  objectFingerprintCache.set(value, fp);
  return fp;
}

/**
 * 为仅依赖主机基础元信息的页面生成轻量指纹，过滤掉每 10s 跳动的实时遥测字段
 * （latest / billing / last_heartbeat_at / clock_offset_ms），避免无关页面连锁重渲染。
 */
export function buildHostsMetaFingerprint(hosts: readonly any[]): string {
  if (!hosts || hosts.length === 0) return '0';
  const parts = new Array<string>(hosts.length + 1);
  parts[0] = String(hosts.length);
  for (let i = 0; i < hosts.length; i++) {
    const item = hosts[i];
    const h = item?.host ?? item ?? {};
    const tags = Array.isArray(h.tags) ? h.tags.join(',') : '';
    const allowInbound = h.policy_allow_inbound === undefined ? '' : h.policy_allow_inbound ? '1' : '0';
    const allowOps = h.policy_allow_ops === undefined ? '' : h.policy_allow_ops ? '1' : '0';
    parts[i + 1] =
      `${h.id ?? ''}|${h.name ?? ''}|${h.kind ?? ''}|${h.profile ?? ''}|${h.status ?? ''}|${item?.online ? '1' : '0'}` +
      `|${h.folder_id ?? ''}|${tags}|${h.group_label ?? ''}|${h.region ?? ''}|${h.country_code ?? ''}|${h.iata ?? ''}` +
      `|${h.lat ?? ''}|${h.lon ?? ''}|${h.notes ?? ''}|${h.address ?? ''}|${item?.public_ipv4 ?? ''}|${item?.public_ipv6 ?? ''}` +
      `|${h.desired_config_version ?? ''}|${h.applied_config_version ?? ''}|${h.applied_digest ?? ''}|${h.inbound_error ?? ''}` +
      `|${h.actual_listen ?? ''}|${h.ssh_host_key_fp ?? ''}|${h.ssh_listening ?? ''}|${h.ssh_actual_mode ?? ''}|${h.ssh_error ?? ''}` +
      `|${allowInbound}|${allowOps}|${h.policy_source ?? ''}|${h.retired_gen ?? ''}` +
      `|${h.modules ? fingerprintField(h.modules) : ''}` +
      `|${h.capabilities ? fingerprintField(h.capabilities) : ''}` +
      `|${h.inbound ? fingerprintField(h.inbound) : ''}` +
      `|${h.public ? fingerprintField(h.public) : ''}`;
  }
  return parts.join('\n');
}
