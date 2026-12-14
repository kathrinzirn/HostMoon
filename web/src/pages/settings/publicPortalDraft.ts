export const scopeFields = {
  // hm:if network
  china: 'public_china_source_host_ids',
  global: 'public_global_source_host_ids',
  // hm:end
} as const;

export type PublicScope = keyof typeof scopeFields;
type ScopeField = typeof scopeFields[PublicScope];

export const portalLabels = {
  enabled: '游客面板',
  site_title: '页面标题',
  subtitle: '副标题',
  announcement: '顶部公告',
  default_theme: '默认主题',
  show_nodes_tab: '主机指标',
  // hm:if network
  show_network_tab: '网络监控',
  show_network_alerts: '网络告警',
  // hm:end
  // hm:if network
  show_compare_in_public: '多线对比',
  show_mesh_in_public: '节点互测',
  show_china_traces: '中国四网逐跳路由',
  show_global_traces: '全球网络逐跳路由',
  global_mesh_only_selected: '限定互测对端',
  public_china_source_host_ids: '中国四网',
  public_global_source_host_ids: '全球网络',
  // hm:end
};

type PortalField = keyof typeof portalLabels;
type TextField = 'site_title' | 'subtitle' | 'announcement' | 'default_theme';
export type PortalSettings = { projection_version: number }
  & Record<TextField, string>
  & Record<ScopeField, string[]>
  & Record<Exclude<PortalField, TextField | ScopeField>, boolean>;

export function uniqueIDs(ids: string[] = []) {
  return [...new Set(ids.map(id => id.trim()).filter(Boolean))];
}

export function normalizePortal(raw: PortalSettings): PortalSettings {
  if (!Number.isSafeInteger(raw?.projection_version) || raw.projection_version < 0) {
    throw new Error('未取得有效的游客面板版本，请重新读取');
  }
  return {
    ...raw,
    // hm:if network
    public_china_source_host_ids: uniqueIDs(raw.public_china_source_host_ids),
    public_global_source_host_ids: uniqueIDs(raw.public_global_source_host_ids),
    global_mesh_only_selected: !!raw.global_mesh_only_selected,
    show_network_alerts: raw.show_network_alerts !== false,
    show_china_traces: raw.show_china_traces === true,
    show_global_traces: raw.show_global_traces === true,
    // hm:end
  };
}

export function setMember(ids: string[], id: string, included: boolean) {
  if (included === ids.includes(id)) return ids;
  return included ? [...ids, id] : ids.filter(item => item !== id);
}

function sameIDs(left: string[], right: string[]) {
  if (left.length !== right.length) return false;
  const ids = new Set(left);
  return right.every(id => ids.has(id));
}

export function changedFields(base: PortalSettings, draft: PortalSettings) {
  return (Object.keys(portalLabels) as PortalField[]).filter(key => {
    const before = base[key];
    const after = draft[key];
    if (Array.isArray(before) && Array.isArray(after)) return !sameIDs(before, after);
    return before !== after;
  });
}

export function portalChanges(base: PortalSettings, draft: PortalSettings) {
  return Object.fromEntries(changedFields(base, draft).map(key => [key, draft[key]]));
}

// 将本地编辑移到新基线上。名单按节点增删合并，保留其他标签页刚加入或移除的节点。
export function rebasePortal(base: PortalSettings, draft: PortalSettings, latest: PortalSettings): PortalSettings {
  const next = { ...latest, ...portalChanges(base, draft) };
  // hm:if network
  for (const field of Object.values(scopeFields)) {
    if (sameIDs(base[field], latest[field])) {
      next[field] = draft[field];
      continue;
    }
    const original = new Set(base[field]);
    const local = new Set(draft[field]);
    const merged = new Set(latest[field]);
    for (const id of original) if (!local.has(id)) merged.delete(id);
    for (const id of local) if (!original.has(id)) merged.add(id);
    next[field] = [...merged];
  }
  // hm:end
  return next;
}
