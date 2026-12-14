import React from 'react';
import { Terminal } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { Switch } from '../../components/ui/GlassControls';
import { StatusPill } from '../../components/ui/GlassSurface';
import { DirectSSHConnectionsPanel } from '../../components/DirectSSHConnectionsPanel';
import { fmtTime } from '../../api';
// hm:if webssh
import type { DirectSSHLaunchAction } from '../../utils/directSsh';
// hm:end

export interface DirectSSHSettingsTabProps {
  defaultSSHUser: string;
  setDefaultSSHUser: (value: string) => void;
  sshSettingsUpdatedAt: string;
  sshSettingsSaving: boolean;
  launchNativeTerminal: boolean;
  sshToggleSaving: boolean;
  sshNativeSyncEpoch: number;
  nativeSSHSupport: { supported: boolean; platformLabel: string };
  saveDirectSSHSettings: (e: React.FormEvent) => Promise<void> | void;
  toggleLaunchNativeTerminal: (checked: boolean) => Promise<void> | void;
  // hm:if webssh
  webSSHEnabled: boolean;
  sshWebSyncEpoch: number;
  isMobileSSHDevice: boolean;
  effectiveSSHAction: DirectSSHLaunchAction;
  toggleWebSSHEnabled: (checked: boolean) => Promise<void> | void;
  // hm:end
}

export const DirectSSHSettingsTab: React.FC<DirectSSHSettingsTabProps> = ({
  defaultSSHUser,
  setDefaultSSHUser,
  sshSettingsUpdatedAt,
  sshSettingsSaving,
  launchNativeTerminal,
  sshToggleSaving,
  sshNativeSyncEpoch,
  nativeSSHSupport,
  saveDirectSSHSettings,
  toggleLaunchNativeTerminal,
  // hm:if webssh
  webSSHEnabled,
  sshWebSyncEpoch,
  isMobileSSHDevice,
  effectiveSSHAction,
  toggleWebSSHEnabled,
  // hm:end
}) => (
  <div className="space-y-4 text-xs">
    <form onSubmit={saveDirectSSHSettings} className="hm-card p-4 md:p-5 space-y-4">
      <div className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Terminal className="w-4 h-4 text-hm-accent shrink-0" />
            <h3 className="text-sm font-semibold text-[var(--hm-text)]">SSH 连接设置</h3>
          </div>
          {sshSettingsUpdatedAt && (
            <span className="text-[11px] font-mono tabular-nums text-[var(--hm-muted)]">
              更新于 {fmtTime(sshSettingsUpdatedAt)}
            </span>
          )}
        </div>
        <div className="space-y-2">
          <div className="text-[var(--hm-text)] font-medium">默认 SSH 登录账户</div>
          <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
            节点未单独指定时默认使用此登录账户（默认 <code className="font-mono text-hm-accent">root</code>）。
          </p>
          <div className="flex flex-wrap items-center gap-2">
            <input
              value={defaultSSHUser}
              onChange={(e) => setDefaultSSHUser(e.target.value)}
              placeholder="root"
              className="hm-input w-full sm:w-56 h-8 px-3 font-mono"
            />
            <GlassButton
              type="submit"
              size="sm"
              material="tinted"
              disabled={sshSettingsSaving || sshToggleSaving}
              className="mobile:flex-1 sm:flex-initial hm-primary"
            >
              {sshSettingsSaving ? '保存中...' : '保存'}
            </GlassButton>
            {defaultSSHUser.trim() !== 'root' && (
              <GlassButton
                type="button"
                size="sm"
                material="clear"
                onClick={() => setDefaultSSHUser('root')}
              >
                恢复 root
              </GlassButton>
            )}
          </div>
        </div>
      </div>

      <div className="pt-3.5 border-t border-[var(--hm-border)] space-y-4">
        <div className="flex items-start gap-2.5 select-none">
          <div className="pt-0.5 shrink-0">
            <Switch
              size="sm"
              label=""
              aria-label="在支持的系统上直接唤起系统终端"
              syncEpoch={sshNativeSyncEpoch}
              checked={launchNativeTerminal}
              disabled={sshToggleSaving || sshSettingsSaving}
              onChange={(checked) => void toggleLaunchNativeTerminal(checked)}
            />
          </div>
          <div
            className={`space-y-1 min-w-0 ${sshToggleSaving || sshSettingsSaving ? 'cursor-not-allowed' : 'cursor-pointer'}`}
            onClick={() => {
              if (!sshToggleSaving && !sshSettingsSaving) {
                void toggleLaunchNativeTerminal(!launchNativeTerminal);
              }
            }}
          >
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-[var(--hm-text)]">在支持的系统上直接唤起系统终端</span>
              <StatusPill tone={nativeSSHSupport.supported ? 'ok' : 'neutral'} className="text-[10px]">
                {nativeSSHSupport.platformLabel} ·{' '}
                {nativeSSHSupport.supported ? '支持原生 ssh://' : '不支持原生 ssh://'}
              </StatusPill>
            </div>
            <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
              在原生支持 <code className="font-mono text-hm-accent">ssh://</code> 的桌面系统（如 macOS）优先唤起系统终端。唤起失败时可以复制命令。
            </p>
          </div>
        </div>

        {/* hm:if webssh */}
        <div className="pt-3.5 border-t border-[var(--hm-border)] flex items-start gap-2.5 select-none">
          <div className="pt-0.5 shrink-0">
            <Switch
              size="sm"
              label=""
              aria-label="启用内置 WebSSH（含 SFTP）"
              syncEpoch={sshWebSyncEpoch}
              checked={webSSHEnabled}
              disabled={sshToggleSaving || sshSettingsSaving}
              onChange={(checked) => void toggleWebSSHEnabled(checked)}
            />
          </div>
          <div
            className={`space-y-1 min-w-0 ${sshToggleSaving || sshSettingsSaving ? 'cursor-not-allowed' : 'cursor-pointer'}`}
            onClick={() => {
              if (!sshToggleSaving && !sshSettingsSaving) {
                void toggleWebSSHEnabled(!webSSHEnabled);
              }
            }}
          >
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-[var(--hm-text)]">启用内置 WebSSH（含 SFTP）</span>
              <StatusPill tone={effectiveSSHAction === 'copy' ? 'neutral' : 'info'} className="text-[10px]">
                当前生效：
                {effectiveSSHAction === 'native'
                  ? webSSHEnabled
                    ? '优先系统终端（失败自动切 WebSSH）'
                    : '唤起系统终端'
                  : effectiveSSHAction === 'webssh'
                    ? isMobileSSHDevice
                      ? '移动端默认 WebSSH'
                      : '内置 WebSSH'
                    : '仅复制 SSH 命令'}
              </StatusPill>
            </div>
            <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
              开启后，未启用或不支持原生终端唤起（含唤起无响应）以及所有移动端设备点击 SSH 将默认打开内置 WebSSH 与 SFTP 文件管理工作台；关闭后将立即断开现有网页终端并回退为仅复制 SSH 命令（支持原生终端的桌面端仍受上方开关控制）。
            </p>
          </div>
        </div>
        {/* hm:end */}
      </div>
    </form>

    <DirectSSHConnectionsPanel />
  </div>
);

export default DirectSSHSettingsTab;
