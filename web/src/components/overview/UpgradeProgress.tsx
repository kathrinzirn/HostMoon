import { ChevronRight, X } from 'lucide-react';
import type { UpgradeJob } from '../../hooks/useFleetUpgrade';

export function upgradeTitle(job: UpgradeJob) {
  if (job.phase === 'running') return job.completed === job.total ? '正在确认结果' : '正在升级节点';
  if (job.phase !== 'finished') return job.phase === 'denied' ? '暂无升级权限' : '结果待确认';
  if (job.alreadyCurrent === job.total) return '已是最新版本';
  if (!job.exceptions.length) return '升级完成';
  return job.completed ? '部分节点未升级' : '升级未完成';
}

export function UpgradeProgress({ job }: { job: UpgradeJob }) {
  if (job.phase !== 'running' && job.phase !== 'finished') return null;
  const percent = job.completed / job.total * 100;
  const percentLabel = percent > 0 && percent < 0.1 ? '<0.1%' : percent < 100 && percent > 99.9
    ? '>99.9%' : `${Math.round(percent * 10) / 10}%`;
  const label = job.phase === 'finished' && job.alreadyCurrent ? '已是最新' : '已升级';
  const running = job.phase === 'running';
  const complete = job.phase === 'finished' && !job.exceptions.length;
  return (
    <span className="hm-upgrade-progress" data-state={complete ? 'success' : job.phase}>
      <span className="hm-upgrade-numbers">
        <span>{label} <strong>{job.completed}</strong> / {job.total} 台</span>
        <b>{percentLabel}</b>
      </span>
      <span
        className="hm-upgrade-track"
        role="progressbar"
        aria-label="节点升级进度"
        aria-valuemin={0}
        aria-valuenow={job.completed}
        aria-valuemax={job.total}
        aria-valuetext={`共 ${job.total} 台，${label} ${job.completed} 台`}
      >
        <span className="hm-upgrade-fill" style={{ width: `${percent}%` }} />
        {running && <span aria-hidden="true" className="hm-upgrade-sheen" />}
      </span>
    </span>
  );
}

export function UpgradeBanner({ job, onOpen, onDismiss }: {
  job: UpgradeJob;
  onOpen: () => void;
  onDismiss: () => void;
}) {
  const title = upgradeTitle(job);
  return (
    <div className="hm-upgrade-banner">
      <button type="button" onClick={onOpen} className="hm-upgrade-expand">
        <span role="status">{title}</span>
        <UpgradeProgress job={job} />
        <ChevronRight size={16} aria-hidden="true" />
      </button>
      {job.phase !== 'running' && (
        <button type="button" onClick={onDismiss} className="hm-pill-btn size-9 !p-0" aria-label="关闭升级结果">
          <X size={15} />
        </button>
      )}
    </div>
  );
}
