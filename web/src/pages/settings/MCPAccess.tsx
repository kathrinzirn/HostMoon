import { Plug } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { SegmentedControl } from '../../components/SegmentedControl';
import { Switch } from '../../components/ui/GlassControls';
import { StatusPill } from '../../components/ui/GlassSurface';

const allowlistModes = [
  { value: 'independent', label: '单独设置', description: '只使用 MCP 白名单。留空时仍受下方开关限制。' },
  { value: 'admin', label: '共用管理端', description: '使用管理端白名单，名单更新后 MCP 同步生效。' },
  { value: 'combined', label: '合并两份名单', description: 'MCP 接受任一名单中的地址。管理端权限不变。' },
] as const;

type AllowlistMode = (typeof allowlistModes)[number]['value'];

export interface MCPPolicy {
  mcp_allow_cidrs?: string[] | null;
  mcp_public_enabled: boolean;
  mcp_require_pq: boolean;
  mcp_managed_egress_only?: boolean;
  mcp_allowlist_mode?: AllowlistMode;
}

export type MCPDraft = Omit<MCPPolicy, 'mcp_allow_cidrs'> & {
  mcp_allowlist_mode: AllowlistMode;
  mcp_allow_cidrs: string;
  clearBlankEntries?: boolean;
};

export function mcpDraft(policy: MCPPolicy): MCPDraft {
  const mode = policy?.mcp_allowlist_mode === undefined ? 'independent' : policy.mcp_allowlist_mode;
  if (!allowlistModes.some(item => item.value === mode)
    || typeof policy.mcp_public_enabled !== 'boolean' || typeof policy.mcp_require_pq !== 'boolean') {
    throw new Error('访问策略数据不完整，请重新读取。');
  }
  return {
    mcp_public_enabled: policy.mcp_public_enabled,
    mcp_require_pq: policy.mcp_require_pq,
    mcp_managed_egress_only: policy.mcp_managed_egress_only,
    mcp_allowlist_mode: mode,
    mcp_allow_cidrs: (policy.mcp_allow_cidrs || []).join('\n'),
  };
}

const parseList = (text: string) => text.split(/[\n,]+/).map((entry) => entry.trim()).filter(Boolean);

// 共用管理端时保留独立名单，隐藏的草稿不随表单写入。
export function mcpChanges(policy: MCPPolicy, draft: MCPDraft) {
  const patch: Partial<MCPPolicy> = {};
  if (draft.mcp_public_enabled !== policy.mcp_public_enabled) patch.mcp_public_enabled = draft.mcp_public_enabled;
  if (draft.mcp_require_pq !== policy.mcp_require_pq) patch.mcp_require_pq = draft.mcp_require_pq;
  if (typeof policy.mcp_managed_egress_only === 'boolean' && draft.mcp_managed_egress_only !== policy.mcp_managed_egress_only) {
    patch.mcp_managed_egress_only = draft.mcp_managed_egress_only;
  }
  if (policy.mcp_allowlist_mode && draft.mcp_allowlist_mode !== policy.mcp_allowlist_mode) {
    patch.mcp_allowlist_mode = draft.mcp_allowlist_mode;
  }
  let hiddenList: Partial<MCPDraft> | undefined;
  const values = parseList(draft.mcp_allow_cidrs);
  if (draft.clearBlankEntries || values.join('\n') !== parseList((policy.mcp_allow_cidrs || []).join('\n')).join('\n')) {
    if (draft.mcp_allowlist_mode === 'admin') {
      hiddenList = { mcp_allow_cidrs: draft.mcp_allow_cidrs, clearBlankEntries: draft.clearBlankEntries };
    } else {
      patch.mcp_allow_cidrs = values;
    }
  }
  return { patch, hiddenList };
}

export function validateMCPDraft(draft: MCPDraft, adminList: string) {
  if (parseList(adminList).length) return '';
  if (draft.mcp_allowlist_mode === 'admin') return '请先填写管理端白名单。';
  if (draft.mcp_allowlist_mode === 'combined' && !parseList(draft.mcp_allow_cidrs).length) {
    return '请在任一白名单中填入 IP 或网段。';
  }
  return '';
}

interface Props {
  view: { policy: MCPPolicy; current_client_is_managed_egress?: boolean };
  draft: MCPDraft;
  edit: (changes: Partial<MCPDraft>) => void;
  locked: boolean;
  validation: string;
  hiddenList?: Partial<MCPDraft>;
}

export function MCPAccess({ view, draft, edit, locked, validation, hiddenList }: Props) {
  const shared = draft.mcp_allowlist_mode === 'admin';
  const matched = view.current_client_is_managed_egress;
  const blankList = !shared && !draft.clearBlankEntries && !!view.policy.mcp_allow_cidrs?.length
    && view.policy.mcp_allow_cidrs.every((item) => !item.trim()) && !parseList(draft.mcp_allow_cidrs).length;
  return (
    <section className="min-w-0 space-y-3 border-t border-[var(--hm-border)] pt-4 @[740px]/access:pt-0 @[740px]/access:border-t-0 @[740px]/access:border-l @[740px]/access:pl-5">
      <h3 className="flex items-center gap-2 font-semibold text-sm text-[var(--hm-text)]">
        <Plug className="size-4 text-hm-accent" />MCP 访问限制
      </h3>
      <div className="space-y-2">
        <SegmentedControl<AllowlistMode>
          aria-label="MCP 白名单"
          fill
          className="[&_.hm-seg-option]:!px-1"
          value={draft.mcp_allowlist_mode}
          options={allowlistModes.map(({ value, label }) => ({
            value, label, disabled: !view.policy.mcp_allowlist_mode && value !== 'independent',
          }))}
          onChange={(mode) => edit({ mcp_allowlist_mode: mode })}
        />
        <p className="leading-relaxed text-[var(--hm-muted)]">
          {allowlistModes.find((item) => item.value === draft.mcp_allowlist_mode)?.description}
          {!view.policy.mcp_allowlist_mode && ' 当前版本只支持单独设置。'}
        </p>
      </div>
      {!shared && (
        <label className="block min-w-0 text-[var(--hm-muted)]">
          MCP 白名单
          <textarea
            id="hm-mcp-allow-cidrs"
            rows={3}
            value={draft.mcp_allow_cidrs}
            onChange={e => edit({ mcp_allow_cidrs: e.target.value })}
            placeholder="每行一个 IP 或网段"
            className="hm-input mt-1 block w-full p-2.5 font-mono"
          />
        </label>
      )}
      {blankList && (
        <div className="flex flex-wrap items-center justify-between gap-2 text-hm-warn" role="alert">
          <span>现有 MCP 白名单只有空行，单独使用时会拒绝所有地址。可填写地址或清除空白项。</span>
          <GlassButton type="button" size="sm" onClick={() => edit({ mcp_allow_cidrs: '', clearBlankEntries: true })}>
            清除空白项
          </GlassButton>
        </div>
      )}
      {validation && <p role="alert" className="text-hm-error">{validation}</p>}
      {hiddenList !== undefined && (
        <p className="text-hm-warn">MCP 白名单的草稿已保留，切回单独设置后可保存。</p>
      )}
      <div className="grid gap-3">
        <Switch
          size="sm"
          label="允许公网访问 MCP"
          description="关闭后，只有指定的内网与 Tailnet 网段能访问。"
          checked={draft.mcp_public_enabled}
          disabled={locked}
          onChange={(checked) => edit({ mcp_public_enabled: checked })}
        />
        <div className="space-y-1.5">
          {typeof draft.mcp_managed_egress_only === 'boolean' ? (
            <Switch
              size="sm"
              label="仅允许已纳管节点 IP 访问"
              description="来源 IP 还须匹配在线节点的出口 IP。仍需验证 Token。"
              checked={draft.mcp_managed_egress_only}
              disabled={locked}
              onChange={(checked) => edit({ mcp_managed_egress_only: checked })}
            />
          ) : (
            <p className="text-[var(--hm-muted)]">仅允许已纳管节点 IP 访问 · 当前版本暂不可用</p>
          )}
          {typeof matched === 'boolean' && (
            <div className="pl-[50px]" role="status">
              <StatusPill tone={matched ? 'ok' : 'neutral'}>
                {matched ? '当前浏览器已匹配节点出口' : '当前浏览器未匹配节点出口'}
              </StatusPill>
            </div>
          )}
        </div>
        <div className="border-t border-[var(--hm-border)] pt-3">
          <Switch
            size="sm"
            label="要求后量子加密（ML-KEM）"
            description="开启后，连接 MCP 和订阅事件都必须通过 TLS 1.3 协商 ML-KEM。"
            checked={draft.mcp_require_pq}
            disabled={locked}
            onChange={(checked) => edit({ mcp_require_pq: checked })}
          />
          <p className="mt-2 pl-[50px] text-[11px] leading-relaxed text-[var(--hm-muted)] break-words">
            若由 Nginx 终止 TLS，请先将其加入可信代理，并在 /mcp 和 /events/stream
            两个入口用实际握手结果覆盖客户端传入的 X-HostMoon-TLS-Protocol、X-HostMoon-TLS-Curve
            和 X-HostMoon-TLS-Cipher。代理未提供协议或协商组时连接会被拒绝，提供的密码套件必须为 TLS_AES_256_GCM_SHA384。
          </p>
        </div>
      </div>
    </section>
  );
}
