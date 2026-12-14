import { useState } from 'react';
import { ArrowRight, X } from 'lucide-react';
import { GlassButton } from '../ui/GlassPrimitives';
import './chinaTargets.css';

// Decorative skyline only. The monitoring map uses real configured locations.
export function CitySkyline() {
  return (
    <svg
      className="ct-skyline"
      viewBox="0 0 530 156"
      aria-hidden="true"
      fill="none"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <g stroke="currentColor" opacity=".22">
        {[25, 63, 101, 139].map((y) => (
          <path key={y} d={`M20 ${y}h510`} strokeDasharray="1 7" />
        ))}
        {Array.from({ length: 14 }, (_, i) => (
          <path key={i} d={`M${35 + i * 38} 5v145`} strokeDasharray="1 7" />
        ))}
      </g>
      <path
        stroke="currentColor"
        opacity=".4"
        d="M8 129h49v-16h13v-8h7v24h12v-29h14v29h22v-14h9v14h47v-15h17v15h12V87h15v42h18v-25h15v25h33v-18h12V80h15v49h12V65l19-14v78h16v-22h15v22h16v-11h19v11h20V95h18v34h10v-23h12v23h28"
      />
      <g stroke="currentColor" strokeWidth="1.6">
        <path d="M42 136h460M125 136v-10h69v10m-62-10v-16h54v16m-57-16h61l-13-7h-35zm13-7v-8h35v8m-41-8q17-4 23-13 6 9 24 13zm23-13v-8m-17 38v13m11-13v13m12-13v13m11-13v13" />
        <path d="M251 136l18-35m20 35-17-35m-7-15v-18m8 18v-18m-8-11 4-23 4 23m-7 45v34m7-34v34m22 0V76l16-11v71m-12-57v28m6-32v31" />
        <circle cx="269" cy="94" r="11" />
        <circle cx="269" cy="62" r="7" />
        <path d="M389 136q17-43 3-66h24q-13 26 4 66zm3-66 28 66m-4-66-27 66m15-66V50m-5 18v-9m10 9V57" />
      </g>
      <g stroke="var(--hm-gold)" strokeWidth="1.6">
        <path d="M48 102Q91 36 159 69Q200-2 269 28Q346-9 404 44Q470 18 506 76" strokeDasharray="4 5" />
        {[
          [159, 69],
          [269, 28],
          [404, 44],
        ].map(([x, y]) => (
          <g key={x}>
            <circle cx={x} cy={y} r="10" fill="var(--hm-gold)" opacity=".12" />
            <circle cx={x} cy={y} r="4" fill="var(--hm-gold)" />
          </g>
        ))}
      </g>
    </svg>
  );
}

const dismissedKey = 'hm_china_target_hint_dismissed';
export function ChinaSetupHint({ onStart }: { onStart: () => void }) {
  const [dismissed, setDismissed] = useState(() => {
    try {
      return localStorage.getItem(dismissedKey) === '1';
    } catch {
      return false;
    }
  });
  if (dismissed) return null;
  function dismiss() {
    setDismissed(true);
    try {
      localStorage.setItem(dismissedKey, '1');
    } catch {
      /* optional preference */
    }
  }
  return (
    <section className="ct-hint ct-hero hm-card mb-5" aria-label="四网探测引导">
      <CitySkyline />
      <button type="button" onClick={dismiss} className="ct-close" aria-label="关闭四网探测引导">
        <X size={16} />
      </button>
      <h2>配置中国四网探测</h2>
      <p>选择城市，填写运营商的目标地址和端口，即可对比不同线路的延迟与丢包。</p>
      <div className="flex items-center gap-3 mt-3">
        <GlassButton
          size="sm"
          material="tinted"
          className="hm-primary"
          icon={<ArrowRight />}
          onClick={() => {
            dismiss();
            onStart();
          }}
        >
          设置四网目标
        </GlassButton>
        <button
          type="button"
          onClick={dismiss}
          className="text-xs text-[var(--hm-muted)] hover:text-[var(--hm-text)]"
        >
          稍后设置
        </button>
      </div>
    </section>
  );
}
