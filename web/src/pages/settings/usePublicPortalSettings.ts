import { useCallback, useRef, useState } from 'react';
import { apiFetch } from '../../api';
import { notify } from '../../components/ui/GlassSurface';
import {
  changedFields, normalizePortal, portalChanges, rebasePortal, scopeFields, setMember,
  // hm:if network
  uniqueIDs,
  // hm:end
  type PortalSettings, type PublicScope,
} from './publicPortalDraft';

const endpoint = '/api/v1/settings/public-portal';
const readPortal = async () => normalizePortal(await apiFetch<PortalSettings>(endpoint, { cache: 'no-store' }));

interface PortalState {
  base: PortalSettings;
  draft: PortalSettings;
  conflict?: { latest?: PortalSettings };
}

interface Toggle {
  scope: PublicScope;
  id: string;
  included: boolean;
  editedAgain?: boolean;
}

export function usePublicPortalSettings(setErr: (message: string) => void, setMsg: (message: string) => void) {
  const [state, setState] = useState<PortalState | null>(null);
  const current = useRef<PortalState | null>(null);
  const readSeq = useRef(0);
  const pending = useRef(new Map<string, Toggle>());
  const publishing = useRef(false);
  // hm:if network
  const queue = useRef(Promise.resolve());
  const [pendingKeys, setPendingKeys] = useState<string[]>([]);
  // hm:end
  const [saving, setSaving] = useState(false);
  const [reading, setReading] = useState(false);

  // 同步更新事件处理器和队列共同读取的快照，连点和异步回执不依赖上一次渲染。
  const commit = useCallback((next: PortalState) => {
    current.current = next;
    setState(next);
  }, []);

  const load = useCallback(async () => {
    if (pending.current.size || publishing.current) return;
    const seq = ++readSeq.current;
    const latest = await readPortal();
    if (seq !== readSeq.current) return;
    const view = current.current;
    if (!view || !changedFields(view.base, view.draft).length) {
      commit({ base: latest, draft: latest });
    } else if (view.base.projection_version !== latest.projection_version) {
      commit({ ...view, conflict: { latest } });
    }
  }, [commit]);

  const resolveConflict = async (keep: boolean) => {
    const view = current.current;
    if (!view?.conflict || reading || pending.current.size || publishing.current) return;
    const seq = ++readSeq.current;
    setReading(true);
    try {
      const latest = await readPortal();
      if (seq !== readSeq.current) return;
      const draft = rebasePortal(keep ? view.base : view.draft, current.current!.draft, latest);
      commit({ base: latest, draft });
      setErr('');
    } catch (error) {
      setErr(error instanceof Error ? error.message : '读取最新配置失败');
    } finally {
      setReading(false);
    }
  };

  const edit = (patch: Partial<PortalSettings>) => {
    const view = current.current;
    if (view) commit({ ...view, draft: { ...view.draft, ...patch } });
  };

  // hm:if network
  const updateScope = (scope: PublicScope, ids: string[]) => {
    const view = current.current;
    if (!view) return;
    const field = scopeFields[scope];
    const next = uniqueIDs(ids);
    for (const op of pending.current.values()) {
      if (op.scope === scope && next.includes(op.id) !== view.draft[field].includes(op.id)) op.editedAgain = true;
    }
    edit({ [field]: next });
  };

  const toggleDraft = (scope: PublicScope, id: string) => {
    const ids = current.current?.draft[scopeFields[scope]];
    if (ids) updateScope(scope, setMember(ids, id, !ids.includes(id)));
  };
  // hm:end

  const write = async (op?: Toggle) => {
    const view = current.current;
    if (!view || view.conflict) return;
    const { base, draft } = view;
    // 逐台切换只提交服务端基线中这一个节点的变更。批量草稿仅由显式发布提交。
    const field = op && scopeFields[op.scope];
    const submitted = op && field
      ? { ...base, [field]: setMember(base[field], op.id, op.included) }
      : draft;
    const changes = portalChanges(base, submitted);
    if (!Object.keys(changes).length) return;
    setErr('');
    setMsg('');
    try {
      const saved = normalizePortal(await apiFetch<PortalSettings>(endpoint, {
        method: 'PUT',
        body: JSON.stringify({ projection_version: base.projection_version, ...changes }),
      }));
      if (saved.projection_version <= base.projection_version) throw new Error('未收到更新后的配置版本，请重新读取');
      commit({ base: saved, draft: rebasePortal(submitted, current.current!.draft, saved) });
      if (!op) {
        setMsg('游客面板配置已发布');
        notify.success('游客面板配置已发布');
      }
    } catch (error: any) {
      if (error.status === 409) {
        // 其他标签页已经发布。保留所有待写选择，暂停队列，等待用户核对差异。
        commit({ ...current.current!, conflict: {} });
        try {
          const latest = await readPortal();
          commit({ ...current.current!, conflict: { latest } });
        } catch {
          setErr('配置版本已变化，读取新版失败。草稿已保留，请重新读取。');
          return;
        }
      } else if (op && field && !op.editedAgain) {
        const ids = current.current!.draft[field];
        edit({ [field]: setMember(ids, op.id, !op.included) });
      }
      const message = error.message || '更新游客面板配置失败';
      setErr(message);
      notify.error(op ? '节点展示范围未更新' : '发布失败', message);
    }
  };

  const publish = async () => {
    if (pending.current.size || publishing.current || current.current?.conflict) return;
    ++readSeq.current;
    publishing.current = true;
    setSaving(true);
    try {
      await write();
    } finally {
      publishing.current = false;
      setSaving(false);
    }
  };

  // hm:if network
  const toggleInstant = async (scope: PublicScope, id: string) => {
    const view = current.current;
    const key = `${scope}:${id}`;
    if (!view || view.conflict || publishing.current || pending.current.has(key)) return;
    ++readSeq.current;
    const field = scopeFields[scope];
    const ids = view.draft[field];
    const op = { scope, id, included: !ids.includes(id) };
    pending.current.set(key, op);
    setPendingKeys([...pending.current.keys()]);
    edit({ [field]: setMember(ids, id, op.included) });
    const run = () => write(op);
    queue.current = queue.current.then(run, run);
    try {
      await queue.current;
    } finally {
      pending.current.delete(key);
      setPendingKeys([...pending.current.keys()]);
    }
  };
  // hm:end

  return {
    state, load, edit, publish, resolveConflict,
    // hm:if network
    updateScope, toggleDraft, toggleInstant,
    locked: (scope: PublicScope, id: string) => saving || !!state?.conflict || pendingKeys.includes(`${scope}:${id}`),
    // hm:end
    saving, reading, pending: pending.current.size > 0,
  };
}

export type PublicPortalEditor = ReturnType<typeof usePublicPortalSettings>;
