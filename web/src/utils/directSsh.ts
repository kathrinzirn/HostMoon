// HostMoon 一键直连免密 SSH：零预配三端命令渲染纯函数、严格校验与类型契约

export type DirectSSHTemplateId = 'unix_k1' | 'win_ps' | 'unix_legacy' | 'win_ps_compat';

export interface DirectSSHAddressCandidate {
  addr: string;
  port: number;
  label: string;
  family?: 'ipv4' | 'ipv6' | 'dns' | string;
}

export interface DirectSSHGrantResponse {
  grant_id: string;
  token: string;
  username: string;
  host_id: string;
  host_name: string;
  addr: string;
  candidates?: DirectSSHAddressCandidate[];
  port: number;
  host_pub_key: string;
  host_key_fp: string;
  target_user: string;
  mode: string; // b2_shared | b1_dedicated
  expires_at: string;
  lease_sec: number;
}

export interface DirectSSHGrantStatus {
  grant_id: string;
  host_id: string;
  host_name?: string;
  target_user: string;
  mode: string;
  max_lease_sec: number;
  status: 'prepared' | 'consumed' | 'expired' | 'revoked';
  created_at: string;
  expires_at: string;
  consumed_at?: string;
  remote_ip?: string;
  connection_id?: string;
  connection_status?: 'active' | 'closed' | 'revoked';
  closed_at?: string;
  revoked_at?: string;
  revoke_reason?: string;
}

export interface DirectSSHConnection {
  connection_id: string;
  grant_id: string;
  host_id: string;
  host_name?: string;
  actor: string;
  target_user: string;
  remote_ip: string;
  client_version?: string;
  status: 'active' | 'closed' | 'revoked';
  started_at: string;
  last_renewed_at: string;
  lease_until: string;
  session_expires_at: string;
  closed_at?: string;
  close_reason?: string;
}

export interface DirectSSHRevokeStatus {
  connection_id?: string;
  revoked: boolean;
  io_closed: boolean;
  procs_reaped: boolean;
  remaining_conns?: number;
  offline: boolean;
  error?: string;
}

export interface DirectSSHBatchEnableItem {
  host_id: string;
  host_name: string;
  status: 'enabled' | 'already_enabled' | 'skipped' | 'failed';
  reason?: string;
  inbound_opened?: boolean;
  listen_addr?: string;
  ssh_mode?: string;
}

export interface DirectSSHBatchEnableResponse {
  total: number;
  enabled: number;
  skipped: number;
  failed: number;
  results: DirectSSHBatchEnableItem[];
}

export interface DirectSSHMigratePolicyResponse {
  ok: boolean;
  host_id: string;
  listen_addr: string;
  output?: string;
  error?: string;
}

export interface DirectSSHSettings {
  default_ssh_user: string;
  launch_native_terminal?: boolean;
  // hm:if webssh
  web_ssh_enabled?: boolean;
  // hm:end
  updated_at?: string;
}

export type DirectSSHLaunchAction =
  // hm:if webssh
  | 'webssh'
  // hm:end
  | 'native' | 'copy';

export interface NativeSSHTerminalSupport {
  supported: boolean;
  platformLabel: string;
  reason: string;
}

export interface NavigatorLike {
  platform?: string;
  userAgent?: string;
  maxTouchPoints?: number;
  userAgentData?: { platform?: string; mobile?: boolean };
}

export interface HostDirectSSHReadiness {
  ready: boolean;
  canMigratePolicy: boolean;
  policyForbidden: boolean;
  modeLabel: string;
  reason: string;
}

export type DirectSSHPreferredFamily = 'ipv4' | 'ipv6';

export const SSH_NATIVE_TERMINAL_PREF_STORAGE_KEY = 'hm_direct_ssh_launch_native';
export const SSH_NATIVE_TERMINAL_PREF_EVENT = 'hm:direct-ssh-native-pref';
// hm:if webssh
export const SSH_WEB_ENABLED_PREF_STORAGE_KEY = 'hm_direct_ssh_web_enabled';
export const SSH_WEB_ENABLED_PREF_EVENT = 'hm:direct-ssh-web-pref';
// hm:end
export const HOST_IP_FAMILY_PREF_STORAGE_KEY = 'hm_host_ip_family_map';

const VALID_TEMPLATE_IDS = new Set<DirectSSHTemplateId>([
  'unix_k1',
  'win_ps',
  'unix_legacy',
  'win_ps_compat',
]);

const SSH_TOKEN_RE = /^[a-z2-7]{32}$/;
const SSH_URI_STRICT_RE = /^ssh:\/\/hm_[a-z2-7]{32}@(?:[a-z0-9.-]+|\[[0-9a-f:]+\]):\d{1,5}$/;
const SFTP_URI_STRICT_RE = /^sftp:\/\/hm_[a-z2-7]{32}@(?:[a-z0-9.-]+|\[[0-9a-f:]+\]):\d{1,5}$/;
const SSH_BASE64_RE = /^[A-Za-z0-9+/]+={0,2}$/;
const SSH_DNS_LABEL_RE = /^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/;
const SSH_UNIX_USER_RE = /^[a-z_][a-z0-9_-]{0,31}$/;
const SSH_FILE_ID_RE = /^[A-Za-z0-9_-]{1,24}$/;
const SHELL_FORBIDDEN_RE = /[\x00-\x20\x7f'"`$;|&<>()[\]{}\\!#%?*/@]/;

const ED25519_WIRE_PREFIX = new Uint8Array([
  0x00, 0x00, 0x00, 0x0b,
  0x73, 0x73, 0x68, 0x2d, 0x65, 0x64, 0x32, 0x35, 0x35, 0x31, 0x39,
  0x00, 0x00, 0x00, 0x20,
]);

function decodeBase64Strict(b64: string): Uint8Array {
  if (!b64 || b64.length % 4 !== 0 || !SSH_BASE64_RE.test(b64)) {
    throw new Error('SSH 主机公钥不是合法的 base64 编码');
  }
  if (typeof atob === 'function') {
    const bin = atob(b64);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }
  const buf = (globalThis as any).Buffer.from(b64, 'base64');
  return new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
}

function encodeBase64(bytes: Uint8Array): string {
  if (typeof btoa === 'function') {
    let bin = '';
    for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
    return btoa(bin);
  }
  return (globalThis as any).Buffer.from(bytes).toString('base64');
}

export function validateSSHGrantToken(token: string, expectedUsername?: string): string {
  if (typeof token !== 'string' || !SSH_TOKEN_RE.test(token)) {
    throw new Error('生成 SSH 命令失败，请重试');
  }
  if (expectedUsername && expectedUsername !== `hm_${token}`) {
    throw new Error('生成 SSH 命令失败，请重试');
  }
  return token;
}

export function validateSSHPort(port: number): number {
  if (typeof port !== 'number' || !Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error(`SSH 端口号非法：${String(port)}`);
  }
  return port;
}

export function validateSSHUsername(user: string): boolean {
  return typeof user === 'string' && SSH_UNIX_USER_RE.test(user);
}

export function validateEd25519PubKeyBlob(raw: string): string {
  if (typeof raw !== 'string' || !raw) {
    throw new Error('SSH 主机公钥为空');
  }
  const wire = decodeBase64Strict(raw);
  if (wire.length !== 51) {
    throw new Error('Ed25519 SSH 公钥长度非法');
  }
  for (let i = 0; i < ED25519_WIRE_PREFIX.length; i++) {
    if (wire[i] !== ED25519_WIRE_PREFIX[i]) {
      throw new Error('仅允许 ssh-ed25519 主机公钥');
    }
  }
  if (wire.subarray(19, 51).every((b) => b === 0)) {
    throw new Error('SSH 主机公钥材料无效');
  }
  const canonical = encodeBase64(wire);
  if (canonical !== raw) {
    throw new Error('SSH 主机公钥编码未规范化');
  }
  return canonical;
}

function parseStrictIPv4(input: string): string | null {
  const parts = input.split('.');
  if (parts.length !== 4) return null;
  const nums: number[] = [];
  for (const p of parts) {
    if (!/^(0|[1-9]\d{0,2})$/.test(p)) return null;
    const n = Number(p);
    if (n > 255) return null;
    nums.push(n);
  }
  if (nums.every((n) => n === 0)) return null;
  return nums.join('.');
}

function formatCanonicalIPv6(groups: number[]): string {
  let bestStart = -1;
  let bestLen = 0;
  let curStart = -1;
  let curLen = 0;
  for (let i = 0; i < 8; i++) {
    if (groups[i] === 0) {
      if (curStart === -1) curStart = i;
      curLen++;
      if (curLen > bestLen) {
        bestStart = curStart;
        bestLen = curLen;
      }
    } else {
      curStart = -1;
      curLen = 0;
    }
  }
  if (bestLen < 2) return groups.map((g) => g.toString(16)).join(':');
  const left = groups.slice(0, bestStart).map((g) => g.toString(16)).join(':');
  const right = groups.slice(bestStart + bestLen).map((g) => g.toString(16)).join(':');
  return `${left}::${right}`;
}

function parseStrictIPv6(input: string): { addr: string; family: 'ipv4' | 'ipv6' } | null {
  if (!input.includes(':') || input.includes('%') || input.includes('[') || input.includes(']')) return null;
  const halves = input.split('::');
  if (halves.length > 2) return null;

  const parseSeg = (seg: string, allowIPv4Tail: boolean): number[] | null => {
    if (seg === '') return [];
    const tokens = seg.split(':');
    const out: number[] = [];
    for (let i = 0; i < tokens.length; i++) {
      const t = tokens[i];
      if (!t) return null;
      if (allowIPv4Tail && i === tokens.length - 1 && t.includes('.')) {
        const v4 = parseStrictIPv4(t);
        if (!v4) return null;
        const oct = v4.split('.').map(Number);
        out.push((oct[0] << 8) | oct[1], (oct[2] << 8) | oct[3]);
      } else {
        if (!/^[0-9a-fA-F]{1,4}$/.test(t)) return null;
        out.push(parseInt(t, 16));
      }
    }
    return out;
  };

  let groups: number[];
  if (halves.length === 1) {
    const parsed = parseSeg(halves[0], true);
    if (!parsed || parsed.length !== 8) return null;
    groups = parsed;
  } else {
    const left = parseSeg(halves[0], false);
    const right = parseSeg(halves[1], true);
    if (!left || !right) return null;
    const missing = 8 - (left.length + right.length);
    if (missing < 1) return null;
    groups = [...left, ...new Array<number>(missing).fill(0), ...right];
  }
  if (groups.every((g) => g === 0)) return null;

  if (groups.slice(0, 5).every((g) => g === 0) && groups[5] === 0xffff) {
    const a = (groups[6] >> 8) & 0xff;
    const b = groups[6] & 0xff;
    const c = (groups[7] >> 8) & 0xff;
    const d = groups[7] & 0xff;
    if (a === 0 && b === 0 && c === 0 && d === 0) return null;
    return { addr: `${a}.${b}.${c}.${d}`, family: 'ipv4' };
  }
  return { addr: formatCanonicalIPv6(groups), family: 'ipv6' };
}

export function normalizeSSHAddr(raw: string): { addr: string; family: 'ipv4' | 'ipv6' | 'dns' } {
  if (typeof raw !== 'string' || !raw || raw.length > 253 || raw.startsWith('-') || SHELL_FORBIDDEN_RE.test(raw)) {
    throw new Error('SSH 目标地址包含非法字符或格式无效');
  }
  if (raw.includes(':')) {
    const v6 = parseStrictIPv6(raw);
    if (!v6) throw new Error('SSH IPv6 地址格式非法');
    return v6;
  }
  const v4 = parseStrictIPv4(raw);
  if (v4) return { addr: v4, family: 'ipv4' };

  const trimmed = raw.endsWith('.') ? raw.slice(0, -1) : raw;
  if (!trimmed || trimmed.length > 253) throw new Error('SSH 目标域名长度非法');
  const labels = trimmed.split('.');
  if (labels.every((l) => /^\d+$/.test(l)) || labels.some((l) => !SSH_DNS_LABEL_RE.test(l))) {
    throw new Error('SSH 目标地址格式无效');
  }
  return { addr: trimmed.toLowerCase(), family: 'dns' };
}

export function formatKnownHostsTarget(addr: string, port: number): string {
  const norm = normalizeSSHAddr(addr);
  const validPort = validateSSHPort(port);
  return validPort === 22 ? norm.addr : `[${norm.addr}]:${validPort}`;
}

export function deriveSafePowerShellFileId(grantId?: string, hostId?: string): string {
  const clean = (s?: string) =>
    typeof s === 'string'
      ? s.replace(/^(sshg_|grant_|host_)/i, '').replace(/[^A-Za-z0-9_-]/g, '').slice(0, 12)
      : '';
  const id = clean(grantId) || clean(hostId) || 'host';
  if (!SSH_FILE_ID_RE.test(id)) {
    throw new Error('无法派生安全的临时公钥文件名标识');
  }
  return id;
}

export function getValidCandidates(grant: DirectSSHGrantResponse): DirectSSHAddressCandidate[] {
  const out: DirectSSHAddressCandidate[] = [];
  const seen = new Set<string>();
  const rawList =
    Array.isArray(grant.candidates) && grant.candidates.length > 0
      ? grant.candidates
      : [{ addr: grant.addr, port: grant.port, label: 'default' }];

  for (const item of rawList) {
    try {
      const norm = normalizeSSHAddr(item.addr);
      const port = validateSSHPort(item.port);
      const key = `${norm.addr}|${port}`;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push({ addr: norm.addr, port, label: item.label || norm.family, family: norm.family });
    } catch {
      // 跳过格式异常的单个候选地址
    }
  }
  return out;
}

function candidateFamilyPriority(label?: string): number {
  switch (label) {
    case 'public_v4':
    case 'public_v6':
    case 'ssh_listen':
    case 'advertise':
    case 'address':
      return 0;
    case 'tailscale':
      return 1;
    default:
      return 2;
  }
}

/**
 * 按节点卡片当前选中的 IPv4/IPv6 协议栈（及精确公网 IP）优先挑选直连 SSH 候选地址。
 * 若候选列表中不含所选协议族，则平滑回落至首个候选地址。
 */
export function selectPreferredCandidate(
  candidates: readonly DirectSSHAddressCandidate[],
  preferredFamily?: DirectSSHPreferredFamily | null,
  preferredIP?: string | null
): DirectSSHAddressCandidate | null {
  if (!candidates || candidates.length === 0) return null;
  if (!preferredFamily) return candidates[0];

  if (preferredIP && preferredIP.trim()) {
    try {
      const norm = normalizeSSHAddr(preferredIP.trim());
      if (norm.family === preferredFamily) {
        const exact = candidates.find((c) => c.family === preferredFamily && c.addr === norm.addr);
        if (exact) return exact;
      }
    } catch {
      // 忽略异常格式的 preferredIP，继续按协议族回落匹配
    }
  }

  let best: DirectSSHAddressCandidate | null = null;
  let bestPrio = Number.POSITIVE_INFINITY;
  for (const cand of candidates) {
    if (cand.family !== preferredFamily) continue;
    const prio = candidateFamilyPriority(cand.label);
    if (prio < bestPrio) {
      best = cand;
      bestPrio = prio;
    }
  }
  return best || candidates[0];
}

export function loadHostIPFamilyMap(storageLike?: Pick<Storage, 'getItem'> | null): Record<string, 'v4' | 'v6'> {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const raw = store?.getItem(HOST_IP_FAMILY_PREF_STORAGE_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
    const clean: Record<string, 'v4' | 'v6'> = {};
    for (const [k, v] of Object.entries(parsed)) {
      if (v === 'v4' || v === 'v6') clean[k] = v;
    }
    return clean;
  } catch {
    return {};
  }
}

export function saveHostIPFamilyMap(
  map: Record<string, 'v4' | 'v6'>,
  storageLike?: Pick<Storage, 'setItem'> | null
): void {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    store?.setItem(HOST_IP_FAMILY_PREF_STORAGE_KEY, JSON.stringify(map));
  } catch {
    // 忽略存储受限异常
  }
}

export function resolvePreferredHostPublicIP(
  hostId: string | undefined,
  publicIPv4?: string | null,
  publicIPv6?: string | null,
  prefMap?: Record<string, 'v4' | 'v6'> | null,
  fallbackAddress?: string | null
): {
  family: 'v4' | 'v6';
  preferredFamily: DirectSSHPreferredFamily;
  ip: string;
  hasBoth: boolean;
  isPrivateV4: boolean;
} | null {
  let v4 = String(publicIPv4 || '').trim();
  const v6 = String(publicIPv6 || '').trim();
  let isPrivateV4 = false;
  if (!v4 && fallbackAddress && fallbackAddress.trim()) {
    const raw = fallbackAddress.trim().replace(/^\[|\]$/g, '');
    const parsedV4 = parseStrictIPv4(raw);
    if (parsedV4) {
      v4 = parsedV4;
      isPrivateV4 = true;
    }
  }
  if (!v4 && !v6) return null;
  const pref = hostId ? prefMap?.[hostId] : undefined;
  let family: 'v4' | 'v6';
  if (pref === 'v6' && v6) {
    family = 'v6';
  } else if (pref === 'v4' && v4) {
    family = 'v4';
  } else {
    family = v4 ? 'v4' : 'v6';
  }
  return {
    family,
    preferredFamily: family === 'v6' ? 'ipv6' : 'ipv4',
    ip: family === 'v6' ? v6 : v4,
    hasBoth: Boolean(v4 && v6),
    isPrivateV4: family === 'v4' && isPrivateV4,
  };
}

export function formatCandidateLabel(label?: string, family?: string): string {
  switch (label) {
    case 'advertise':
      return '映射地址';
    case 'public_v4':
      return '公网 IPv4';
    case 'public_v6':
      return '公网 IPv6';
    case 'tailscale':
      return 'Tailscale';
    case 'lan_v4':
      return '内网 IPv4';
    case 'lan_v6':
      return '内网 IPv6';
    default:
      if (family === 'ipv6') return 'IPv6';
      if (family === 'ipv4') return 'IPv4';
      if (family === 'dns') return '域名';
      return label || '地址';
  }
}

/**
 * 零预配三端命令渲染纯函数：严格校验全部结构化字段，绝不拼接 host_name 或未验证原始字符串。
 * 切换模板或候选地址直接复用当前未消费 Grant 重渲染，不重复签发。
 */
export function renderDirectSSHCommand(
  grant: DirectSSHGrantResponse,
  templateId: DirectSSHTemplateId,
  overrideCandidate?: Pick<DirectSSHAddressCandidate, 'addr' | 'port'> | null
): string {
  if (!VALID_TEMPLATE_IDS.has(templateId)) {
    throw new Error(`未知 SSH 命令模板：${String(templateId)}`);
  }

  const token = validateSSHGrantToken(grant.token, grant.username);
  const { addr } = normalizeSSHAddr(overrideCandidate ? overrideCandidate.addr : grant.addr);
  const port = validateSSHPort(overrideCandidate ? overrideCandidate.port : grant.port);
  const key = validateEd25519PubKeyBlob(grant.host_pub_key);

  if (templateId === 'unix_k1') {
    return `ssh -F none -t -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com -oUserKnownHostsFile=/dev/null -oGlobalKnownHostsFile=/dev/null -o 'KnownHostsCommand=/bin/echo %H ssh-ed25519 ${key}' -oConnectTimeout=8 -p ${port} -l hm_${token} ${addr}`;
  }

  const kh = formatKnownHostsTarget(addr, port);

  if (templateId === 'win_ps') {
    const fileId = deriveSafePowerShellFileId(grant.grant_id, grant.host_id);
    return `$k="$HOME\\.hm_${fileId}";Set-Content $k "${kh} ssh-ed25519 ${key}\`n" -Encoding Ascii -NoNewline;if($?){ssh -F none -t -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oCheckHostIP=no -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com -oUserKnownHostsFile=~/.hm_${fileId} -oGlobalKnownHostsFile=~/.hm_${fileId} -oConnectTimeout=8 -p ${port} -l hm_${token} ${addr}};Remove-Item $k -Force -EA 0`;
  }

  if (templateId === 'win_ps_compat') {
    return `& { $ErrorActionPreference='Stop'; $PSNativeCommandUseErrorActionPreference=$false; $ssh=(Get-Command ssh.exe -CommandType Application | Select-Object -First 1).Path; $k=New-TemporaryFile; try { $n=$k.Name; if ($n -notmatch '^[A-Za-z0-9._-]+$') { Write-Error 'Invalid temp name' }; Set-Content -LiteralPath $k.FullName -Encoding Ascii -NoNewline -Value "${kh} ssh-ed25519 ${key}\`n"; Push-Location -LiteralPath $k.DirectoryName; try { & $ssh -F none -t -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oCheckHostIP=no -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com "-oUserKnownHostsFile=$n" "-oGlobalKnownHostsFile=$n" -oConnectTimeout=8 -p ${port} -l hm_${token} ${addr}; if ($LASTEXITCODE -eq 255) { Write-Warning 'SSH 255' } } finally { Pop-Location } } finally { Remove-Item -LiteralPath $k.FullName -Force -ErrorAction Continue } }`;
  }

  // 兼容 · 旧版/精简 Unix（首字符为普通空格）
  return ` sh -c 'umask 077; k=$(mktemp /tmp/hm-kh.XXXXXXXX) || exit 1; trap "rm -f $k" 0; trap "exit 1" 1 2 15; printf "%s\\n" "${kh} ssh-ed25519 ${key}" >"$k" || exit 1; ssh -F /dev/null -t -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oCheckHostIP=no -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com -o "UserKnownHostsFile=$k" -oGlobalKnownHostsFile=/dev/null -oConnectTimeout=8 -p ${port} -l hm_${token} ${addr}'`;
}

/**
 * 零预配三端 SFTP 命令渲染纯函数：严格复用同一份一次性 Grant 与防 MITM known_hosts 锁定机制。
 * 注意 OpenSSH sftp 使用大写 -P 指定端口，且 IPv6 字面量需方括号包裹并加引号防 zsh/PowerShell 通配符解析。
 */
export function renderDirectSFTPCommand(
  grant: DirectSSHGrantResponse,
  templateId: DirectSSHTemplateId,
  overrideCandidate?: Pick<DirectSSHAddressCandidate, 'addr' | 'port'> | null
): string {
  if (!VALID_TEMPLATE_IDS.has(templateId)) {
    throw new Error(`未知 SFTP 命令模板：${String(templateId)}`);
  }

  const token = validateSSHGrantToken(grant.token, grant.username);
  const { addr, family } = normalizeSSHAddr(overrideCandidate ? overrideCandidate.addr : grant.addr);
  const port = validateSSHPort(overrideCandidate ? overrideCandidate.port : grant.port);
  const key = validateEd25519PubKeyBlob(grant.host_pub_key);
  const hostTarget = family === 'ipv6' ? `[${addr}]` : addr;
  const userHost = `hm_${token}@${hostTarget}`;
  const shellSafeTarget = family === 'ipv6' ? `'${userHost}'` : userHost;

  if (templateId === 'unix_k1') {
    return `sftp -F none -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com -oUserKnownHostsFile=/dev/null -oGlobalKnownHostsFile=/dev/null -o 'KnownHostsCommand=/bin/echo %H ssh-ed25519 ${key}' -oConnectTimeout=8 -P ${port} ${shellSafeTarget}`;
  }

  const kh = formatKnownHostsTarget(addr, port);

  if (templateId === 'win_ps') {
    const fileId = deriveSafePowerShellFileId(grant.grant_id, grant.host_id);
    return `$k="$HOME\\.hm_${fileId}";Set-Content $k "${kh} ssh-ed25519 ${key}\`n" -Encoding Ascii -NoNewline;if($?){sftp -F none -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oCheckHostIP=no -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com -oUserKnownHostsFile=~/.hm_${fileId} -oGlobalKnownHostsFile=~/.hm_${fileId} -oConnectTimeout=8 -P ${port} ${shellSafeTarget}};Remove-Item $k -Force -EA 0`;
  }

  if (templateId === 'win_ps_compat') {
    return `& { $ErrorActionPreference='Stop'; $PSNativeCommandUseErrorActionPreference=$false; $sftp=(Get-Command sftp.exe -CommandType Application | Select-Object -First 1).Path; $k=New-TemporaryFile; try { $n=$k.Name; if ($n -notmatch '^[A-Za-z0-9._-]+$') { Write-Error 'Invalid temp name' }; Set-Content -LiteralPath $k.FullName -Encoding Ascii -NoNewline -Value "${kh} ssh-ed25519 ${key}\`n"; Push-Location -LiteralPath $k.DirectoryName; try { & $sftp -F none -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oCheckHostIP=no -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com "-oUserKnownHostsFile=$n" "-oGlobalKnownHostsFile=$n" -oConnectTimeout=8 -P ${port} ${shellSafeTarget}; if ($LASTEXITCODE -eq 255) { Write-Warning 'SFTP 255' } } finally { Pop-Location } } finally { Remove-Item -LiteralPath $k.FullName -Force -ErrorAction Continue } }`;
  }

  // 兼容 · 旧版/精简 Unix（首字符为普通空格）
  return ` sh -c 'umask 077; k=$(mktemp /tmp/hm-kh.XXXXXXXX) || exit 1; trap "rm -f $k" 0; trap "exit 1" 1 2 15; printf "%s\\n" "${kh} ssh-ed25519 ${key}" >"$k" || exit 1; sftp -F /dev/null -oBatchMode=yes -oPreferredAuthentications=none -oIdentityAgent=none -oStrictHostKeyChecking=yes -oCheckHostIP=no -oHostKeyAlgorithms=ssh-ed25519 -oKexAlgorithms=mlkem768x25519-sha256 -oCiphers=aes256-gcm@openssh.com -o "UserKnownHostsFile=$k" -oGlobalKnownHostsFile=/dev/null -oConnectTimeout=8 -P ${port} "${userHost}"'`;
}

/**
 * 严格构造 sftp:// URI（仅使用白名单校验过的 token / addr / port，绝不拼接 host_name）。
 */
export function renderDirectSFTPURI(
  grant: DirectSSHGrantResponse,
  overrideCandidate?: Pick<DirectSSHAddressCandidate, 'addr' | 'port'> | null
): string {
  const token = validateSSHGrantToken(grant.token, grant.username);
  const { addr, family } = normalizeSSHAddr(overrideCandidate ? overrideCandidate.addr : grant.addr);
  const port = validateSSHPort(overrideCandidate ? overrideCandidate.port : grant.port);
  const hostPart = family === 'ipv6' ? `[${addr}]` : addr;
  const uri = `sftp://hm_${token}@${hostPart}:${port}`;
  if (!SFTP_URI_STRICT_RE.test(uri)) {
    throw new Error('生成 sftp:// 链接失败，请重试');
  }
  return uri;
}

/**
 * 严格构造系统原生 ssh:// URI（仅使用白名单校验过的 token / addr / port，绝不拼接 host_name）。
 * IPv6 地址自动包裹方括号，端口显式附带以避免受本地 ~/.ssh/config 默认端口干扰。
 */
export function renderDirectSSHURI(
  grant: DirectSSHGrantResponse,
  overrideCandidate?: Pick<DirectSSHAddressCandidate, 'addr' | 'port'> | null
): string {
  const token = validateSSHGrantToken(grant.token, grant.username);
  const { addr, family } = normalizeSSHAddr(overrideCandidate ? overrideCandidate.addr : grant.addr);
  const port = validateSSHPort(overrideCandidate ? overrideCandidate.port : grant.port);
  const hostPart = family === 'ipv6' ? `[${addr}]` : addr;
  const uri = `ssh://hm_${token}@${hostPart}:${port}`;
  if (!SSH_URI_STRICT_RE.test(uri)) {
    throw new Error('生成 ssh:// 链接失败，请重试');
  }
  return uri;
}

/** 判断当前是否为桌面 Safari（非 Chrome / Edge / Firefox / Opera）。 */
export function isDesktopSafari(navLike?: NavigatorLike): boolean {
  const nav = navLike ?? (typeof navigator !== 'undefined' ? (navigator as unknown as NavigatorLike) : undefined);
  const ua = typeof nav?.userAgent === 'string' ? nav.userAgent : '';
  return /safari\//i.test(ua) && !/chrome|chromium|crios|edg|fxios|firefox|opr|opera/i.test(ua);
}

/**
 * 检查浏览器是否仍处于临时用户手势（Transient User Activation）有效期内。
 * 若浏览器不支持 UserActivation API，返回 true 避免误拦。
 */
export function hasActiveUserGesture(): boolean {
  if (typeof navigator === 'undefined') return true;
  const ua = (navigator as Navigator & { userActivation?: { isActive?: boolean } }).userActivation;
  if (!ua || typeof ua.isActive !== 'boolean') return true;
  return ua.isActive;
}

/**
 * 触发系统原生 ssh:// 协议，兼容严格 CSP（不使用 iframe）：
 * - macOS Safari：异步 fetch 后合成 a.click() 易被 WebKit 静默忽略，优先使用顶层 location.assign(uri)；
 * - Chromium / Firefox / 其他桌面端：使用视觉离屏（非 display:none）、不带 rel="noreferrer"（避免外部协议触发 noopener 孤立分支）
 *   的顶层 <a target="_self"> 点击，并延迟 1500ms 清理 DOM，确保异步 ExternalProtocolHandler 读取时节点仍挂载。
 * 注意：返回 true 仅表示浏览器已派发协议跳转请求，是否真正切出到系统终端须由 observeNativeTerminalLaunch 核验。
 */
export function launchNativeSSHTerminal(uri: string): boolean {
  if (!SSH_URI_STRICT_RE.test(uri)) {
    return false;
  }
  const win = typeof window !== 'undefined' ? window : undefined;
  if (isDesktopSafari() && win?.location && typeof win.location.assign === 'function') {
    try {
      win.location.assign(uri);
      return true;
    } catch {
      // 回落至 <a> 触发
    }
  }
  if (typeof document !== 'undefined' && document.body) {
    try {
      const a = document.createElement('a');
      a.href = uri;
      a.target = '_self';
      a.tabIndex = -1;
      a.setAttribute('aria-hidden', 'true');
      a.style.position = 'fixed';
      a.style.left = '-9999px';
      a.style.top = '0';
      a.style.width = '1px';
      a.style.height = '1px';
      a.style.opacity = '0';
      a.style.pointerEvents = 'none';
      document.body.appendChild(a);
      a.click();
      if (typeof setTimeout === 'function') {
        setTimeout(() => {
          try {
            if (a.parentNode) a.parentNode.removeChild(a);
          } catch {
            // 忽略已移除节点异常
          }
        }, 1500);
      }
      return true;
    } catch {
      // 回落至 location.assign
    }
  }
  if (win?.location && typeof win.location.assign === 'function') {
    try {
      win.location.assign(uri);
      return true;
    } catch {
      return false;
    }
  }
  return false;
}

/**
 * 监听浏览器是否因唤起外部系统终端（或弹出系统协议确认框）而真实失焦 / 隐藏。
 * 在 timeoutMs 内未观察到任何失焦信号则触发 onUnconfirmed，避免 UI 误报「已唤起系统终端」。
 */
export function observeNativeTerminalLaunch(
  onConfirmed: () => void,
  onUnconfirmed: () => void,
  timeoutMs = 1400
): () => void {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return () => {};
  }
  let settled = false;
  let timerId: ReturnType<typeof setTimeout> | null = null;

  const cleanup = () => {
    window.removeEventListener('blur', handleConfirm);
    window.removeEventListener('pagehide', handleConfirm);
    document.removeEventListener('visibilitychange', handleVisibility);
    if (timerId !== null) {
      clearTimeout(timerId);
      timerId = null;
    }
  };

  const handleConfirm = () => {
    if (settled) return;
    settled = true;
    cleanup();
    onConfirmed();
  };

  const handleVisibility = () => {
    if (document.hidden) handleConfirm();
  };

  window.addEventListener('blur', handleConfirm);
  window.addEventListener('pagehide', handleConfirm);
  document.addEventListener('visibilitychange', handleVisibility);
  timerId = setTimeout(() => {
    if (settled) return;
    settled = true;
    cleanup();
    if (document.hidden || (typeof document.hasFocus === 'function' && !document.hasFocus())) {
      onConfirmed();
    } else {
      onUnconfirmed();
    }
  }, timeoutMs);

  return () => {
    settled = true;
    cleanup();
  };
}

/**
 * 检测当前操作系统是否原生开箱注册了 ssh:// 终端协议。
 * macOS 桌面端系统内置 Terminal.app（及主流第三方终端）原生支持 ssh://；
 * Windows / Linux 桌面默认未统一绑定 ssh:// 到终端，iOS/iPadOS（含桌面模式伪装）/Android 无系统原生终端，均回退为复制命令。
 */
export function detectNativeSSHTerminalSupport(navLike?: NavigatorLike): NativeSSHTerminalSupport {
  const nav = navLike ?? (typeof navigator !== 'undefined' ? (navigator as unknown as NavigatorLike) : undefined);
  const ua = typeof nav?.userAgent === 'string' ? nav.userAgent : '';
  const uadPlatform = typeof nav?.userAgentData?.platform === 'string' ? nav.userAgentData.platform : '';
  const platform = uadPlatform || (typeof nav?.platform === 'string' ? nav.platform : '');
  const touchPoints = typeof nav?.maxTouchPoints === 'number' ? nav.maxTouchPoints : 0;
  const isMobile = Boolean(nav?.userAgentData?.mobile);

  if (/iphone|ipad|ipod/i.test(ua) || /iphone|ipad|ipod/i.test(platform)) {
    return {
      supported: false,
      platformLabel: 'iOS / iPadOS',
      reason: '移动系统不支持直接唤起原生终端，将自动复制命令',
    };
  }
  // iPadOS 13+ 桌面模式 Safari 会将 UA/platform 伪装为 MacIntel / Macintosh，但 maxTouchPoints > 1
  if ((/mac/i.test(platform) || /macintosh|mac os x/i.test(ua)) && (touchPoints > 1 || isMobile)) {
    return {
      supported: false,
      platformLabel: 'iPadOS',
      reason: '移动系统不支持直接唤起原生终端，将自动复制命令',
    };
  }
  if (/android/i.test(ua) || /android/i.test(platform)) {
    return {
      supported: false,
      platformLabel: 'Android',
      reason: 'Android 不支持直接唤起原生终端，将自动复制命令',
    };
  }
  if (/\bCrOS\b/i.test(ua) || /chrome\s*os/i.test(platform)) {
    return {
      supported: false,
      platformLabel: 'ChromeOS',
      reason: 'ChromeOS 默认未注册 ssh:// 终端协议，将自动复制命令',
    };
  }
  if (/win32|win64|windows/i.test(platform) || /windows/i.test(ua)) {
    return {
      supported: false,
      platformLabel: 'Windows',
      reason: 'Windows 默认未注册 ssh:// 协议，将自动复制命令',
    };
  }
  if (/^macos$/i.test(platform.trim()) || /macintel|macppc|mac68k|darwin/i.test(platform) || /macintosh|mac os x|darwin/i.test(ua)) {
    return {
      supported: true,
      platformLabel: 'macOS',
      reason: '支持通过系统原生 ssh:// 协议直接唤起终端',
    };
  }
  if (/linux|x11|freebsd|openbsd|netbsd|sunos/i.test(platform) || /linux|x11|freebsd|openbsd|netbsd|sunos/i.test(ua)) {
    return {
      supported: false,
      platformLabel: 'Linux',
      reason: 'Linux 桌面默认未统一绑定 ssh:// 到终端，将自动复制命令',
    };
  }
  return {
    supported: false,
    platformLabel: '当前系统',
    reason: '未检测到原生 ssh:// 终端支持，将自动复制命令',
  };
}

/**
 * 判断当前是否处于手机 / 平板触控设备（iOS / iPadOS 含桌面模式伪装 / Android）。
 * 仅用于前端选择移动端 SSH App 引导 Sheet，不影响既有桌面原生 ssh:// 判定与单测契约。
 */
export function isMobileTouchDevice(navLike?: NavigatorLike): boolean {
  const nav = navLike ?? (typeof navigator !== 'undefined' ? (navigator as unknown as NavigatorLike) : undefined);
  const ua = typeof nav?.userAgent === 'string' ? nav.userAgent : '';
  const uadPlatform = typeof nav?.userAgentData?.platform === 'string' ? nav.userAgentData.platform : '';
  const platform = uadPlatform || (typeof nav?.platform === 'string' ? nav.platform : '');
  const touchPoints = typeof nav?.maxTouchPoints === 'number' ? nav.maxTouchPoints : 0;
  const isMobile = Boolean(nav?.userAgentData?.mobile);

  if (isMobile) return true;
  if (/iphone|ipad|ipod|android/i.test(ua) || /iphone|ipad|ipod|android/i.test(platform)) {
    return true;
  }
  // iPadOS 13+ 桌面模式伪装为 MacIntel / Macintosh，但 maxTouchPoints > 1
  if ((/mac/i.test(platform) || /macintosh|mac os x/i.test(ua)) && touchPoints > 1) {
    return true;
  }
  return false;
}

export function getLaunchNativeTerminalPref(storageLike?: Pick<Storage, 'getItem'> | null): boolean {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const saved = store?.getItem(SSH_NATIVE_TERMINAL_PREF_STORAGE_KEY);
    if (saved === '0' || saved === 'false') return false;
    if (saved === '1' || saved === 'true') return true;
  } catch {
    // 忽略存储受限异常
  }
  return true;
}

export function saveLaunchNativeTerminalPref(
  enabled: boolean,
  storageLike?: Pick<Storage, 'setItem'> | null
): void {
  const val = Boolean(enabled);
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    store?.setItem(SSH_NATIVE_TERMINAL_PREF_STORAGE_KEY, val ? '1' : '0');
  } catch {
    // 忽略存储受限异常
  }
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof CustomEvent !== 'undefined') {
    window.dispatchEvent(new CustomEvent<boolean>(SSH_NATIVE_TERMINAL_PREF_EVENT, { detail: val }));
  }
}

// hm:if webssh
export function getWebSSHEnabledPref(storageLike?: Pick<Storage, 'getItem'> | null): boolean {
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    const saved = store?.getItem(SSH_WEB_ENABLED_PREF_STORAGE_KEY);
    if (saved === '0' || saved === 'false') return false;
    if (saved === '1' || saved === 'true') return true;
  } catch {
    // 忽略存储受限异常
  }
  return true;
}

export function saveWebSSHEnabledPref(
  enabled: boolean,
  storageLike?: Pick<Storage, 'setItem'> | null
): void {
  const val = Boolean(enabled);
  try {
    const store = storageLike !== undefined ? storageLike : typeof localStorage !== 'undefined' ? localStorage : null;
    store?.setItem(SSH_WEB_ENABLED_PREF_STORAGE_KEY, val ? '1' : '0');
  } catch {
    // 忽略存储受限异常
  }
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof CustomEvent !== 'undefined') {
    window.dispatchEvent(new CustomEvent<boolean>(SSH_WEB_ENABLED_PREF_EVENT, { detail: val }));
  }
}
// hm:end

/** 原生唤起优先，移动端及不支持 ssh:// 的系统使用可用的回退方式。 */
export function resolveDirectSSHLaunchAction(input: {
  // hm:if webssh
  webSSHEnabled: boolean;
  // hm:end
  launchNativeTerminal: boolean;
  nativeSupported: boolean;
  isMobile: boolean;
}): DirectSSHLaunchAction {
  if (!input.isMobile && input.launchNativeTerminal && input.nativeSupported) {
    return 'native';
  }
  // hm:if webssh
  if (input.webSSHEnabled) return 'webssh';
  // hm:end
  return 'copy';
}

const OLD_WINDOWS_UA_RE = /Windows NT [4-6]\.|Windows (?:95|98|ME|2000|XP|Vista)\b/i;
// 现代 macOS (11+) 浏览器普遍将 UA 冻结为 Mac OS X 10_15_7，仅 10.14 及更早版本判定为旧版
const OLD_MACOS_UA_RE = /Mac OS X 10[._](?:1[0-4]|[0-9])(?:\D|$)/i;
const OLD_UNIX_UA_RE = /\b(?:SunOS|Solaris|AIX|HP-UX|IRIX|OpenBSD [0-6]\.|FreeBSD (?:[0-9]|1[0-2])\.|CentOS\/[5-7]\b|Red Hat.*[5-7]\b|Debian\/[7-9]\b|Ubuntu\/1[0-8]\.)/i;

export function detectDefaultSSHTemplate(navLike?: {
  platform?: string;
  userAgent?: string;
  userAgentData?: { platform?: string };
}): DirectSSHTemplateId {
  const nav = navLike ?? (typeof navigator !== 'undefined' ? (navigator as any) : undefined);
  const ua = typeof nav?.userAgent === 'string' ? nav.userAgent : '';
  const hint = [nav?.userAgentData?.platform, nav?.platform, ua]
    .filter((v): v is string => typeof v === 'string' && v.length > 0)
    .join(' ');
  if (/windows|win32|win64/i.test(hint)) {
    return OLD_WINDOWS_UA_RE.test(ua) ? 'win_ps_compat' : 'win_ps';
  }
  if (OLD_MACOS_UA_RE.test(ua) || OLD_UNIX_UA_RE.test(ua)) {
    return 'unix_legacy';
  }
  return 'unix_k1';
}

export function evaluateHostDirectSSHReadiness(
  host: any,
  online: boolean,
  extra?: {
    public_ipv4?: string;
    public_ipv6?: string;
    launchNativeTerminal?: boolean;
    launchAction?: DirectSSHLaunchAction;
    preferredFamily?: DirectSSHPreferredFamily | null;
  }
): HostDirectSSHReadiness {
  if (!host || host.kind !== 'agent') {
    return {
      ready: false,
      canMigratePolicy: false,
      policyForbidden: true,
      modeLabel: '不支持',
      reason: '当前设备不支持 SSH',
    };
  }

  const isMonitorOnly = host.profile === 'monitor-only' || !host.modules?.ops || host.policy_allow_ops === false;
  if (isMonitorOnly) {
    return {
      ready: false,
      canMigratePolicy: false,
      policyForbidden: true,
      modeLabel: '不可用',
      reason: '仅监控节点不支持 SSH',
    };
  }

  const canMigratePolicy = host.policy_allow_ops === true && host.policy_allow_inbound === false;
  if (!online) {
    return {
      ready: false,
      canMigratePolicy,
      policyForbidden: false,
      modeLabel: '离线',
      reason: '节点离线，暂无法连接 SSH',
    };
  }
  if (canMigratePolicy) {
    return {
      ready: false,
      canMigratePolicy: true,
      policyForbidden: false,
      modeLabel: '需开启入站',
      reason: '节点当前禁止入站监听，请在节点配置中开启入站',
    };
  }

  const inbound = host.inbound || {};
  if (!inbound.ssh_enabled) {
    return {
      ready: false,
      canMigratePolicy: false,
      policyForbidden: false,
      modeLabel: '未开启',
      reason: '未开启 SSH，请在节点配置中开启',
    };
  }

  const isDedicated = Number(inbound.ssh_listen_port) > 0;
  if (!isDedicated && !inbound.enabled) {
    return {
      ready: false,
      canMigratePolicy: false,
      policyForbidden: false,
      modeLabel: '入站未开',
      reason: '请先开启入站监听，或配置独立 SSH 端口',
    };
  }

  if (host.ssh_error) {
    return {
      ready: false,
      canMigratePolicy: false,
      policyForbidden: false,
      modeLabel: '异常',
      reason: `SSH 异常：${host.ssh_error}`,
    };
  }
  if (!isDedicated && host.inbound_error) {
    return {
      ready: false,
      canMigratePolicy: false,
      policyForbidden: false,
      modeLabel: '异常',
      reason: `入站监听异常：${host.inbound_error}`,
    };
  }

  const caps = host.capabilities || {};
  const hasAnyAddr = Boolean(
    String(inbound.advertise_host || '').trim() ||
      String(host.address || '').trim() ||
      String(extra?.public_ipv4 || '').trim() ||
      String(extra?.public_ipv6 || '').trim() ||
      (Array.isArray(caps.ipv4_addrs) && caps.ipv4_addrs.length > 0) ||
      (Array.isArray(caps.ipv6_addrs) && caps.ipv6_addrs.length > 0) ||
      (Array.isArray(caps.tailscale_ips) && caps.tailscale_ips.length > 0)
  );
  if (!hasAnyAddr) {
    return {
      ready: false,
      canMigratePolicy: false,
      policyForbidden: false,
      modeLabel: '无可用地址',
      reason: '未检测到可用的连接地址，请在节点配置中填写地址',
    };
  }

  const famSuffix =
    extra?.preferredFamily === 'ipv6' ? ' (IPv6)' : extra?.preferredFamily === 'ipv4' ? ' (IPv4)' : '';
  const effAction: DirectSSHLaunchAction =
    extra?.launchAction ?? (extra?.launchNativeTerminal ? 'native' : 'copy');
  const baseText =
    // hm:if webssh
    effAction === 'webssh' ? '打开 WebSSH 终端' :
    // hm:end
    effAction === 'native' ? '唤起系统终端 SSH' : '复制 SSH 命令';
  const actionText = baseText + famSuffix;
  return {
    ready: true,
    canMigratePolicy: false,
    policyForbidden: false,
    modeLabel: '可用',
    reason: host.inbound?.ssh_require_passkey ? `${actionText}（需 Passkey 验证）` : actionText,
  };
}
