import { useState } from 'react';
import { Check, RefreshCw } from 'lucide-react';
import { GlassButton } from '../ui/GlassPrimitives';
import { StatusPill, notify } from '../ui/GlassSurface';
import { apiFetch } from '../../api';

export function HostProbeSetup({ host, chinaTargetCount }: { chinaTargetCount: number | null; host: { id?: string; profile?: string; inbound?: { enabled?: boolean } } }) {
  const [chinaStatus, setChinaStatus] = useState<'idle' | 'loading' | 'done' | 'error'>('idle');
  const [chinaHint, setChinaHint] = useState('');
  const [tcpMeshStatus, setTcpMeshStatus] = useState<'idle' | 'loading' | 'done' | 'error'>('idle');
  const [tcpMeshHint, setTcpMeshHint] = useState('');

  const handleEnableChinaISP = async () => {
    const hostId = host.id;
    if (!hostId || !chinaTargetCount || chinaStatus === 'loading' || chinaStatus === 'done') return;
    setChinaStatus('loading');
    setChinaHint('');
    try {
      const res = await apiFetch<{ added?: number }>(`/api/v1/network/china-isp/${hostId}`, {
        method: 'POST',
      });
      const hint = typeof res?.added === 'number' && res.added > 0 ? `已添加 ${res.added} 条` : '已开启';
      setChinaStatus('done');
      setChinaHint(hint);
      notify.success('中国四网探测已开启', hint);
    } catch (ex: any) {
      const msg = ex?.message || '开启失败，请重试';
      setChinaStatus('error');
      setChinaHint(msg);
      notify.error('开启中国四网探测失败', msg);
    }
  };

  const handleEnableTCPMesh = async () => {
    const hostId = host.id;
    if (!hostId || tcpMeshStatus === 'loading' || tcpMeshStatus === 'done') return;
    setTcpMeshStatus('loading');
    setTcpMeshHint('');
    try {
      const res = await apiFetch<{ added?: number }>(`/api/v1/network/tcp-mesh/${hostId}`, {
        method: 'POST',
      });
      const hint =
        typeof res?.added === 'number' && res.added > 0
          ? `已添加 ${res.added} 条`
          : '暂无可互通的入站节点';
      setTcpMeshStatus('done');
      setTcpMeshHint(hint);
      notify.success('节点间 TCP 互测已配置', hint);
    } catch (ex: any) {
      const msg = ex?.message || '开启失败，请重试';
      setTcpMeshStatus('error');
      setTcpMeshHint(msg);
      notify.error('开启 TCP 互测失败', msg);
    }
  };

  if (host.profile === 'ops-lite' && !host.inbound?.enabled) return null;
  return (
    <div className="p-3.5 hm-card-subtle space-y-2.5 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <span className="font-semibold text-[var(--hm-text)]">是否为该节点开启网络探测？</span>
        <span className="text-[11px] text-[var(--hm-muted)]">可跳过，后续可在「探测目标」手动添加</span>
      </div>
      <div className="space-y-2">
        {host.profile !== 'ops-lite' && (
          <div className="flex items-center justify-between gap-3 px-3.5 py-2.5 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
            <div className="min-w-0">
              <div className="font-medium text-[var(--hm-text)]">中国四网探测</div>
              <div className="text-[11px] text-[var(--hm-muted)] mt-0.5">
                {chinaStatus === 'error' ? (
                  <span className="text-hm-error">{chinaHint}</span>
                ) : chinaStatus === 'done' && chinaHint ? (
                  <span className="text-hm-ok">{chinaHint}</span>
                ) : (
                  chinaTargetCount ? `已配置 ${chinaTargetCount} 个探测目标` : '请在系统设置 → 网络与路由 → 中国四网中填写地址和端口，再应用到此节点。'
                )}
              </div>
            </div>
            {!chinaTargetCount ? null : chinaStatus === 'done' ? (
              <StatusPill tone="ok">
                <Check className="w-3 h-3 shrink-0" /> 已开启
              </StatusPill>
            ) : (
              <GlassButton
                size="sm"
                material="tinted"
                disabled={chinaStatus === 'loading'}
                onClick={handleEnableChinaISP}
                iconPosition="start"
                icon={chinaStatus === 'loading' ? <RefreshCw className="animate-spin" /> : undefined}
                className="hm-primary shrink-0"
              >
                {chinaStatus === 'loading' ? '开启中' : '开启'}
              </GlassButton>
            )}
          </div>
        )}

        <div className="flex items-center justify-between gap-3 px-3.5 py-2.5 rounded-[12px] bg-[var(--hm-surface)] border border-[var(--hm-border)]">
          <div className="min-w-0">
            <div className="font-medium text-[var(--hm-text)]">节点间 TCP 互测</div>
            <div className="text-[11px] text-[var(--hm-muted)] mt-0.5">
              {tcpMeshStatus === 'error' ? (
                <span className="text-hm-error">{tcpMeshHint}</span>
              ) : tcpMeshStatus === 'done' && tcpMeshHint ? (
                <span className="text-hm-ok">{tcpMeshHint}</span>
              ) : (
                '与已纳管节点建立 TCPing 延迟探测'
              )}
            </div>
          </div>
          {tcpMeshStatus === 'done' ? (
            <StatusPill tone="ok">
              <Check className="w-3 h-3 shrink-0" /> 已开启
            </StatusPill>
          ) : (
            <GlassButton
              size="sm"
              material="tinted"
              disabled={tcpMeshStatus === 'loading'}
              onClick={handleEnableTCPMesh}
              iconPosition="start"
              icon={tcpMeshStatus === 'loading' ? <RefreshCw className="animate-spin" /> : undefined}
              className="hm-primary shrink-0"
            >
              {tcpMeshStatus === 'loading' ? '开启中' : '开启'}
            </GlassButton>
          )}
        </div>
      </div>
    </div>
  );
}
