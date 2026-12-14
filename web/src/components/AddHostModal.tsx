import React, { useEffect, useRef, useState } from 'react';
import {
  Copy, Check, Terminal, Shield, Server, Radio, RefreshCw, WrapText,
  CheckCircle2, AlertTriangle, ArrowRight, ChevronDown, Sparkles
} from 'lucide-react';
import {
  GlassButton,
  GlassButtonGroup,
  GlassButtonGroupItem,
  GlassButtonGroupSeparator,
} from '@/components/ui/GlassPrimitives';
import { Switch } from './ui/GlassControls';
import { apiFetch, copyToClipboard } from '../api';
import { SelectDropdown } from './SelectDropdown';
import { Sheet } from './ui/Sheet';
import { notify } from './ui/GlassSurface';
// hm:if network
import { HostProbeSetup } from './network/HostProbeSetup';
// hm:end

interface AddHostModalProps {
  // hm:if network
  chinaTargetCount: number | null;
  // hm:end
  onClose: () => void;
  onCreated: () => void;
}

const fullProfileFeatures = [
  '主机监控',
].join('、') + '与运维执行';

export const AddHostModal: React.FC<AddHostModalProps> = ({ onClose, onCreated,
  // hm:if network
  chinaTargetCount,
  // hm:end
}) => {
  const formRef = useRef<HTMLFormElement>(null);
  const submittingRef = useRef(false);
  const [folders, setFolders] = useState<any[]>([]);
  const [name, setName] = useState('');
  const [folderId, setFolderId] = useState('');
  const [profile, setProfile] = useState<'full' | 'ops-lite' | 'monitor-only'>('full');
  const [iata, setIata] = useState('');
  const [geoOverrideOpen, setGeoOverrideOpen] = useState(false);
  const [address, setAddress] = useState('');
  const [notes, setNotes] = useState('');

  // NAT 入站、直连 SSH 与中继 C
  const [inboundEnabled, setInboundEnabled] = useState(false);
  const [sshEnabled, setSshEnabled] = useState(false);
  const [relayCapable, setRelayCapable] = useState(false);
  const [listenPort, setListenPort] = useState('18445');
  const [advertiseHost, setAdvertiseHost] = useState('');
  const [advertisePort, setAdvertisePort] = useState('');

  // 账单配置（按主网卡或指定网卡 1x 计费）
  const [billingCycle, setBillingCycle] = useState<'monthly' | 'weekly' | 'rolling_30d' | 'none'>('monthly');
  const [resetDay, setResetDay] = useState('01-00:00');
  const [quotaGB, setQuotaGB] = useState('1000');
  const [includeNICsText, setIncludeNICsText] = useState('');
  const [billingMode, setBillingMode] = useState<'total' | 'tx_only' | 'max_dir'>('total');
  const [p95Mode, setP95Mode] = useState<'max_of_both' | 'max_per_bucket' | 'tx_only' | 'rx_only'>('max_of_both');
  const [useBinaryUnit, setUseBinaryUnit] = useState(false);

  // 公开配置
  const [publicVisible, setPublicVisible] = useState(false);
  const [publicAlias, setPublicAlias] = useState('');

  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [result, setResult] = useState<any>(null);
  const [copied, setCopied] = useState<string>('');
  const [copyWarn, setCopyWarn] = useState('');
  const [wrapInstallCmd, setWrapInstallCmd] = useState(false);
  const [wrapUninstallCmd, setWrapUninstallCmd] = useState(false);

  useEffect(() => {
    apiFetch<any[]>('/api/v1/folders?kind=hosts')
      .then((res) => setFolders(res || []))
      .catch(() => setFolders([]));
  }, []);

  const handleCopy = async (key: string, txt: string, toastLabel = '已复制到剪贴板') => {
    setCopyWarn('');
    const ok = await copyToClipboard(txt);
    if (ok) {
      setCopied(key);
      notify.success(toastLabel);
      setTimeout(() => setCopied(''), 1800);
    } else {
      setCopyWarn('当前浏览器上下文不支持自动复制，请手动选中命令文本后按 Ctrl/⌘+C 复制');
      notify.error('复制失败', '请手动选中命令文本后复制');
    }
  };

  const performCreate = async () => {
    if (submittingRef.current || loading) return;
    if (formRef.current && !formRef.current.reportValidity()) {
      const msg = '请填写必填的节点名称';
      setError(msg);
      throw new Error(msg);
    }
    if (!name.trim()) {
      const msg = '节点名称不能为空';
      setError(msg);
      throw new Error(msg);
    }
    submittingRef.current = true;
    setError('');
    setLoading(true);
    try {
      const lp = parseInt(listenPort, 10) || 18445;
      const ap = parseInt(advertisePort, 10) || lp;
      const res: any = await apiFetch('/api/v1/hosts', {
        method: 'POST',
        idempotent: true,
        body: JSON.stringify({
          name: name.trim(),
          kind: 'agent',
          profile,
          folder_id: folderId,
          iata: iata.trim().toUpperCase(),
          address: address.trim(),
          notes: notes.trim(),
          billing: {
            cycle: billingCycle,
            reset_schedule_utc: resetDay.trim() || '01-00:00',
            quota_gb: parseFloat(quotaGB) || 0,
            billing_mode: billingMode,
            p95_mode: p95Mode,
            use_binary_unit: useBinaryUnit,
            include_nics: includeNICsText
              .split(/[,\s]+/)
              .map((s) => s.trim())
              .filter(Boolean),
          },
          inbound: {
            enabled: inboundEnabled,
            listen_port: inboundEnabled ? lp : 0,
            listen_addr: inboundEnabled ? `:${lp}` : '',
            advertise_host: advertiseHost.trim() || address.trim(),
            advertise_port: inboundEnabled ? ap : 0,
            relay_capable: inboundEnabled && relayCapable,
            ssh_enabled: inboundEnabled && profile !== 'monitor-only' && sshEnabled,
          },
          public: {
            visible: publicVisible && profile !== 'ops-lite',
            public_alias: publicAlias.trim(),
            show_system: true,
            show_bandwidth: true,
            show_billing: false,
          },
        }),
      });
      setResult(res);
      notify.success(`节点「${res?.host?.name || name.trim()}」已创建`, '一次性安装命令 60 分钟内有效');
      onCreated();
    } catch (err: any) {
      setError(err?.message || '创建失败');
    } finally {
      submittingRef.current = false;
      setLoading(false);
    }
  };

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    if (submittingRef.current || loading) return;
    void performCreate();
  };

  const formId = 'hm-add-host-form';

  return (
    <Sheet
      open
      onClose={() => !loading && onClose()}
      dismissible={!loading}
      variant="full"
      desktop="dialog"
      desktopMaxWidth="max-w-2xl"
      closeLabel={result ? '关闭' : '取消'}
      title={
        <span className="inline-flex items-center gap-2">
          <span className="flex size-7 items-center justify-center rounded-[9px] bg-hm-accent/12 text-hm-accent shrink-0">
            <Server className="w-4 h-4" />
          </span>
          <span>{result ? '安装命令' : '添加主机节点'}</span>
        </span>
      }
      footer={
        result ? (
          <div className="flex justify-end">
            <GlassButton
              size="md"
              material="tinted"
              onClick={onClose}
              className="w-full md:w-auto hm-primary"
            >
              完成
            </GlassButton>
          </div>
        ) : (
          <div className="flex flex-col-reverse md:flex-row md:items-center md:justify-end gap-2">
            <GlassButton
              size="md"
              disabled={loading}
              onClick={onClose}
              className="hidden md:inline-flex"
            >
              取消
            </GlassButton>
            <GlassButton
              type="submit"
              form={formId}
              size="md"
              material="tinted"
              disabled={loading}
              aria-label="创建并生成安装命令"
              icon={loading ? <RefreshCw className="animate-spin" /> : <ArrowRight />}
              iconPosition={loading ? 'start' : 'end'}
              className="w-full md:w-auto justify-center hm-primary"
            >
              {loading ? '创建中…' : '创建并生成安装命令'}
            </GlassButton>
          </div>
        )
      }
    >
      {result ? (
        <div className="space-y-4">
          <div className="p-3.5 rounded-[14px] bg-hm-positive/12 border border-hm-positive/28 text-hm-ok text-sm flex items-start gap-2.5">
            <CheckCircle2 className="w-4 h-4 shrink-0 mt-0.5" />
            <span>
              节点 <b>{result.host.name}</b> 已创建，一次性安装命令 60 分钟内有效，请在目标主机复制执行：
            </span>
          </div>

          {copyWarn && (
            <div className="p-3 rounded-[14px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn text-xs flex items-start gap-2">
              <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
              <span>{copyWarn}</span>
            </div>
          )}

          {result.install ? (
            <>
              <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--hm-muted)]">
                  <span className="flex items-center gap-1.5 min-w-0 font-medium text-[var(--hm-text-secondary)]">
                    <Terminal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
                    <span>一键安装命令（自动识别 Linux/macOS + x64/ARM64）</span>
                  </span>
                  <GlassButtonGroup material="clear" size="sm" aria-label="安装命令操作">
                    <GlassButtonGroupItem onClick={() => setWrapInstallCmd((v) => !v)}>
                      <WrapText className={wrapInstallCmd ? 'text-hm-accent' : undefined} />
                      <span className={wrapInstallCmd ? 'text-hm-accent font-semibold' : undefined}>
                        {wrapInstallCmd ? '已换行' : '自动换行'}
                      </span>
                    </GlassButtonGroupItem>
                    <GlassButtonGroupSeparator />
                    <GlassButtonGroupItem onClick={() => handleCopy('install', result.install.linux_command, '已复制一键安装命令')}>
                      {copied === 'install' ? (
                        <Check className="text-hm-ok" />
                      ) : (
                        <Copy className="text-hm-accent" />
                      )}
                      <span className={copied === 'install' ? 'text-hm-ok' : undefined}>
                        {copied === 'install' ? '已复制' : '复制命令'}
                      </span>
                    </GlassButtonGroupItem>
                  </GlassButtonGroup>
                </div>
                <pre
                  style={{ color: '#7dd3fc' }}
                  className={`hm-terminal p-3.5 border text-xs overflow-x-auto font-mono select-all ${
                    wrapInstallCmd ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'
                  }`}
                >
                  {result.install.linux_command}
                </pre>
              </div>

              <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--hm-muted)]">
                  <span className="font-medium text-[var(--hm-text-secondary)]">一键彻底卸载命令</span>
                  <GlassButtonGroup material="clear" size="sm" aria-label="卸载命令操作">
                    <GlassButtonGroupItem onClick={() => setWrapUninstallCmd((v) => !v)}>
                      <WrapText className={wrapUninstallCmd ? 'text-hm-accent' : undefined} />
                      <span className={wrapUninstallCmd ? 'text-hm-accent font-semibold' : undefined}>
                        {wrapUninstallCmd ? '已换行' : '自动换行'}
                      </span>
                    </GlassButtonGroupItem>
                    <GlassButtonGroupSeparator />
                    <GlassButtonGroupItem onClick={() => handleCopy('uninstall', result.install.uninstall_command, '已复制一键卸载命令')}>
                      {copied === 'uninstall' ? (
                        <Check className="text-hm-ok" />
                      ) : (
                        <Copy />
                      )}
                      <span className={copied === 'uninstall' ? 'text-hm-ok' : undefined}>
                        {copied === 'uninstall' ? '已复制' : '复制卸载'}
                      </span>
                    </GlassButtonGroupItem>
                  </GlassButtonGroup>
                </div>
                <pre
                  style={{ color: '#fda4af' }}
                  className={`hm-terminal p-3.5 border text-xs overflow-x-auto font-mono select-all ${
                    wrapUninstallCmd ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'
                  }`}
                >
                  {result.install.uninstall_command}
                </pre>
              </div>
            </>
          ) : (
            <div className="p-3.5 rounded-[14px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn text-xs">
              主机已创建成功，但安装命令暂未生成（{result.install_error || '请进入节点详情页重新获取安装命令'}）。
            </div>
          )}

          {/* hm:if network */}
          {result.host && <HostProbeSetup host={result.host} chinaTargetCount={chinaTargetCount} />}
          {/* hm:end */}
        </div>
      ) : (
        <form ref={formRef} id={formId} onSubmit={handleSubmit} className="space-y-4">
          <button type="submit" tabIndex={-1} aria-hidden="true" className="sr-only">
            提交
          </button>
          {error && (
            <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error text-xs flex items-start gap-2">
              <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
              <span>{error}</span>
            </div>
          )}

          {/* 三档安装模式选择（移动端单列单选卡，桌面 3 列） */}
          <div>
            <label className="block text-xs text-[var(--hm-muted)] mb-2">Agent 安装模式（按节点用途裁剪模块）</label>
            <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
              {[
                { id: 'full', title: '全能模式', desc: fullProfileFeatures },
                { id: 'ops-lite', title: '轻量运维', desc: '仅用于命令执行与文件传输，不采集监控' },
                { id: 'monitor-only', title: '仅监控', desc: '仅采集指标与探测，禁用远程执行' },
              ].map((p) => {
                const selected = profile === p.id;
                return (
                  <button
                    key={p.id}
                    type="button"
                    onClick={() => setProfile(p.id as any)}
                    className={`w-full p-3.5 rounded-[14px] border text-left transition flex items-start gap-2.5 md:block ${
                      selected
                        ? 'border-hm-accent bg-hm-accent/10'
                        : 'border-[var(--hm-border)] bg-[var(--hm-surface-2)] hover:border-[var(--hm-border-strong)]'
                    }`}
                  >
                    <span
                      className={`mt-0.5 md:hidden w-4 h-4 rounded-full border-2 shrink-0 flex items-center justify-center ${
                        selected
                          ? 'border-hm-accent'
                          : 'border-[var(--hm-muted)]/50'
                      }`}
                    >
                      {selected && <span className="w-2 h-2 rounded-full bg-hm-accent" />}
                    </span>
                    <div className="min-w-0">
                      <div
                        className={`text-xs font-semibold ${
                          selected
                            ? 'text-hm-accent'
                            : 'text-[var(--hm-text)]'
                        }`}
                      >
                        {p.title}
                      </div>
                      <div className="text-[11px] text-[var(--hm-muted)] mt-0.5 leading-snug whitespace-normal">{p.desc}</div>
                    </div>
                  </button>
                );
              })}
            </div>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div>
              <label className="block text-xs text-[var(--hm-muted)] mb-1">节点名称 *</label>
              <input
                required
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="如 🇯🇵 JP-Tokyo-01 或 Home-Gateway"
                className="hm-input w-full h-10 px-3 text-sm"
              />
            </div>
            <div>
              <label className="block text-xs text-[var(--hm-muted)] mb-1">所属分组</label>
              <SelectDropdown
                size="md"
                className="w-full"
                value={folderId}
                onChange={setFolderId}
                options={[
                  { value: '', label: '未分组' },
                  ...folders.map((f) => ({ value: f.id, label: f.name })),
                ]}
              />
            </div>
            <div>
              <label className="block text-xs text-[var(--hm-muted)] mb-1">公网域名 / IP（可选）</label>
              <input
                value={address}
                onChange={(e) => setAddress(e.target.value)}
                placeholder="node-01.example.com"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className="hm-input w-full h-10 px-3 text-sm font-mono"
              />
            </div>
            <div>
              <label className="block text-xs text-[var(--hm-muted)] mb-1">备注（可选）</label>
              <input
                value={notes}
                onChange={(e) => setNotes(e.target.value)}
                placeholder="节点用途说明"
                className="hm-input w-full h-10 px-3 text-sm"
              />
            </div>
          </div>

          {/* 位置 IATA，外部 GeoIP 由服务端显式启用。 */}
          <div className="hm-card-subtle overflow-hidden">
            <button
              type="button"
              aria-expanded={geoOverrideOpen}
              onClick={() => setGeoOverrideOpen((v) => !v)}
              className="w-full px-3.5 py-2.5 flex items-center justify-between gap-2 text-left hover:bg-black/[0.025] dark:hover:bg-white/[0.03] transition cursor-pointer"
            >
              <div className="flex items-center gap-2 min-w-0">
                <Sparkles className="w-4 h-4 text-hm-accent shrink-0" />
                <span className="text-xs font-semibold text-[var(--hm-text)] whitespace-nowrap">
                  位置 IATA
                </span>
                {iata.trim() ? (
                  <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-hm-accent/12 text-hm-accent text-[10.5px] font-medium truncate">
                    {iata.trim().toUpperCase()}
                  </span>
                ) : (
                  <span className="inline-flex items-center px-2 py-0.5 rounded-full bg-[var(--hm-surface-2)] text-[var(--hm-muted)] text-[10.5px] font-medium whitespace-nowrap">
                    选填
                  </span>
                )}
              </div>
              <span className="inline-flex items-center gap-1 text-[11px] text-[var(--hm-muted)] shrink-0">
                <span>{geoOverrideOpen ? '收起' : '手动填写'}</span>
                <ChevronDown
                  className={`w-3.5 h-3.5 transition-transform duration-200 ${geoOverrideOpen ? 'rotate-180' : ''}`}
                />
              </span>
            </button>
            {geoOverrideOpen && (
              <div className="px-3.5 pb-3.5 pt-2 border-t border-[var(--hm-border)] space-y-2.5">
                <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
                  新部署默认关闭外部定位查询。仅当服务端通过 <code className="break-all">HOSTMOON_GEOIP_PROVIDERS</code>
                  {' '}或启动参数启用外部 GeoIP 时，留空才会在创建或上线后使用节点公网 IP 查询机房和地图坐标。手动填写的值会保留。
                </p>
                <div>
                  <label className="block text-xs text-[var(--hm-muted)] mb-1">机房三字码 IATA（选填）</label>
                  <input
                    value={iata}
                    onChange={(e) => setIata(e.target.value)}
                    placeholder="如 NRT / SJC"
                    autoCapitalize="characters"
                    autoCorrect="off"
                    className="hm-input w-full h-9 px-3 text-xs uppercase font-mono"
                  />
                </div>
              </div>
            )}
          </div>

          {/* NAT 自定义入站端口与可信中继 C 设置 */}
          <div className="p-3.5 hm-card-subtle space-y-3">
            <div className="flex items-center justify-between gap-2 min-h-[34px]">
              <div
                onClick={() => setInboundEnabled((v) => !v)}
                className="flex items-center gap-2 cursor-pointer select-none"
              >
                <Radio className="w-4 h-4 text-hm-accent shrink-0" />
                <span className="text-xs font-semibold text-[var(--hm-text)]">开启入站监听</span>
              </div>
              <Switch
                size="sm"
                label=""
                aria-label="开启入站监听"
                checked={inboundEnabled}
                onChange={setInboundEnabled}
              />
            </div>
            {inboundEnabled && (
              <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5 pt-1">
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">本机监听端口</label>
                  <input
                    inputMode="numeric"
                    value={listenPort}
                    onChange={(e) => setListenPort(e.target.value)}
                    className="hm-input w-full h-9 px-2.5 text-xs font-mono"
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">外网映射地址</label>
                  <input
                    value={advertiseHost}
                    onChange={(e) => setAdvertiseHost(e.target.value)}
                    placeholder="留空则用域名/IP"
                    autoCapitalize="none"
                    autoCorrect="off"
                    className="hm-input w-full h-9 px-2.5 text-xs font-mono"
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">NAT 外网映射端口</label>
                  <input
                    inputMode="numeric"
                    value={advertisePort}
                    onChange={(e) => setAdvertisePort(e.target.value)}
                    placeholder="同本机端口可留空"
                    className="hm-input w-full h-9 px-2.5 text-xs font-mono"
                  />
                </div>
                <div className="col-span-full flex items-center justify-between gap-3 text-xs text-[var(--hm-text)] pt-1.5 border-t border-[var(--hm-border)] min-h-[34px]">
                  <span
                    onClick={() => {
                      if (profile !== 'monitor-only') setSshEnabled((v) => !v);
                    }}
                    className={`select-none ${
                      profile === 'monitor-only'
                        ? 'text-[var(--hm-muted)] cursor-not-allowed'
                        : 'cursor-pointer'
                    }`}
                  >
                    开启 SSH（复用入站端口{profile === 'monitor-only' ? ' · 仅监控模式不可用' : ''}）
                  </span>
                  <Switch
                    size="sm"
                    label=""
                    aria-label="开启直连 SSH（复用入站端口）"
                    disabled={profile === 'monitor-only'}
                    checked={profile !== 'monitor-only' && sshEnabled}
                    onChange={setSshEnabled}
                  />
                </div>
                <div className="col-span-full flex items-center justify-between gap-3 text-xs text-[var(--hm-text)] min-h-[34px]">
                  <span
                    onClick={() => setRelayCapable((v) => !v)}
                    className="cursor-pointer select-none"
                  >
                    允许作为中继节点
                  </span>
                  <Switch
                    size="sm"
                    label=""
                    aria-label="允许作为中继节点"
                    checked={relayCapable}
                    onChange={setRelayCapable}
                  />
                </div>
              </div>
            )}
          </div>

          {profile !== 'ops-lite' && (
            <div className="p-3.5 hm-card-subtle space-y-3 text-xs">
              <div className="font-semibold text-[var(--hm-text)]">周期账单与 95th 带宽计费规则</div>
              <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-4 gap-2.5">
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">账期周期</label>
                  <SelectDropdown
                    className="w-full"
                    value={billingCycle}
                    onChange={(v) => setBillingCycle(v as any)}
                    options={[
                      { value: 'monthly', label: '按月重置' },
                      { value: 'weekly', label: '按周重置' },
                      { value: 'rolling_30d', label: '滚动 30 天' },
                      { value: 'none', label: '不计费' },
                    ]}
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">重置时间 (UTC)</label>
                  <input
                    value={resetDay}
                    onChange={(e) => setResetDay(e.target.value)}
                    placeholder="08-00:00"
                    className="hm-input w-full h-10 md:h-8 px-2.5 text-xs font-mono"
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">流量配额 ({useBinaryUnit ? 'GiB' : 'GB'})</label>
                  <input
                    inputMode="decimal"
                    value={quotaGB}
                    onChange={(e) => setQuotaGB(e.target.value)}
                    className="hm-input w-full h-10 md:h-8 px-2.5 text-xs font-mono"
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">计费网卡（1x）</label>
                  <input
                    value={includeNICsText}
                    onChange={(e) => setIncludeNICsText(e.target.value)}
                    placeholder="留空自动，如 eth0"
                    title="留空自动检测主网卡，如 eth0"
                    autoCapitalize="none"
                    autoCorrect="off"
                    className="hm-input w-full h-10 md:h-8 px-2.5 text-xs font-mono"
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">流量计费口径</label>
                  <SelectDropdown
                    className="w-full"
                    value={billingMode}
                    onChange={(v) => setBillingMode(v as any)}
                    options={[
                      { value: 'total', label: '双向合计 (TX+RX)' },
                      { value: 'tx_only', label: '仅出站 (TX)' },
                      { value: 'max_dir', label: '取单向较大值' },
                    ]}
                  />
                </div>
                <div>
                  <label className="block text-[11px] text-[var(--hm-muted)] mb-1">95th 带宽口径</label>
                  <SelectDropdown
                    className="w-full"
                    value={p95Mode}
                    onChange={(v) => setP95Mode(v as any)}
                    options={[
                      { value: 'max_of_both', label: 'max(TX95, RX95)' },
                      { value: 'max_per_bucket', label: '每桶取 max 再算 95' },
                      { value: 'tx_only', label: '仅 TX 95th' },
                      { value: 'rx_only', label: '仅 RX 95th' },
                    ]}
                  />
                </div>
                <div className="flex items-center gap-2.5 text-[11px] text-[var(--hm-text)] pt-1 md:pt-4 sm:col-span-2 min-h-[36px]">
                  <Switch
                    size="sm"
                    label=""
                    aria-label="使用二进制 GiB (1024) 计费单位"
                    checked={useBinaryUnit}
                    onChange={setUseBinaryUnit}
                  />
                  <span
                    onClick={() => setUseBinaryUnit((v) => !v)}
                    className="cursor-pointer select-none"
                  >
                    二进制 GiB (1024) · 按所选网卡 1x 计费
                  </span>
                </div>
              </div>
            </div>
          )}

          {profile !== 'ops-lite' && (
            <div className="p-3.5 hm-card-subtle space-y-2.5">
              <div className="flex items-start justify-between gap-3 text-xs text-[var(--hm-text)] min-h-[32px]">
                <span
                  onClick={() => setPublicVisible((v) => !v)}
                  className="inline-flex items-start gap-2 leading-relaxed cursor-pointer select-none"
                >
                  <Shield className="w-3.5 h-3.5 text-hm-ok shrink-0 mt-0.5" />
                  <span>允许在「游客纯只读展示面板」中展示该主机（自动脱敏 IP 与敏感字段）</span>
                </span>
                <div className="pt-0.5 shrink-0">
                  <Switch
                    size="sm"
                    label=""
                    aria-label="允许在游客纯只读展示面板中展示该主机"
                    checked={publicVisible}
                    onChange={setPublicVisible}
                  />
                </div>
              </div>
              {publicVisible && (
                <input
                  value={publicAlias}
                  onChange={(e) => setPublicAlias(e.target.value)}
                  placeholder="游客面板脱敏别名（强烈建议填写，如 JP-Tokyo-01）"
                  className="hm-input w-full h-10 px-3 text-xs"
                />
              )}
            </div>
          )}
        </form>
      )}
    </Sheet>
  );
};
