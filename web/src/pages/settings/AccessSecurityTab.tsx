import React, { useCallback, useLayoutEffect, useRef, useState } from 'react';
import { Fingerprint, Lock, Monitor, Plus, Trash2 } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { SegmentedControl } from '../../components/SegmentedControl';
// hm:if mcp
import { MCPAccess, mcpDraft, mcpChanges, validateMCPDraft, type MCPDraft, type MCPPolicy } from './MCPAccess';
// hm:end
import { notify, StatusPill } from '../../components/ui/GlassSurface';
import { apiFetch, fmtTime } from '../../api';
import { isPasskeySupported } from '../../webauthn';

const adminModes = [
  { id: 'public', title: '允许公网访问', desc: '任何 IP 都能访问管理端，登录后才能操作。' },
  { id: 'allowlist', title: '白名单和内网', desc: '只允许管理端白名单中的地址和指定的内网访问。' },
  { id: 'lan_only', title: '仅内网', desc: '只允许指定的内网与 Tailnet 网段访问。' },
] as const;

const listFields = ['admin_allow_cidrs', 'lan_allow_cidrs', 'trusted_proxies'] as const;
type ListField = (typeof listFields)[number];

type AccessPolicy = Partial<Record<ListField, string[] | null>>
  // hm:if mcp
  & MCPPolicy
  // hm:end
  & {
    updated_at: string;
    admin_mode: (typeof adminModes)[number]['id'];
  };

interface AccessView {
  policy: AccessPolicy;
  current_client_ip?: string;
  // hm:if mcp
  current_client_is_managed_egress?: boolean;
  // hm:end
}

type AccessDraft = Record<ListField, string>
  // hm:if mcp
  & MCPDraft
  // hm:end
  & Pick<AccessPolicy, 'admin_mode'>;

function accessDraft(policy: AccessPolicy): AccessDraft {
  if (!policy?.updated_at || !adminModes.some(item => item.id === policy.admin_mode)) {
    throw new Error('访问策略数据不完整，请重新读取。');
  }
  return {
    admin_mode: policy.admin_mode,
    // hm:if mcp
    ...mcpDraft(policy),
    // hm:end
    admin_allow_cidrs: (policy.admin_allow_cidrs || []).join('\n'),
    lan_allow_cidrs: (policy.lan_allow_cidrs || []).join('\n'),
    trusted_proxies: (policy.trusted_proxies || []).join('\n'),
  };
}

const parseList = (text: string) => text.split(/[\n,]+/).map((entry) => entry.trim()).filter(Boolean);

// 仅提交发生变化的字段，保留其他模块或客户端的配置。
function accessChanges(policy: AccessPolicy, draft: AccessDraft) {
  const patch: Partial<AccessPolicy> = {};
  if (draft.admin_mode !== policy.admin_mode) patch.admin_mode = draft.admin_mode;
  for (const key of listFields) {
    const values = parseList(draft[key]);
    if (values.join('\n') !== parseList((policy[key] || []).join('\n')).join('\n')) patch[key] = values;
  }
  let hiddenList: Partial<AccessDraft> | undefined;
  // hm:if mcp
  const changes = mcpChanges(policy, draft);
  Object.assign(patch, changes.patch);
  hiddenList = changes.hiddenList;
  // hm:end
  return { patch, hiddenList };
}

function AccessPolicyPanel({ active }: { active: boolean }) {
  const [editor, setEditor] = useState<{ view: AccessView; draft: AccessDraft } | null>(null);
  const [busy, setBusy] = useState<'reading' | 'saving' | null>('reading');
  const [issue, setIssue] = useState<{ message: string; reload: boolean } | null>(null);
  const pending = useRef(false);
  const wasActive = useRef(false);
  const { patch, hiddenList } = editor ? accessChanges(editor.view.policy, editor.draft) : { patch: {}, hiddenList: undefined };
  const dirty = Object.keys(patch).length > 0;
  const hasDraft = dirty || hiddenList !== undefined;

  const sync = useCallback(async (write?: ReturnType<typeof accessChanges>) => {
    if (pending.current) return;
    pending.current = true;
    setBusy(write ? 'saving' : 'reading');
    setIssue(null);
    const conflict = { message: '访问策略已被修改。草稿已保留，请核对后重新读取。', reload: true };
    try {
      let saved: AccessPolicy | undefined;
      if (write) {
        try {
          saved = await apiFetch<AccessPolicy>('/api/v1/settings/access', {
            method: 'PUT', body: JSON.stringify(write.patch),
          });
        } catch (error: any) {
          if (error?.status === 409) {
            setIssue(conflict);
            return;
          }
          if (error?.status >= 400 && error.status < 500 && error.status !== 408) {
            setIssue({ message: error.message || '保存失败，请检查填写的内容。', reload: false });
            return;
          }
          // 请求中断时服务端可能已经写入，回读核对，不自动重发。
        }
      }

      let view: AccessView;
      let verified = false;
      try {
        view = await apiFetch<AccessView>('/api/v1/settings/access', { cache: 'no-store' });
        verified = true;
      } catch (error) {
        if (!saved?.updated_at) throw error;
        view = { policy: saved };
        setIssue({ message: '策略已保存，暂时无法确认当前来源。', reload: true });
      }
      const draft = accessDraft(view.policy);
      if (write) {
        const matches = (Object.keys(write.patch) as (keyof AccessPolicy)[]).every((key) => {
          const value = write.patch[key];
          if (key === 'updated_at') return true;
          if (Array.isArray(value)) return JSON.stringify(value) === JSON.stringify(view.policy[key] ?? []);
          return value === view.policy[key];
        });
        // 其他人可能在保存与回读之间修改了名单。旧草稿不能套用新版本号再提交。
        if (saved?.updated_at && saved.updated_at !== view.policy.updated_at) {
          setIssue(conflict);
          return;
        }
        if (!matches || view.policy.updated_at === write.patch.updated_at || (!saved?.updated_at && write.hiddenList)) {
          setIssue({ message: '未能确认保存结果，草稿已保留。请重新读取后核对。', reload: true });
          return;
        }
        if (write.hiddenList) Object.assign(draft, write.hiddenList);
        if (verified) notify.success('访问策略已保存');
      }
      setEditor({ view, draft });
    } catch {
      setIssue({
        message: write ? '未能确认保存结果，草稿已保留。请重新读取后核对。' : '无法读取访问策略，请重试。',
        reload: true,
      });
    } finally {
      pending.current = false;
      setBusy(null);
    }
  }, []);

  useLayoutEffect(() => {
    const opening = active && !wasActive.current;
    wasActive.current = active;
    if (opening && !hasDraft && !pending.current) {
      setEditor(null);
      void sync();
    }
  }, [active, hasDraft, sync]);

  if (!active) return null;
  if (!editor) return (
    <div className="hm-card h-fit p-5 flex flex-wrap items-center justify-between gap-3" role="status">
      {busy ? '正在读取访问策略…' : (
        <>
          <span className="text-hm-error">{issue?.message}</span>
          <GlassButton size="sm" onClick={() => sync()}>重新读取</GlassButton>
        </>
      )}
    </div>
  );

  const { view, draft } = editor;
  const locked = !!busy || !!issue?.reload;
  let validation = '';
  // hm:if mcp
  validation = validateMCPDraft(draft, draft.admin_allow_cidrs);
  // hm:end

  function edit(changes: Partial<AccessDraft>) {
    if (locked) return;
    setIssue(null);
    setEditor((prev) => prev && { ...prev, draft: { ...prev.draft, ...changes } });
  }

  function listInput(key: ListField, label: string) {
    return (
      <label className="block min-w-0 text-[var(--hm-muted)]">
        {label}
        <textarea
          rows={key === 'trusted_proxies' ? 2 : 3}
          value={draft[key]}
          onChange={(e) => edit({ [key]: e.target.value })}
          placeholder="每行一个 IP 或网段"
          className="hm-input mt-1 block w-full p-2.5 font-mono"
        />
      </label>
    );
  }

  return (
    <form
      className="hm-card min-w-0 h-fit p-4 md:p-5 space-y-4"
      aria-busy={!!busy}
      onSubmit={(event) => {
        event.preventDefault();
        if (locked || !dirty || validation) return;
        void sync({ patch: { ...patch, updated_at: view.policy.updated_at }, hiddenList });
      }}
    >
      <fieldset
        disabled={locked}
        className="grid min-w-0 grid-cols-1 gap-5 @[740px]/access:[&:has(>section+section)]:grid-cols-2"
      >
        <section className="min-w-0 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="flex items-center gap-2 font-semibold text-sm text-[var(--hm-text)]">
              <Monitor className="size-4 text-hm-accent" />管理端访问范围
            </h3>
            <span className="text-[var(--hm-muted)] text-[11px] break-all">
              当前 IP <span className="font-mono">{view.current_client_ip || '未知'}</span>
            </span>
          </div>
          <div className="space-y-2">
            <SegmentedControl
              aria-label="管理端访问范围"
              fill
              className="[&_.hm-seg-option]:!px-1"
              value={draft.admin_mode}
              options={adminModes.map(({ id, title }) => ({ value: id, label: title }))}
              onChange={(mode) => edit({ admin_mode: mode })}
            />
            <p className="leading-relaxed text-[var(--hm-muted)]">
              {adminModes.find((item) => item.id === draft.admin_mode)?.desc}
            </p>
          </div>
          {listInput('admin_allow_cidrs', '管理端白名单')}
          {listInput('lan_allow_cidrs', '内网与 Tailnet 网段')}
          {listInput('trusted_proxies', '可信代理（用于识别真实来源 IP）')}
        </section>

        {/* hm:if mcp */}
        <MCPAccess view={view} draft={draft} edit={edit} locked={locked} validation={validation} hiddenList={hiddenList} />
        {/* hm:end */}
      </fieldset>

      {issue && (
        <div role="alert" className="flex flex-wrap items-center justify-between gap-2 text-hm-error break-words">
          <span className="min-w-0">{issue.message}</span>
          {issue.reload && (
            <GlassButton type="button" size="sm" disabled={!!busy} onClick={() => sync()}>
              {hasDraft ? '放弃修改并重新读取' : '重新读取'}
            </GlassButton>
          )}
        </div>
      )}
      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 pt-3 border-t border-[var(--hm-border)]">
        <span role="status" className={hasDraft ? 'text-hm-warn' : 'text-[var(--hm-muted)]'}>
          {busy === 'reading' ? '正在读取访问策略…' : dirty ? '有未保存的修改，保存后一起生效。'
            : hiddenList !== undefined ? '单独名单有未保存的修改。' : '保存时会检查你能否继续访问管理端。'}
        </span>
        <GlassButton type="submit" size="sm" material="tinted" className="hm-primary mobile:w-full shrink-0"
          disabled={locked || !dirty || !!validation}>
          {busy === 'saving' ? '保存中…' : '保存访问策略'}
        </GlassButton>
      </div>
    </form>
  );
}

export interface PasskeyItem {
  id: string;
  name: string;
  created_at: string;
  last_used_at?: string;
}

export interface AccessSecurityTabProps {
  rootCAStatusNode: React.ReactNode;
  active: boolean;
  passkeys: PasskeyItem[];
  newPasskeyName: string;
  setNewPasskeyName: (value: string) => void;
  passkeyBusy: boolean;
  passwordEnabled: boolean;
  handleAddPasskey: () => Promise<void> | void;
  handleDeletePasskey: (pk: { id: string; name: string }) => void;
  oldPwd: string;
  setOldPwd: (value: string) => void;
  newPwd: string;
  setNewPwd: (value: string) => void;
  pwdSaving: boolean;
  changePassword: (e: React.FormEvent) => Promise<void> | void;
  handleDisablePassword: () => void;
}

export const AccessSecurityTab: React.FC<AccessSecurityTabProps> = ({
  rootCAStatusNode,
  active,
  passkeys,
  newPasskeyName,
  setNewPasskeyName,
  passkeyBusy,
  passwordEnabled,
  handleAddPasskey,
  handleDeletePasskey,
  oldPwd,
  setOldPwd,
  newPwd,
  setNewPwd,
  pwdSaving,
  changePassword,
  handleDisablePassword,
}) => (
  <div hidden={!active} className="space-y-4">
    {active && rootCAStatusNode}
    <div className="@container/access space-y-4 text-xs">
      <AccessPolicyPanel active={active} />

      {/* Passkey 免密登录与密码管理 */}
      {active && <div className="grid grid-cols-1 @[600px]/access:grid-cols-2 gap-4">
        <div className="hm-card p-4 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <h3 className="font-semibold text-sm text-[var(--hm-text)] flex items-center gap-2 min-w-0">
              <Fingerprint className="w-4 h-4 text-hm-accent shrink-0" /> <span className="truncate">Passkey 登录</span>
            </h3>
            <StatusPill tone="neutral" className="font-mono text-[10.5px]">
              {passkeys.length} 已绑定
            </StatusPill>
          </div>

          {!isPasskeySupported() ? (
            <div className="p-2.5 rounded-xl bg-hm-caution/12 border border-hm-caution/30 text-hm-warn text-[11px]">
              当前浏览器或非 HTTPS 环境不支持 WebAuthn Passkey。
            </div>
          ) : (
            <div className="flex flex-wrap items-center gap-2 min-w-0">
              <input
                value={newPasskeyName}
                onChange={(e) => setNewPasskeyName(e.target.value)}
                placeholder="如 MacBook Pro"
                aria-label="Passkey 设备名称"
                className="hm-input flex-1 min-w-[148px] h-8 px-3"
              />
              <GlassButton
                size="sm"
                material="tinted"
                disabled={passkeyBusy}
                icon={<Plus />}
                iconPosition="start"
                onClick={handleAddPasskey}
                className="hm-primary shrink-0"
              >
                {passkeyBusy ? '验证中...' : '添加'}
              </GlassButton>
            </div>
          )}

          <div className="space-y-2">
            {passkeys.map((pk) => {
              const lastProtected = !passwordEnabled && passkeys.length <= 1;
              return (
                <div key={pk.id} className="p-2.5 rounded-xl hm-card-subtle flex items-center justify-between gap-2">
                  <div className="min-w-0">
                    <div className="font-medium text-[var(--hm-text)] truncate">{pk.name}</div>
                    <div className="text-[10px] text-[var(--hm-muted)] font-mono tabular-nums">
                      创建 {fmtTime(pk.created_at)}{pk.last_used_at ? ` · 最近 ${fmtTime(pk.last_used_at)}` : ''}
                    </div>
                  </div>
                  <button
                    type="button"
                    disabled={lastProtected}
                    aria-label={lastProtected ? '密码已关闭，无法移除最后一个 Passkey' : `移除 Passkey ${pk.name}`}
                    title={lastProtected ? '密码已关闭，无法移除最后一个 Passkey' : '移除此 Passkey'}
                    onClick={() => handleDeletePasskey(pk)}
                    className="hm-pill-btn size-7 !p-0 mobile:size-9 hover:!text-hm-error hover:!border-hm-negative/40 disabled:opacity-35 disabled:cursor-not-allowed shrink-0"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
              );
            })}
            {passkeys.length === 0 && (
              <div className="text-center text-[var(--hm-muted)] py-2">尚未绑定 Passkey</div>
            )}
          </div>
        </div>

        <form onSubmit={changePassword} className="hm-card p-4 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <h3 className="font-semibold text-sm text-[var(--hm-text)] flex items-center gap-2 min-w-0">
              <Lock className="w-4 h-4 text-hm-warn shrink-0" /> <span className="truncate">{passwordEnabled ? '管理员密码' : '密码登录已关闭'}</span>
            </h3>
            {!passwordEnabled && (
              <StatusPill tone="ok" className="text-[10px]">
                纯 Passkey
              </StatusPill>
            )}
          </div>

          {passwordEnabled ? (
            <>
              <input type="password" autoComplete="current-password" required value={oldPwd} onChange={(e) => setOldPwd(e.target.value)} placeholder="当前密码" className="hm-input w-full h-10 px-3" />
              <input type="password" autoComplete="new-password" required minLength={10} value={newPwd} onChange={(e) => setNewPwd(e.target.value)} placeholder="新密码（至少 10 位）" className="hm-input w-full h-10 px-3" />
              <GlassButton
                type="submit"
                size="sm"
                material="tinted"
                disabled={pwdSaving}
                className="w-full hm-primary"
              >
                {pwdSaving ? '更新中…' : '更新密码'}
              </GlassButton>
              {passkeys.length > 0 && (
                <GlassButton
                  size="sm"
                  material="clear"
                  tone="danger"
                  onClick={handleDisablePassword}
                  className="w-full"
                >
                  删除密码（仅保留 Passkey 登录）
                </GlassButton>
              )}
            </>
          ) : (
            <>
              <input type="password" autoComplete="new-password" required minLength={10} value={newPwd} onChange={(e) => setNewPwd(e.target.value)} placeholder="如需恢复，请输入新密码（至少 10 位）" className="hm-input w-full h-10 px-3" />
              <GlassButton
                type="submit"
                size="sm"
                material="clear"
                disabled={pwdSaving}
                className="w-full"
              >
                {pwdSaving ? '更新中…' : '重新设置密码'}
              </GlassButton>
            </>
          )}
        </form>
      </div>}
    </div>
  </div>
);

export default AccessSecurityTab;
