import { ArrowUp, Check, ChevronDown, Clock3 } from 'lucide-react';
import { lazyWithRetry } from '../ErrorBoundary';
import { ensureQuickGlassTempo } from '../ui/GlassPrimitives';
import type { UpgradeJob } from '../../hooks/useFleetUpgrade';
import { UpgradeProgress, upgradeTitle } from './UpgradeProgress';

interface Props {
  job: UpgradeJob | null;
  version: string;
  count: number;
  onStart: () => void;
  onClose: () => void;
}

export const FleetUpgradeDialog = lazyWithRetry(async () => {
  ensureQuickGlassTempo();
  const {
    GlassDialog, GlassDialogContent, GlassDialogTitle, GlassDialogDescription, GlassDialogFooter,
  } = await import('../liquid-glass/glass-dialog');

  function Dialog({ job, version, count, onStart, onClose }: Props) {
    const running = job?.phase === 'running';
    const done = job?.phase === 'finished';
    const success = done && !job.exceptions.length;
    const ready = !job && count > 0;
    const title = job ? upgradeTitle(job) : ready ? `升级 ${count} 台在线节点？` : '暂无可升级节点';
    const Icon = success ? Check : job && !running ? Clock3 : ArrowUp;
    const description = ready ? '升级期间，节点会短暂离线。'
      : job?.phase === 'unknown' ? '请稍后查看节点版本。' : '';
    return (
      <GlassDialog alert open onOpenChange={open => { if (!open) onClose(); }}>
        <GlassDialogContent className="hm-upgrade-dialog" data-state={success ? 'success' : job?.phase ?? 'ready'}>
          <div className="hm-upgrade-heading">
            <span className="hm-upgrade-icon" aria-hidden="true"><Icon size={23} strokeWidth={2.5} /></span>
            <GlassDialogTitle aria-live="polite">{title}</GlassDialogTitle>
            <span className="hm-upgrade-version">v{(job?.version || version).replace(/^v/i, '')}</span>
          </div>
          <GlassDialogDescription className={description ? '' : 'sr-only'} aria-live="polite" aria-atomic="true">
            {description || (running || done ? `共 ${job.total} 台，${job.completed} 台已是最新版本。` : title)}
          </GlassDialogDescription>
          {job && <UpgradeProgress job={job} />}
          {done && !success && (
            <ul className="hm-upgrade-exceptions" aria-label="未升级的节点">
              {job.exceptions.map((item, index) => (
                <li key={index}><span>{item.name}</span><span>{item.label}</span></li>
              ))}
            </ul>
          )}
          <GlassDialogFooter>
            {ready && (
              <button type="button" className="hm-upgrade-action" onClick={onClose}>取消</button>
            )}
            <button
              type="button"
              className={`hm-upgrade-action${running ? '' : ' hm-primary'}`}
              onClick={ready ? onStart : onClose}
            >
              {running && <ChevronDown size={17} aria-hidden="true" />}
              {running ? '收起进度' : ready ? '开始升级' : '知道了'}
            </button>
          </GlassDialogFooter>
        </GlassDialogContent>
      </GlassDialog>
    );
  }

  return { default: Dialog };
});
