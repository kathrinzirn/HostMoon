import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { apiFetch } from '../api';
import { isAgentUpgradeAvailable, matchesAgentBuild, parseSemver } from '../utils/semver';

interface FleetEntry {
  online: boolean;
  host: {
    id: string;
    name: string;
    kind: string;
    active_install_id?: string;
    capabilities?: { agent_version?: string; build_modules?: string[] };
  };
}

export function upgradeTargets(entries: FleetEntry[] | undefined, version: string, modules?: string[]) {
  const targets = new Map<string, { name: string; install?: string }>();
  if (!version) return targets;
  for (const { host, online } of entries ?? []) {
    if (online && host?.kind === 'agent' && host.id &&
        isAgentUpgradeAvailable(host.capabilities?.agent_version, version, host.capabilities?.build_modules, modules)) {
      targets.set(host.id, { name: host.name, install: host.active_install_id });
    }
  }
  return targets;
}

type Targets = ReturnType<typeof upgradeTargets>;
type UpgradeReport = {
  target_version: string;
  results: { host_id: string; host_name?: string; status: string; online_confirmed?: boolean; migration_required?: boolean }[];
};
type UpgradeIssue = { name: string; label: string };
type Progress = { version: string; total: number; completed: number };
export type UpgradeJob = Progress & (
  | { phase: 'running'; targets: Targets; modules?: string[]; seen: Set<string> }
  | { phase: 'finished'; exceptions: UpgradeIssue[]; alreadyCurrent: number }
  | { phase: 'unknown' | 'denied' }
);

// 后端在请求到达时重新选取节点。纳入实际尝试升级的其他节点，但不计入无关的离线和已最新节点。
function summarize(targets: Targets, report: UpgradeReport): UpgradeJob {
  if (!parseSemver(report.target_version) || !Array.isArray(report.results)) throw new Error('Invalid upgrade report');
  const results = new Map(report.results.map(item => [item.host_id, item]));
  const cohort = new Map(targets);
  for (const [id, item] of results) {
    if (!cohort.has(id) && ['upgraded', 'failed', 'deferred'].includes(item.status)) {
      cohort.set(id, { name: item.host_name || '' });
    }
  }
  let alreadyCurrent = 0;
  const exceptions: UpgradeIssue[] = [];
  for (const [id, target] of cohort) {
    const item = results.get(id);
    if (item?.status === 'up_to_date') {
      alreadyCurrent++;
      continue;
    }
    if (item?.status === 'upgraded' && item.online_confirmed !== false) continue;
    const label = item?.status === 'deferred' ? '使用中，请稍后重试'
      : item?.status === 'offline' ? '已离线'
      : item?.status === 'failed' ? (item.migration_required ? '需手动迁移' : '升级失败')
      : item?.status === 'skipped' ? '已跳过' : '待确认';
    exceptions.push({ name: target.name && target.name !== id ? target.name : '未命名节点', label });
  }
  return {
    phase: 'finished', version: report.target_version, total: cohort.size,
    completed: cohort.size - exceptions.length, exceptions, alreadyCurrent,
  };
}

// 路由切换不卸载这批任务。退出登录时丢弃本地状态和迟到的回执。
export function useFleetUpgrade(signedIn: boolean, entries: FleetEntry[] | undefined, refresh: (reason: 'update') => Promise<void>) {
  const [job, setJob] = useState<UpgradeJob | null>(null);
  const active = useRef<Targets | null>(null);
  useEffect(() => {
    if (!signedIn) setJob(null);
    return () => { active.current = null; };
  }, [signedIn]);

  useEffect(() => {
    if (!active.current || !entries) return;
    setJob(current => {
      if (current?.phase !== 'running') return current;
      const seen = new Set(current.seen);
      for (const { online, host } of entries) {
        const target = current.targets.get(host?.id);
        if (online && target && target.install === host.active_install_id &&
            matchesAgentBuild(host.capabilities?.agent_version, current.version, host.capabilities?.build_modules, current.modules)) {
          seen.add(host.id);
        }
      }
      return seen.size === current.completed ? current : { ...current, seen, completed: seen.size };
    });
  }, [entries]);

  const start = useCallback(async (targets: Targets, version: string, modules?: string[]) => {
    if (!signedIn || active.current || !targets.size || !version) return;
    active.current = targets;
    setJob({ phase: 'running', targets, version, modules, total: targets.size, seen: new Set(), completed: 0 });
    try {
      const report = await apiFetch<UpgradeReport>('/api/v1/hosts/upgrade-all', { method: 'POST' });
      if (active.current === targets) setJob(summarize(targets, report));
    } catch (error) {
      if (active.current === targets) {
        const denied = (error as { status?: number })?.status === 403;
        setJob({ phase: denied ? 'denied' : 'unknown', version, total: targets.size, completed: 0 });
      }
    } finally {
      if (active.current === targets) {
        active.current = null;
        void refresh('update');
      }
    }
  }, [signedIn, refresh]);

  return useMemo(() => ({
    job, start, dismiss: () => setJob(current => current?.phase === 'running' ? current : null),
  }), [job, start]);
}
