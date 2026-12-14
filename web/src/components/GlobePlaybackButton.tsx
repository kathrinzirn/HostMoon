import { Pause, Play } from 'lucide-react';

export function GlobePlaybackButton({ playing, label, onClick }: {
  playing: boolean;
  label: string;
  onClick: () => void;
}) {
  return (
    <button type="button" onClick={onClick} aria-label={label} title={label}
      className={`hm-pill-btn !p-0 size-8 inline-grid place-items-center shrink-0 !rounded-full ${playing ? 'hm-pill-btn-active' : ''}`}>
      {playing ? <Pause className="size-3.5" /> : <Play className="size-3.5 translate-x-px" />}
    </button>
  );
}
