/**
 * 轻量语义版本（SemVer）比较工具：
 * - 防止使用 `agentVer !== serverVer` 将「与服务端一致」或「高于服务端」的 Agent 误判为待升级。
 * - 支持可选 `v` 前缀、2~3 段数字版本及 `-prerelease`（预发布版低于正式版）。
 * - 遇到 `dev` / `unknown` 等非语义版本字符串时返回 null（不触发全网误升级提示）。
 */

export interface ParsedSemver {
  major: number;
  minor: number;
  patch: number;
  prerelease: string[];
}

const RE_SEMVER = /^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/;

export function parseSemver(raw?: string | null): ParsedSemver | null {
  const s = (raw || '').trim();
  if (!s) return null;
  const m = RE_SEMVER.exec(s);
  if (!m) return null;
  return {
    major: Number(m[1]),
    minor: Number(m[2]),
    patch: m[3] !== undefined ? Number(m[3]) : 0,
    prerelease: m[4] ? m[4].split('.') : [],
  };
}

/** 比较两个语义版本：a < b 返回 -1，a == b 返回 0，a > b 返回 1；任一无法解析返回 null */
export function compareSemver(a?: string | null, b?: string | null): -1 | 0 | 1 | null {
  const pa = parseSemver(a);
  const pb = parseSemver(b);
  if (!pa || !pb) return null;
  if (pa.major !== pb.major) return pa.major < pb.major ? -1 : 1;
  if (pa.minor !== pb.minor) return pa.minor < pb.minor ? -1 : 1;
  if (pa.patch !== pb.patch) return pa.patch < pb.patch ? -1 : 1;

  const aPre = pa.prerelease;
  const bPre = pb.prerelease;
  if (aPre.length === 0 && bPre.length === 0) return 0;
  if (aPre.length === 0) return 1; // 正式版 > 预发布版
  if (bPre.length === 0) return -1;

  const len = Math.max(aPre.length, bPre.length);
  for (let i = 0; i < len; i += 1) {
    if (i >= aPre.length) return -1;
    if (i >= bPre.length) return 1;
    const x = aPre[i];
    const y = bPre[i];
    if (x === y) continue;
    const xNum = /^\d+$/.test(x);
    const yNum = /^\d+$/.test(y);
    if (xNum && yNum) return Number(x) < Number(y) ? -1 : 1;
    if (xNum) return -1; // 数字标识符优先级低于字母标识符（SemVer 2.0）
    if (yNum) return 1;
    return x < y ? -1 : 1;
  }
  return 0;
}

export interface AgentBuildInfo {
  version?: string;
  agent_modules?: string[];
}

type ModuleList = readonly string[] | null | undefined;

// 旧节点可能不报告清单。正常构建至少包含核心模块，空清单应视为未知。
function normalizedModules(modules: ModuleList): Set<string> | undefined {
  if (!Array.isArray(modules)) return undefined;
  const names = new Set<string>();
  for (const item of modules) {
    if (typeof item !== 'string') return undefined;
    const name = item.trim().toLowerCase();
    if (name) names.add(name);
  }
  return names.size > 0 ? names : undefined;
}

function differentModules(installed: ModuleList, target: ModuleList): boolean {
  const a = normalizedModules(installed);
  const b = normalizedModules(target);
  if (!a || !b) return false;
  if (a.size !== b.size) return true;
  for (const name of a) if (!b.has(name)) return true;
  return false;
}

/** 仅升级较低版本，或者同一版本中清单明确不同的节点。 */
export function isAgentUpgradeAvailable(
  agentVer?: string | null,
  serverVer?: string | null,
  installedModules?: ModuleList,
  targetModules?: ModuleList
): boolean {
  const cmp = compareSemver(agentVer, serverVer);
  return cmp === -1 || (cmp === 0 && differentModules(installedModules, targetModules));
}

/** 升级进度只计入已回报目标构建的节点。 */
export function matchesAgentBuild(
  agentVer?: string | null,
  serverVer?: string | null,
  installedModules?: ModuleList,
  targetModules?: ModuleList
): boolean {
  return compareSemver(agentVer, serverVer) === 0 && !differentModules(installedModules, targetModules);
}

/** 判断 Agent 版本是否已是最新或高于服务端版本 */
export function isAgentUpToDateOrNewer(
  agentVer?: string | null,
  serverVer?: string | null,
  installedModules?: ModuleList,
  targetModules?: ModuleList
): boolean {
  const a = (agentVer || '').trim();
  const b = (serverVer || '').trim();
  if (!a || !b) return false;
  const cmp = compareSemver(a, b);
  if (cmp === null) return a.replace(/^v/i, '') === b.replace(/^v/i, '');
  return cmp > 0 || (cmp === 0 && !differentModules(installedModules, targetModules));
}
