import { GlassButton } from '@/components/ui/GlassPrimitives';
import { changedFields, portalLabels } from './publicPortalDraft';
// hm:if network
import { scopeFields } from './publicPortalDraft';
// hm:end
import type { PublicPortalEditor } from './usePublicPortalSettings';

interface HostLabel {
  id: string;
  name: string;
  public?: { public_alias?: string };
}

export function PortalPublishStatus({ portal, hosts }: { portal: PublicPortalEditor; hosts: HostLabel[] }) {
  if (!portal.state) return null;
  const { base, draft, conflict } = portal.state;
  const changes = changedFields(base, draft);
  const names = new Map(hosts.map(h => [h.id, h.public?.public_alias ? `${h.public.public_alias}（${h.name}）` : h.name]));
  const describe = (value: string | boolean | string[]) => {
    if (Array.isArray(value)) return value.map(id => names.get(id) || id).join('、') || '无';
    if (typeof value === 'boolean') return value ? '开启' : '关闭';
    return value || '空';
  };
  const latest = conflict?.latest;
  const busy = portal.pending || portal.saving || portal.reading;
  return (
    <div className="space-y-3">
      {conflict && (
        <div role="alert" className="space-y-2 rounded-xl p-3 bg-hm-caution/12 text-hm-warn break-words">
          <strong>其他操作已更新配置，当前草稿已保留。逐台保存和发布已暂停。</strong>
          {latest && (
            <>
              <p>服务器版本 v{base.projection_version} → v{latest.projection_version}</p>
              {changedFields(base, latest).map(field => (
                <div key={field}>
                  {portalLabels[field]} · 新版「{describe(latest[field])}」 · 当前草稿「{describe(draft[field])}」
                </div>
              ))}
            </>
          )}
          <p>合并会保留你改过的字段和节点增删，其余采用新版。请核对合并结果后再发布。</p>
          <div className="flex flex-wrap gap-2">
            <GlassButton size="sm" disabled={busy} onClick={() => void portal.resolveConflict(true)}>重读并合并草稿</GlassButton>
            <GlassButton size="sm" disabled={busy} onClick={() => void portal.resolveConflict(false)}>放弃草稿并重读</GlassButton>
          </div>
        </div>
      )}
      <div className="hm-card-subtle p-3 space-y-1.5 text-[var(--hm-muted)] break-words" aria-live="polite">
        {/* hm:if network */}
        <div className="font-medium text-[var(--hm-text)]">
          发布后的网络范围{!draft.enabled ? '（游客面板已停用）' : !draft.show_network_tab ? '（网络监控已关闭）' : ''}
        </div>
        {Object.values(scopeFields).map(field => {
          const before = new Set(base[field]);
          const after = new Set(draft[field]);
          const added = draft[field].filter(id => !before.has(id));
          const removed = base[field].filter(id => !after.has(id));
          return (
            <div key={field}>
              <span>{portalLabels[field]}（{after.size}）{describe(draft[field])}</span>
              {!!added.length && <span className="ml-2 text-hm-ok">新增 {describe(added)}</span>}
              {!!removed.length && <span className="ml-2 text-hm-warn">移除 {describe(removed)}</span>}
            </div>
          );
        })}
        {/* hm:end */}
        {changes.length ? <p>已修改 · {changes.map(key => portalLabels[key]).join('、')}</p> : <p>当前配置已发布</p>}
      </div>
      <div className="flex flex-wrap gap-2 justify-end items-center">
        <GlassButton size="sm" material="tinted" className="hm-primary mobile:w-full"
          disabled={busy || !!conflict || !changes.length} onClick={() => void portal.publish()}>
          {portal.pending ? '正在保存节点范围…' : portal.saving ? '正在发布…' : '发布游客面板配置'}
        </GlassButton>
      </div>
    </div>
  );
}
