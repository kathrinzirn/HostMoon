import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import {
  Terminal, FolderUp, Copy, Check, X, CheckCircle2, Fingerprint, RefreshCw,
  AlertTriangle, Clock, Power, ChevronDown, ExternalLink, Link2
} from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { apiFetch, copyToClipboard } from '../api';
import { performPasskeyStepUp } from '../webauthn';
import { useIsMobile } from '../hooks/useMediaQuery';
import { useVisibilityRefresh } from '../hooks/useVisibilityRefresh';
import { SegmentedControl } from './SegmentedControl';
import { Sheet } from './ui/Sheet';
import { StatusPill, notify } from './ui/GlassSurface';
// hm:if webssh
import { Monitor } from 'lucide-react';
import { useWebSSH } from './webssh/useWebSSH';
import type { WebSSHTabRecord } from './webssh/types';
// hm:end
import type {
  DirectSSHPreflight,
  DirectSSHRuntimeProps,
  DirectSSHTriggerRequest,
} from './DirectSSHContext';
import {
  type DirectSSHAddressCandidate,
  type DirectSSHGrantResponse,
  type DirectSSHGrantStatus,
  type DirectSSHLaunchAction,
  type DirectSSHPreferredFamily,
  type DirectSSHRevokeStatus,
  type DirectSSHTemplateId,
  detectDefaultSSHTemplate,
  formatCandidateLabel,
  getValidCandidates,
  hasActiveUserGesture,
  isDesktopSafari,
  launchNativeSSHTerminal,
  observeNativeTerminalLaunch,
  renderDirectSFTPCommand,
  renderDirectSFTPURI,
  renderDirectSSHCommand,
  renderDirectSSHURI,
  selectPreferredCandidate,
} from '../utils/directSsh';

const clockTimeFormatter = new Intl.DateTimeFormat('zh-CN', {
  hour12: false,
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
});

interface ActiveGrantSession {
  hostId: string;
  hostName: string;
  requirePasskey: boolean;
  preferredFamily?: DirectSSHPreferredFamily | null;
  preferredIP?: string | null;
  loading: boolean;
  error?: string;
  grant: DirectSSHGrantResponse | null;
  grantStatus: DirectSSHGrantStatus | null;
  templateId: DirectSSHTemplateId;
  protocolMode: 'ssh' | 'sftp';
  selectedCandidate: DirectSSHAddressCandidate | null;
  launchMode: 'native' | 'copy';
  launched: boolean;
  launchState: 'idle' | 'launching' | 'launched' | 'needs_gesture' | 'unconfirmed';
  manualLaunchBlocked?: boolean;
  copied: boolean;
  copiedUri: boolean;
  revoking: boolean;
  revokeResult: DirectSSHRevokeStatus | null;
  revokeError?: string;
}

export interface StepUpPromptState {
  hostId: string;
  hostName: string;
  targetUser?: string;
  preferredFamily?: DirectSSHPreferredFamily | null;
  preferredIP?: string | null;
  purpose:
    // hm:if webssh
    | 'webssh'
    // hm:end
    | 'default' | 'copy';
  // hm:if webssh
  replaceTabId?: string;
  // hm:end
  busy: boolean;
  error: string;
}

function fmtClockTime(iso?: string): string {
  if (!iso) return '刚刚';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return clockTimeFormatter.format(d);
}

interface GrantCountdownRowProps {
  grantId: string;
  active: boolean;
  expiresAt: string;
  protocolMode: 'ssh' | 'sftp';
  onExpired: (grantId: string) => void;
  statusContent: React.ReactNode;
  copyAction?: React.ReactNode;
}

/** 独立承载未消费 Grant 的每秒倒计时与过期通知，避免每 1s 重渲染整棵 DirectSSHRuntime */
const GrantCountdownRow: React.FC<GrantCountdownRowProps> = React.memo(
  ({ grantId, active, expiresAt, protocolMode, onExpired, statusContent, copyAction }) => {
    const [nowMs, setNowMs] = useState(() => Date.now());
    const expiredSentForRef = useRef<string>('');

    useEffect(() => {
      if (!grantId || !active) return;
      setNowMs(Date.now());
      const t = window.setInterval(() => {
        if (typeof document !== 'undefined' && document.hidden) return;
        setNowMs(Date.now());
      }, 1000);
      const onVisibilityChange = () => {
        if (!document.hidden) setNowMs(Date.now());
      };
      document.addEventListener('visibilitychange', onVisibilityChange);
      return () => {
        window.clearInterval(t);
        document.removeEventListener('visibilitychange', onVisibilityChange);
      };
    }, [grantId, active]);

    const expMs = useMemo(() => (expiresAt ? new Date(expiresAt).getTime() : NaN), [expiresAt]);

    const remainingSec = useMemo(() => {
      if (!active || !Number.isFinite(expMs)) return 0;
      return Math.max(0, Math.ceil((expMs - nowMs) / 1000));
    }, [active, expMs, nowMs]);

    useEffect(() => {
      if (!grantId || !active || !Number.isFinite(expMs)) return;
      if (nowMs >= expMs && expiredSentForRef.current !== grantId) {
        expiredSentForRef.current = grantId;
        onExpired(grantId);
      }
    }, [grantId, active, expMs, nowMs, onExpired]);

    const progressPct = Math.min(100, Math.max(0, (remainingSec / 45) * 100));

    return (
      <>
        <div className="flex items-center justify-between gap-2">
          {statusContent}
          <div className="inline-flex items-center gap-1.5 shrink-0">
            {copyAction}
            <span
              className={`font-mono text-[11px] font-semibold tabular-nums ${
                remainingSec <= 10
                  ? 'text-hm-warn'
                  : 'text-hm-accent'
              }`}
            >
              {remainingSec}s
            </span>
          </div>
        </div>

        <div className="h-1 rounded-full bg-[var(--hm-surface-2)] overflow-hidden">
          <div
            className={`h-full rounded-full transition-all duration-500 ${
              remainingSec <= 10
                ? 'bg-hm-caution'
                : protocolMode === 'sftp'
                  ? 'bg-hm-positive'
                  : 'bg-hm-accent'
            }`}
            style={{ width: `${progressPct}%` }}
          />
        </div>
      </>
    );
  }
);
GrantCountdownRow.displayName = 'GrantCountdownRow';

/** 直连 SSH 的二次验证、凭证签发、原生终端唤起和回退。 */
export const DirectSSHRuntime: React.FC<DirectSSHRuntimeProps> = ({
  // hm:if webssh
  webSSHEnabled,
  onWebSSHEnabledChange,
  // hm:end
  launchAction,
  willLaunchNativeTerminal,
  pendingRequests,
  onConsumeRequests,
  onActiveHostIdChange,
  dispatchRef,
}) => {
  const isMobileViewport = useIsMobile();
  const launchActionRef = useRef(launchAction);
  launchActionRef.current = launchAction;
  const [session, setSession] = useState<ActiveGrantSession | null>(null);
  const sessionRef = useRef<ActiveGrantSession | null>(null);
  sessionRef.current = session;
  const [stepUp, setStepUp] = useState<StepUpPromptState | null>(null);
  const [showAddrMenu, setShowAddrMenu] = useState(false);
  const issueSeqRef = useRef(0);
  const launchWatchCleanupRef = useRef<(() => void) | null>(null);
  const lastProcessedSeqRef = useRef(0);

  const stopLaunchWatch = useCallback(() => {
    if (launchWatchCleanupRef.current) {
      launchWatchCleanupRef.current();
      launchWatchCleanupRef.current = null;
    }
  }, []);

  useEffect(() => stopLaunchWatch, [stopLaunchWatch]);

  useEffect(() => {
    onActiveHostIdChange(session?.loading ? session.hostId : null);
  }, [session?.loading, session?.hostId, onActiveHostIdChange]);

  useEffect(() => {
    return () => {
      onActiveHostIdChange(null);
    };
  }, [onActiveHostIdChange]);

  // hm:if webssh
  const webSSHEnabledRef = useRef(webSSHEnabled);
  webSSHEnabledRef.current = webSSHEnabled;
  const { openWebSSHTab, workbench } = useWebSSH(webSSHEnabled, onWebSSHEnabledChange, setStepUp);

  const promoteActiveGrantToWebSSH = useCallback(
    (reasonText: string) => {
      const cur = sessionRef.current;
      if (!cur || !webSSHEnabledRef.current) return;
      const grant = cur.grant;
      const cand = cur.selectedCandidate;
      const reuseId = cur.grantStatus?.status === 'prepared' && grant?.grant_id && grant?.token ? grant.grant_id : undefined;
      const reuseToken = reuseId ? grant?.token : undefined;
      issueSeqRef.current++;
      stopLaunchWatch();
      setSession(null);
      setShowAddrMenu(false);
      openWebSSHTab({
        hostId: cur.hostId,
        hostName: cur.hostName,
        requirePasskey: cur.requirePasskey,
        preferredFamily:
          cand?.family === 'ipv6' ? 'ipv6' : cand?.family === 'ipv4' ? 'ipv4' : cur.preferredFamily,
        preferredIP: cand?.addr || cur.preferredIP,
        reuseGrantId: reuseId,
        reuseGrantToken: reuseToken,
        fallbackNotice: reasonText,
      });
    },
    [openWebSSHTab, stopLaunchWatch]
  );
  // hm:end

  const beginLaunchWatch = useCallback(
    (grantId: string, fallbackCmd: string, isManualClick = false) => {
      stopLaunchWatch();
      launchWatchCleanupRef.current = observeNativeTerminalLaunch(
        () => {
          launchWatchCleanupRef.current = null;
          setSession((prev) =>
            prev && prev.grant?.grant_id === grantId
              ? { ...prev, launched: true, launchState: 'launched', manualLaunchBlocked: false }
              : prev
          );
        },
        () => {
          launchWatchCleanupRef.current = null;
          void (async () => {
            // hm:if webssh
            if (webSSHEnabledRef.current) {
              const cur = sessionRef.current;
              if (cur && cur.grant?.grant_id === grantId && cur.grantStatus?.status === 'prepared') {
                try {
                  const latest = await apiFetch<DirectSSHGrantStatus>(
                    `/api/v1/ssh/grants/${encodeURIComponent(grantId)}`,
                    { cacheTtlMs: 0 }
                  );
                  if (latest?.status === 'consumed') {
                    setSession((prev) =>
                      prev && prev.grant?.grant_id === grantId
                        ? {
                            ...prev,
                            grant: prev.grant ? { ...prev.grant, token: '', username: '' } : null,
                            grantStatus: latest,
                            launched: true,
                            launchState: 'launched',
                            manualLaunchBlocked: false,
                          }
                        : prev
                    );
                    return;
                  }
                } catch {
                  // 查询抖动时仍尝试接管进入 WebSSH
                }
                if (sessionRef.current?.grant?.grant_id === grantId) {
                  promoteActiveGrantToWebSSH('未检测到系统终端响应，已自动打开内置 WebSSH');
                  return;
                }
              }
            }
            // hm:end

            let copiedFallback = false;
            if (fallbackCmd) {
              try {
                copiedFallback = await copyToClipboard(fallbackCmd);
              } catch {
                copiedFallback = false;
              }
            }
            if (isManualClick && copiedFallback) {
              notify.info('已自动复制 SSH 命令', '当前浏览器未响应 ssh://，请直接粘贴到系统终端运行');
            }
            setSession((prev) => {
              if (!prev || prev.grant?.grant_id !== grantId) return prev;
              if (prev.grantStatus?.status === 'consumed') {
                return { ...prev, launched: true, launchState: 'launched', manualLaunchBlocked: false };
              }
              return {
                ...prev,
                launched: false,
                launchState: 'unconfirmed',
                manualLaunchBlocked: isManualClick || prev.manualLaunchBlocked,
                copied: copiedFallback || prev.copied,
              };
            });
          })();
        },
        1600
      );
    },
    [
      stopLaunchWatch,
      // hm:if webssh
      promoteActiveGrantToWebSSH,
      // hm:end
    ]
  );

  // 清空并关闭浮层时一并抹除内存里的明文令牌
  const closeOverlay = useCallback(() => {
    issueSeqRef.current++;
    stopLaunchWatch();
    setSession(null);
    setShowAddrMenu(false);
  }, [stopLaunchWatch]);

  const startIssue = useCallback(
    (
      hostId: string,
      hostName: string,
      requirePasskey: boolean,
      stepupToken?: string,
      preferredFamily?: DirectSSHPreferredFamily | null,
      preferredIP?: string | null,
      forceCopy = false,
      preflight?: DirectSSHPreflight
    ) => {
      const action: DirectSSHLaunchAction = forceCopy ? 'copy' : preflight?.launchAction ?? launchActionRef.current;
      // hm:if webssh
      if (action === 'webssh') {
        stopLaunchWatch();
        setSession(null);
        setShowAddrMenu(false);
        openWebSSHTab({
          hostId,
          hostName,
          requirePasskey,
          preferredFamily,
          preferredIP,
          stepupToken,
        });
        return;
      }
      // hm:end

      const seq = ++issueSeqRef.current;
      stopLaunchWatch();
      const initialTpl = preflight ? preflight.templateId : detectDefaultSSHTemplate();
      const useNativeLaunch = action === 'native';
      setShowAddrMenu(false);

      const pickInitialCandidate = (g: DirectSSHGrantResponse): DirectSSHAddressCandidate => {
        const cands = getValidCandidates(g);
        return (
          selectPreferredCandidate(cands, preferredFamily, preferredIP) || {
            addr: g.addr,
            port: g.port,
            label: 'default',
          }
        );
      };

      let grantPromise: Promise<DirectSSHGrantResponse>;
      let syncClipboardPromise: Promise<boolean> | null = null;
      if (preflight) {
        grantPromise = preflight.grantPromise;
        syncClipboardPromise = preflight.syncClipboardPromise;
      } else {
        const grantReqBody: Record<string, string> = {};
        if (stepupToken) grantReqBody.stepup_token = stepupToken;
        if (preferredFamily) grantReqBody.preferred_family = preferredFamily;
        if (preferredIP) grantReqBody.preferred_ip = preferredIP;
        grantPromise = apiFetch<DirectSSHGrantResponse>(`/api/v1/hosts/${hostId}/ssh/grant`, {
          method: 'POST',
          body: JSON.stringify(grantReqBody),
        });

        // 桌面复制模式下使用 Safari 兼容的同步 ClipboardItem Promise 写入；移动端 Sheet / 原生终端模式不无故覆盖剪贴板
        const canSyncClipboardItem =
          !useNativeLaunch &&
          !stepupToken &&
          typeof navigator !== 'undefined' &&
          typeof navigator.clipboard?.write === 'function' &&
          typeof ClipboardItem !== 'undefined' &&
          typeof window !== 'undefined' &&
          window.isSecureContext;

        if (canSyncClipboardItem) {
          try {
            const blobPromise = grantPromise.then((g) => {
              const firstCand = pickInitialCandidate(g);
              const cmd = renderDirectSSHCommand(g, initialTpl, firstCand);
              return new Blob([cmd], { type: 'text/plain' });
            });
            syncClipboardPromise = navigator.clipboard
              .write([new ClipboardItem({ 'text/plain': blobPromise })])
              .then(() => true)
              .catch(() => false);
          } catch {
            syncClipboardPromise = null;
          }
        }
      }

      setSession({
        hostId,
        hostName,
        requirePasskey,
        preferredFamily,
        preferredIP,
        loading: true,
        grant: null,
        grantStatus: null,
        templateId: initialTpl,
        protocolMode: 'ssh',
        selectedCandidate: null,
        launchMode: useNativeLaunch ? 'native' : 'copy',
        launched: false,
        launchState: 'idle',
        manualLaunchBlocked: false,
        copied: false,
        copiedUri: false,
        revoking: false,
        revokeResult: null,
      });

      grantPromise
        .then(async (grant) => {
          if (seq !== issueSeqRef.current) return;
          const firstCand = pickInitialCandidate(grant);
          let cmd = '';
          let sshUri = '';
          try {
            cmd = renderDirectSSHCommand(grant, initialTpl, firstCand);
            if (useNativeLaunch) {
              sshUri = renderDirectSSHURI(grant, firstCand);
            }
          } catch {
            setSession((prev) =>
              prev
                ? { ...prev, loading: false, error: '生成 SSH 连接失败，请重试' }
                : null
            );
            return;
          }

          let finalMode: 'native' | 'copy' = useNativeLaunch ? 'native' : 'copy';
          const launchedOk = false;
          let launchState: ActiveGrantSession['launchState'] = 'idle';
          let copiedOk = false;

          if (useNativeLaunch) {
            const canAutoLaunch = isDesktopSafari() || hasActiveUserGesture();
            if (!canAutoLaunch) {
              // 跨洋签发或 Passkey 验证耗时超出浏览器临时用户手势窗口：引导同步点击「打开终端」避免静默被拦
              launchState = 'needs_gesture';
            } else {
              const dispatched = launchNativeSSHTerminal(sshUri);
              if (dispatched) {
                launchState = 'launching';
              // hm:if webssh
              } else if (webSSHEnabledRef.current) {
                setSession(null);
                openWebSSHTab({
                  hostId,
                  hostName: grant.host_name || hostName,
                  requirePasskey,
                  preferredFamily:
                    firstCand.family === 'ipv6' ? 'ipv6' : firstCand.family === 'ipv4' ? 'ipv4' : preferredFamily,
                  preferredIP: firstCand.addr || preferredIP,
                  reuseGrantId: grant.grant_id,
                  reuseGrantToken: grant.token,
                  fallbackNotice: '当前浏览器未能直接唤起系统终端，已自动打开内置 WebSSH',
                });
                return;
              // hm:end
              } else {
                finalMode = 'copy';
                copiedOk = await copyToClipboard(cmd);
              }
            }
          } else {
            if (syncClipboardPromise) {
              copiedOk = await syncClipboardPromise;
            }
            if (!copiedOk) {
              copiedOk = await copyToClipboard(cmd);
            }
          }
          if (seq !== issueSeqRef.current) return;

          setSession({
            hostId,
            hostName: grant.host_name || hostName,
            requirePasskey,
            preferredFamily,
            preferredIP,
            loading: false,
            grant,
            grantStatus: {
              grant_id: grant.grant_id,
              host_id: grant.host_id,
              host_name: grant.host_name,
              target_user: grant.target_user,
              mode: grant.mode,
              max_lease_sec: grant.lease_sec,
              status: 'prepared',
              created_at: new Date().toISOString(),
              expires_at: grant.expires_at,
            },
            templateId: initialTpl,
            protocolMode: 'ssh',
            selectedCandidate: firstCand,
            launchMode: finalMode,
            launched: launchedOk,
            launchState,
            manualLaunchBlocked: false,
            copied: copiedOk,
            copiedUri: false,
            revoking: false,
            revokeResult: null,
          });
          if (launchState === 'launching') {
            beginLaunchWatch(grant.grant_id, cmd, false);
          }
        })
        .catch((err: any) => {
          if (seq !== issueSeqRef.current) return;
          if (err?.code === 'ssh_passkey_stepup_required') {
            setSession(null);
            setStepUp({
              hostId,
              hostName,
              preferredFamily,
              preferredIP,
              purpose: forceCopy ? 'copy' : 'default',
              busy: false,
              error: '',
            });
            return;
          }
          setSession((prev) =>
            prev
              ? {
                  ...prev,
                  loading: false,
                  error: err?.message || '生成 SSH 连接失败',
                }
              : null
          );
        });
    },
    [
      stopLaunchWatch, beginLaunchWatch,
      // hm:if webssh
      openWebSSHTab,
      // hm:end
    ]
  );

  const executeRequest = useCallback(
    (req: DirectSSHTriggerRequest) => {
      if (req.seq <= lastProcessedSeqRef.current) return;
      lastProcessedSeqRef.current = req.seq;
      const { host, opts, preflight } = req;
      if (!host?.id) return;
      if (host.inbound?.ssh_require_passkey) {
        let purpose: StepUpPromptState['purpose'] = 'default';
        // hm:if webssh
        if (launchActionRef.current === 'webssh') purpose = 'webssh';
        // hm:end
        setStepUp({
          hostId: host.id,
          hostName: host.name || host.id,
          preferredFamily: opts?.preferredFamily,
          preferredIP: opts?.preferredIP,
          purpose,
          busy: false,
          error: '',
        });
        return;
      }
      startIssue(
        host.id,
        host.name || host.id,
        false,
        undefined,
        opts?.preferredFamily,
        opts?.preferredIP,
        false,
        preflight
      );
    },
    [startIssue]
  );

  useLayoutEffect(() => {
    dispatchRef.current = executeRequest;
    return () => {
      if (dispatchRef.current === executeRequest) {
        dispatchRef.current = null;
      }
    };
  }, [dispatchRef, executeRequest]);

  useEffect(() => {
    if (pendingRequests.length === 0) return;
    let maxSeq = 0;
    for (const req of pendingRequests) {
      if (req.seq > maxSeq) maxSeq = req.seq;
      executeRequest(req);
    }
    if (maxSeq > 0) {
      onConsumeRequests(maxSeq);
    }
  }, [pendingRequests, executeRequest, onConsumeRequests]);

  const handleStepUpVerify = async () => {
    if (!stepUp || stepUp.busy) return;
    setStepUp((prev) => (prev ? { ...prev, busy: true, error: '' } : null));
    try {
      const res = await performPasskeyStepUp({
        action: 'ssh_grant',
        host_id: stepUp.hostId,
        target_user: stepUp.targetUser,
      });
      const target = stepUp;
      setStepUp(null);
      // hm:if webssh
      if (target.purpose === 'webssh') {
        openWebSSHTab(
          {
            hostId: target.hostId,
            hostName: target.hostName,
            requirePasskey: true,
            targetUser: target.targetUser,
            preferredFamily: target.preferredFamily,
            preferredIP: target.preferredIP,
            stepupToken: res.stepup_token,
          },
          target.replaceTabId
        );
        return;
      }
      // hm:end
      startIssue(
        target.hostId,
        target.hostName,
        true,
        res.stepup_token,
        target.preferredFamily,
        target.preferredIP,
        target.purpose === 'copy'
      );
    } catch (ex: any) {
      setStepUp((prev) => (prev ? { ...prev, busy: false, error: ex?.message || 'Passkey 验证失败' } : null));
    }
  };

  // 活跃 Grant 元信息（每秒倒计时状态已下沉至 GrantCountdownRow 局部组件）
  const activeGrantId = session?.grant?.grant_id || '';
  const activeStatus = session?.grantStatus?.status || '';
  const activeExpiresAt = session?.grant?.expires_at || '';
  const isConnClosed =
    Boolean(session?.revokeResult) ||
    session?.grantStatus?.connection_status === 'closed' ||
    session?.grantStatus?.connection_status === 'revoked';

  // 本地倒计时归零自动切换为过期并立即抹除内存中的明文 token 与 username
  const handleGrantExpired = useCallback((grantId: string) => {
    setSession((prev) => {
      if (!prev || prev.grant?.grant_id !== grantId || prev.grantStatus?.status !== 'prepared') return prev;
      return {
        ...prev,
        grant: prev.grant ? { ...prev.grant, token: '', username: '' } : null,
        grantStatus: prev.grantStatus ? { ...prev.grantStatus, status: 'expired' } : null,
        copied: false,
      };
    });
  }, []);

  const grantPollTickRef = useRef<(() => void) | null>(null);

  // 轻量轮询 Grant 与连接状态：等待连接建立，并在连接建立后持续监测客户端是否断开
  useEffect(() => {
    const shouldPoll =
      Boolean(activeGrantId) &&
      (activeStatus === 'prepared' || (activeStatus === 'consumed' && !isConnClosed));
    if (!shouldPoll) return;
    let cancelled = false;
    let polling = false;
    const poll = async () => {
      if (polling || cancelled || (typeof document !== 'undefined' && document.hidden)) return;
      polling = true;
      try {
        const st = await apiFetch<DirectSSHGrantStatus>(`/api/v1/ssh/grants/${activeGrantId}`);
        if (cancelled || !st) return;
        if (st.status !== 'prepared') {
          stopLaunchWatch();
        }
        setSession((prev) => {
          if (!prev || prev.grant?.grant_id !== activeGrantId) return prev;
          if (st.status !== 'prepared') {
            // 已消费/过期/撤销：立刻清除内存中的明文 token 与 username
            return {
              ...prev,
              grant: prev.grant ? { ...prev.grant, token: '', username: '' } : null,
              grantStatus: st,
              launched: st.status === 'consumed' ? true : prev.launched,
              launchState: st.status === 'consumed' ? 'launched' : prev.launchState,
              copied: false,
            };
          }
          return { ...prev, grantStatus: st };
        });
      } catch {
        // 忽略单次轮询网络抖动
      } finally {
        polling = false;
      }
    };
    const intervalMs = activeStatus === 'prepared' ? 1800 : 2000;
    grantPollTickRef.current = () => {
      void poll();
    };
    const timer = window.setInterval(() => {
      void poll();
    }, intervalMs);
    return () => {
      cancelled = true;
      grantPollTickRef.current = null;
      window.clearInterval(timer);
    };
  }, [activeGrantId, activeStatus, isConnClosed, stopLaunchWatch]);

  useVisibilityRefresh(
    () => {
      grantPollTickRef.current?.();
    },
    activeStatus === 'prepared' ? 1500 : 1600,
    Boolean(activeGrantId && !isConnClosed && (activeStatus === 'prepared' || activeStatus === 'consumed')),
  );

  // SSH 连接断开后展示短暂提示并自动隐藏浮层
  useEffect(() => {
    if (!activeGrantId || activeStatus !== 'consumed' || !isConnClosed) return;
    const timer = setTimeout(() => {
      setSession((prev) => (prev?.grant?.grant_id === activeGrantId ? null : prev));
      setShowAddrMenu(false);
    }, 3500);
    return () => clearTimeout(timer);
  }, [activeGrantId, activeStatus, isConnClosed]);

  // 切换候选地址 / 协议模式：严格复用当前未消费 Grant 重渲染，绝不重复签发
  const renderedCommand = useMemo(() => {
    if (!session?.grant || session.grantStatus?.status !== 'prepared' || !session.grant.token) return '';
    try {
      return session.protocolMode === 'sftp'
        ? renderDirectSFTPCommand(session.grant, session.templateId, session.selectedCandidate)
        : renderDirectSSHCommand(session.grant, session.templateId, session.selectedCandidate);
    } catch {
      return '';
    }
  }, [session?.grant, session?.grantStatus?.status, session?.templateId, session?.protocolMode, session?.selectedCandidate]);

  const renderedSSHURI = useMemo(() => {
    if (!session?.grant || session.grantStatus?.status !== 'prepared' || !session.grant.token) return '';
    try {
      return session.protocolMode === 'sftp'
        ? renderDirectSFTPURI(session.grant, session.selectedCandidate)
        : renderDirectSSHURI(session.grant, session.selectedCandidate);
    } catch {
      return '';
    }
  }, [session?.grant, session?.grantStatus?.status, session?.protocolMode, session?.selectedCandidate]);

  const handleSwitchProtocolMode = async (nextMode: 'ssh' | 'sftp') => {
    if (!session?.grant || session.grantStatus?.status !== 'prepared' || !session.grant.token) return;
    if (session.protocolMode === nextMode) return;
    let nextCmd = '';
    try {
      nextCmd =
        nextMode === 'sftp'
          ? renderDirectSFTPCommand(session.grant, session.templateId, session.selectedCandidate)
          : renderDirectSSHCommand(session.grant, session.templateId, session.selectedCandidate);
    } catch {
      setSession((prev) => (prev ? { ...prev, error: `生成 ${nextMode.toUpperCase()} 命令失败，请重试` } : null));
      return;
    }
    let copiedOk = false;
    if (nextMode === 'sftp' || session.launchMode === 'copy') {
      copiedOk = await copyToClipboard(nextCmd);
    }
    setSession((prev) =>
      prev
        ? {
            ...prev,
            protocolMode: nextMode,
            copied: copiedOk,
            copiedUri: false,
            error: undefined,
          }
        : null
    );
  };

  const handleSwitchCandidate = async (cand: DirectSSHAddressCandidate) => {
    if (!session?.grant || session.grantStatus?.status !== 'prepared' || !session.grant.token) return;
    const isSftp = session.protocolMode === 'sftp';
    const renderCmd = (g: DirectSSHGrantResponse) =>
      isSftp ? renderDirectSFTPCommand(g, session.templateId, cand) : renderDirectSSHCommand(g, session.templateId, cand);
    const renderUri = (g: DirectSSHGrantResponse) =>
      isSftp ? renderDirectSFTPURI(g, cand) : renderDirectSSHURI(g, cand);

    if (session.launchMode === 'native' && !isSftp) {
      let nextUri = '';
      let nextCmd = '';
      try {
        nextUri = renderUri(session.grant);
        nextCmd = renderCmd(session.grant);
      } catch {
        setSession((prev) => (prev ? { ...prev, error: '生成 SSH 连接失败，请重试' } : null));
        return;
      }
      const dispatched = launchNativeSSHTerminal(nextUri);
      let fallbackCopied = false;
      if (!dispatched) {
        stopLaunchWatch();
        fallbackCopied = await copyToClipboard(nextCmd);
      }
      const nextGrantId = session.grant.grant_id;
      setShowAddrMenu(false);
      setSession((prev) =>
        prev
          ? {
              ...prev,
              selectedCandidate: cand,
              launchMode: dispatched ? 'native' : 'copy',
              launched: false,
              launchState: dispatched ? 'launching' : 'idle',
              manualLaunchBlocked: false,
              copied: dispatched ? false : fallbackCopied,
              error: undefined,
            }
          : null
      );
      if (dispatched) {
        beginLaunchWatch(nextGrantId, nextCmd, true);
      }
      return;
    }

    let nextCmd = '';
    try {
      nextCmd = renderCmd(session.grant);
    } catch {
      setSession((prev) => (prev ? { ...prev, error: `生成 ${isSftp ? 'SFTP' : 'SSH'} 命令失败，请重试` } : null));
      return;
    }
    const ok = await copyToClipboard(nextCmd);
    setShowAddrMenu(false);
    setSession((prev) =>
      prev ? { ...prev, selectedCandidate: cand, copied: ok, error: undefined } : null
    );
  };

  const handleManualCopy = async () => {
    if (!renderedCommand) return;
    const ok = await copyToClipboard(renderedCommand);
    if (ok) {
      notify.success(session?.protocolMode === 'sftp' ? '已复制 SFTP 命令' : '已复制 SSH 命令');
    } else {
      notify.error('复制失败', '请检查浏览器剪贴板权限');
    }
    setSession((prev) => (prev ? { ...prev, copied: ok, copiedUri: ok ? false : prev.copiedUri } : null));
  };

  const handleCopyURI = async () => {
    if (!renderedSSHURI) return;
    const ok = await copyToClipboard(renderedSSHURI);
    if (ok) {
      notify.success(`已复制 ${session?.protocolMode || 'ssh'}:// 链接`);
    } else {
      notify.error('复制失败', '请检查浏览器剪贴板权限');
    }
    setSession((prev) => (prev ? { ...prev, copiedUri: ok, copied: ok ? false : prev.copied } : null));
  };

  const handleRetrySession = () => {
    if (!session) return;
    const forceCopy = session.launchMode === 'copy';
    if (session.requirePasskey) {
      setStepUp({
        hostId: session.hostId,
        hostName: session.hostName,
        preferredFamily: session.preferredFamily,
        preferredIP: session.preferredIP,
        purpose: forceCopy ? 'copy' : 'default',
        busy: false,
        error: '',
      });
      return;
    }
    startIssue(
      session.hostId,
      session.hostName,
      false,
      undefined,
      session.preferredFamily,
      session.preferredIP,
      forceCopy
    );
  };

  const handleRevokeConsumed = async () => {
    const connId = session?.grantStatus?.connection_id;
    if (!connId || session.revoking) return;
    setSession((prev) => (prev ? { ...prev, revoking: true, revokeError: undefined } : null));
    try {
      const res = await apiFetch<DirectSSHRevokeStatus>(`/api/v1/ssh/connections/${connId}/revoke`, {
        method: 'POST',
        body: JSON.stringify({ reason: 'admin_quick_revoke' }),
      });
      setSession((prev) => (prev ? { ...prev, revoking: false, revokeResult: res } : null));
    } catch (ex: any) {
      setSession((prev) =>
        prev ? { ...prev, revoking: false, revokeError: ex?.message || '撤销连接失败' } : null
      );
    }
  };

  const candidates = useMemo(() => (session?.grant ? getValidCandidates(session.grant) : []), [session?.grant]);
  const formatAddrPort = (addr: string, port: number, family?: string) =>
    family === 'ipv6' || addr.includes(':') ? `[${addr}]:${port}` : `${addr}:${port}`;
  const currentAddrText = session?.selectedCandidate
    ? formatAddrPort(session.selectedCandidate.addr, session.selectedCandidate.port, session.selectedCandidate.family)
    : session?.grant
      ? formatAddrPort(session.grant.addr, session.grant.port)
      : '';
  // hm:if webssh
  const handleFallbackToCommand = useCallback(
    (tab: WebSSHTabRecord) => {
      if (tab.requirePasskey) {
        setStepUp({
          hostId: tab.hostId,
          hostName: tab.hostName,
          targetUser: tab.targetUser || tab.session?.target_user,
          preferredFamily: tab.preferredFamily,
          preferredIP: tab.preferredIP,
          purpose: 'copy',
          busy: false,
          error: '',
        });
        return;
      }
      startIssue(tab.hostId, tab.hostName, false, undefined, tab.preferredFamily, tab.preferredIP, true);
    },
    [startIssue]
  );
  // hm:end

  const showToastOverlay = Boolean(session);
  const targetUser = session?.grant?.target_user || session?.grantStatus?.target_user || '';

  return (
    <>
      {/* Passkey Step-Up 独立二次验证弹窗（移动端底部 Sheet，桌面端居中模态框） */}
      <Sheet
        open={Boolean(stepUp)}
        onClose={() => !stepUp?.busy && setStepUp(null)}
        dismissible={!stepUp?.busy}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-sm"
        title={
          <span className="inline-flex items-center gap-2">
            <span className="flex size-7 items-center justify-center rounded-[9px] bg-hm-accent/12 text-hm-accent shrink-0">
              <Fingerprint className="w-4 h-4" />
            </span>
            <span>Passkey 二次验证</span>
          </span>
        }
        footer={
          stepUp ? (
            <div className="flex flex-col-reverse sm:flex-row sm:justify-end gap-2">
              <GlassButton
                size={isMobileViewport ? 'lg' : 'sm'}
                disabled={stepUp.busy}
                onClick={() => setStepUp(null)}
                className="w-full sm:w-auto"
              >
                取消
              </GlassButton>
              <GlassButton
                size={isMobileViewport ? 'lg' : 'sm'}
                material="tinted"
                disabled={stepUp.busy}
                onClick={handleStepUpVerify}
                iconPosition="start"
                icon={<Fingerprint />}
                className="w-full sm:w-auto hm-primary"
              >
                {stepUp.busy ? '验证中...' : '验证并继续'}
              </GlassButton>
            </div>
          ) : undefined
        }
      >
        {stepUp && (
          <div className="space-y-3 text-xs">
            <div className="hm-card-subtle p-3.5 space-y-1">
              <div className="text-[var(--hm-muted)]">
                目标节点：<b className="text-[var(--hm-text)]">{stepUp.hostName}</b>
              </div>
              <div className="text-[11px] text-[var(--hm-muted)] leading-relaxed">
                {
                  // hm:if webssh
                  stepUp.purpose === 'webssh' || (stepUp.purpose === 'default' && launchAction === 'webssh')
                    ? '该节点已开启 Passkey 保护，验证后将直接打开内置 WebSSH 终端。'
                    :
                  // hm:end
                  stepUp.purpose === 'copy' || !willLaunchNativeTerminal
                    ? '该节点已开启 Passkey 保护，验证后将生成并复制 SSH 命令。'
                    : '该节点已开启 Passkey 保护，验证后将直接唤起系统终端。'
                }
              </div>
            </div>
            {stepUp.error && (
              <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error">
                {stepUp.error}
              </div>
            )}
          </div>
        )}
      </Sheet>

      {/* 活跃 SSH 会话 / 桌面右下角轻巧非阻塞浮窗（移动端全宽 Toast，避开底部 Tab 与 Safari 悬浮栏） */}
      {showToastOverlay && session && (
        <div
          className="hm-floating-dock fixed bottom-[calc(var(--hm-bottom-inset)+12px)] left-3 right-3 z-40 w-auto max-w-none md:bottom-4 md:right-4 md:left-auto md:w-[calc(100vw-2rem)] md:max-w-[320px] rounded-[20px] overflow-hidden text-xs hm-anim-dialog"
          role="dialog"
          aria-label="SSH 连接"
        >
          {/* 顶栏 */}
          <div className="px-3.5 py-2.5 border-b border-[var(--hm-border)] flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <Terminal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
              <span className="font-semibold truncate text-[var(--hm-text)]">{session.hostName}</span>
              {targetUser && (
                <StatusPill tone="neutral" className="font-mono text-[10px] px-2 py-0">
                  {targetUser}
                </StatusPill>
              )}
            </div>
            <button
              type="button"
              onClick={closeOverlay}
              title="关闭"
              aria-label="关闭 SSH 浮窗"
              className="hm-pill-btn size-6 !p-0 mobile:min-w-[34px] mobile:min-h-[34px] shrink-0"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>

          <div className="px-3.5 py-3 space-y-2.5">
            {session.loading ? (
              <div className="py-2 flex items-center justify-center gap-2 text-[var(--hm-muted)]">
                <RefreshCw className="w-3.5 h-3.5 animate-spin text-hm-accent" />
                <span>正在准备 SSH...</span>
              </div>
            ) : session.error ? (
              <div className="space-y-2">
                <div className="p-2.5 rounded-[12px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error flex items-start gap-2">
                  <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
                  <span className="break-words">{session.error}</span>
                </div>
                <div className="flex justify-end">
                  <button
                    type="button"
                    onClick={handleRetrySession}
                    className="hm-pill-btn h-7 mobile:h-9 px-3 text-[11px]"
                  >
                    <RefreshCw className="w-3 h-3" /> 重试
                  </button>
                </div>
              </div>
            ) : session.grantStatus?.status === 'consumed' ? (
              /* SSH 连接已建立 / 已断开 */
              <div className="space-y-2">
                {isConnClosed ? (
                  <div className="p-2.5 hm-card-subtle text-[var(--hm-text)] flex items-center gap-2">
                    <CheckCircle2 className="w-4 h-4 text-hm-ok shrink-0" />
                    <span className="font-medium">
                      {session.revokeResult?.offline
                        ? 'SSH 连接已撤销（节点重连后生效）'
                        : 'SSH 连接已断开'}
                    </span>
                  </div>
                ) : (
                  <div className="p-2.5 rounded-[14px] bg-hm-positive/12 border border-hm-positive/28 flex items-center justify-between gap-2.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex items-center gap-1.5 font-semibold text-hm-ok">
                        <CheckCircle2 className="w-3.5 h-3.5 shrink-0" />
                        <span>SSH 连接已建立</span>
                      </div>
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] text-[var(--hm-text-secondary)] font-mono">
                        <span className="truncate">IP: {session.grantStatus.remote_ip || '未知'}</span>
                        <span className="text-[var(--hm-muted)]">{fmtClockTime(session.grantStatus.consumed_at)}</span>
                      </div>
                    </div>
                    {session.grantStatus.connection_id && (
                      <button
                        type="button"
                        disabled={session.revoking}
                        onClick={handleRevokeConsumed}
                        className="hm-pill-btn h-7 mobile:min-h-[36px] px-2.5 !bg-hm-negative/14 !border-hm-negative/35 !text-hm-error hover:!bg-hm-negative/22 text-[11px] font-semibold shrink-0"
                      >
                        <Power className="w-3 h-3 shrink-0" />
                        <span>{session.revoking ? '断开中...' : '断开连接'}</span>
                      </button>
                    )}
                  </div>
                )}
                {!isConnClosed && session.revokeError && (
                  <div className="text-[11px] text-hm-error">{session.revokeError}</div>
                )}
              </div>
            ) : session.grantStatus?.status === 'expired' || session.grantStatus?.status === 'revoked' ? (
              <div className="p-2.5 hm-card-subtle text-[var(--hm-text-secondary)] flex items-center justify-between gap-2">
                <span className="flex items-center gap-1.5">
                  <Clock className="w-3.5 h-3.5 text-[var(--hm-muted)]" />
                  {session.grantStatus.status === 'revoked' ? 'SSH 连接已撤销' : 'SSH 命令已过期'}
                </span>
                <button
                  type="button"
                  onClick={handleRetrySession}
                  className="hm-pill-btn h-7 mobile:h-9 px-3 hm-primary font-semibold text-[11px] shrink-0"
                >
                  <RefreshCw className="w-3 h-3 shrink-0" /> 重新获取
                </button>
              </div>
            ) : (
              /* 未消费状态：SSH / SFTP 模式切换 + 原生唤起/复制反馈 + 倒计时 + 快捷兜底 + 候选地址切换 */
              <div className="space-y-2.5">
                <SegmentedControl
                  value={session.protocolMode}
                  onChange={(v) => void handleSwitchProtocolMode(v as 'ssh' | 'sftp')}
                  fill
                  size="xs"
                  aria-label="切换 SSH 或 SFTP 协议"
                  options={[
                    { value: 'ssh', label: 'SSH 终端', icon: <Terminal className="w-3 h-3" /> },
                    { value: 'sftp', label: 'SFTP 传文件', icon: <FolderUp className="w-3 h-3" /> },
                  ]}
                />

                <GrantCountdownRow
                  grantId={activeGrantId}
                  active={activeStatus === 'prepared'}
                  expiresAt={activeExpiresAt}
                  protocolMode={session.protocolMode}
                  onExpired={handleGrantExpired}
                  statusContent={
                    session.protocolMode === 'sftp' ? (
                      session.copied ? (
                        <span className="inline-flex items-center gap-1.5 font-medium text-hm-ok">
                          <Check className="w-3.5 h-3.5 shrink-0" />
                          已复制 SFTP 命令
                        </span>
                      ) : (
                        <button
                          type="button"
                          onClick={handleManualCopy}
                          className="inline-flex items-center gap-1.5 font-medium text-hm-ok hover:underline"
                        >
                          <Copy className="w-3.5 h-3.5 shrink-0" />
                          点击复制 SFTP 命令
                        </button>
                      )
                    ) : session.launchMode === 'native' ? (
                      session.launchState === 'launching' ? (
                        <span className="inline-flex items-center gap-1.5 font-medium text-hm-accent">
                          <RefreshCw className="w-3.5 h-3.5 animate-spin shrink-0" />
                          正在唤起系统终端…
                        </span>
                      ) : session.launchState === 'launched' ? (
                        <span className="inline-flex items-center gap-1.5 font-medium text-hm-ok">
                          <ExternalLink className="w-3.5 h-3.5 shrink-0" />
                          已唤起系统终端
                        </span>
                      ) : session.launchState === 'needs_gesture' ? (
                        <span className="inline-flex items-center gap-1.5 font-medium text-hm-accent">
                          <ExternalLink className="w-3.5 h-3.5 shrink-0" />
                          已就绪，请点击打开终端
                        </span>
                      ) : session.copied ? (
                        <span className="inline-flex items-center gap-1.5 font-medium text-hm-ok">
                          <Check className="w-3.5 h-3.5 shrink-0" />
                          {session.launchState === 'unconfirmed' ? '未自动唤起，已复制命令' : '已复制命令'}
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1.5 font-medium text-hm-warn">
                          <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
                          {session.manualLaunchBlocked ? '当前浏览器拦截了 ssh://' : '未检测到终端响应'}
                        </span>
                      )
                    ) : session.copied ? (
                      <span className="inline-flex items-center gap-1.5 font-medium text-hm-ok">
                        <Check className="w-3.5 h-3.5 shrink-0" />
                        已复制
                      </span>
                    ) : (
                      <button
                        type="button"
                        onClick={handleManualCopy}
                        className="inline-flex items-center gap-1.5 font-medium text-hm-accent hover:underline"
                      >
                        <Copy className="w-3.5 h-3.5 shrink-0" />
                        点击复制命令
                      </button>
                    )
                  }
                  copyAction={
                    (session.protocolMode === 'sftp' || session.launchMode === 'copy') && session.copied ? (
                      <button
                        type="button"
                        onClick={handleManualCopy}
                        title="重新复制"
                        aria-label="重新复制"
                        className="hm-pill-btn size-6 !p-0"
                      >
                        <Copy className="w-3 h-3" />
                      </button>
                    ) : undefined
                  }
                />

                {/* SFTP 模式下提供快捷复制 sftp:// 链接与 sftp 命令 */}
                {session.protocolMode === 'sftp' && (
                  <div className="grid grid-cols-2 gap-1.5">
                    <button
                      type="button"
                      onClick={handleManualCopy}
                      className="hm-pill-btn h-7 px-2.5 !bg-hm-positive/14 !border-hm-positive/30 !text-hm-ok hover:!bg-hm-positive/22 text-[11px]"
                    >
                      {session.copied ? (
                        <>
                          <Check className="w-3 h-3 shrink-0" />
                          <span>已复制命令</span>
                        </>
                      ) : (
                        <>
                          <Copy className="w-3 h-3 shrink-0" />
                          <span>复制 sftp 命令</span>
                        </>
                      )}
                    </button>
                    <button
                      type="button"
                      onClick={handleCopyURI}
                      disabled={!renderedSSHURI}
                      className="hm-pill-btn h-7 px-2.5 text-[11px]"
                    >
                      {session.copiedUri ? (
                        <>
                          <Check className="w-3 h-3 text-hm-ok shrink-0" />
                          <span className="text-hm-ok">已复制链接</span>
                        </>
                      ) : (
                        <>
                          <Link2 className="w-3 h-3 text-[var(--hm-muted)] shrink-0" />
                          <span>复制 sftp://</span>
                        </>
                      )}
                    </button>
                  </div>
                )}

                {/* 原生唤起模式（SSH）：提供同步手势「打开终端」直链（不带 rel=noreferrer 防止外部协议被拦截）与「复制命令」一键兜底 */}
                {session.protocolMode === 'ssh' && session.launchMode === 'native' && (
                  <div className="space-y-1.5">
                    {session.launchState === 'unconfirmed' && (
                      <p className="text-[10.5px] leading-snug text-[var(--hm-muted)]">
                        {session.manualLaunchBlocked
                          ? '内置浏览器或当前窗口阻止了 ssh:// 协议，请粘贴命令到终端或在系统浏览器打开。'
                          : session.copied
                            ? '可直接 Cmd+V 粘贴到系统终端，或点下方「打开终端」重试。'
                            : '请点击下方「打开终端」手动唤起，或复制命令粘贴到终端。'}
                      </p>
                    )}
                    <div className="grid grid-cols-2 gap-1.5">
                      {renderedSSHURI ? (
                        <a
                          href={renderedSSHURI}
                          target="_self"
                          onClick={() => {
                            if (!session.grant?.grant_id) return;
                            const gid = session.grant.grant_id;
                            const fallback = renderedCommand;
                            setSession((prev) =>
                              prev && prev.grant?.grant_id === gid
                                ? { ...prev, launchState: 'launching' }
                                : prev
                            );
                            beginLaunchWatch(gid, fallback, true);
                          }}
                          className={`hm-pill-btn h-7 px-2.5 text-[11px] ${
                            session.launchState === 'needs_gesture' ||
                            (session.launchState === 'unconfirmed' && !session.manualLaunchBlocked)
                              ? 'hm-primary font-semibold'
                              : 'hm-pill-btn-active'
                          }`}
                        >
                          <ExternalLink className="w-3 h-3 shrink-0" />
                          <span>{session.launchState === 'unconfirmed' ? '重试打开终端' : '打开终端'}</span>
                        </a>
                      ) : (
                        <span className="hm-pill-btn h-7 px-2.5 opacity-45 cursor-not-allowed text-[11px]">
                          <ExternalLink className="w-3 h-3 shrink-0" />
                          <span>打开终端</span>
                        </span>
                      )}
                      <button
                        type="button"
                        onClick={handleManualCopy}
                        className={`hm-pill-btn h-7 px-2.5 text-[11px] ${
                          session.manualLaunchBlocked && !session.copied
                            ? 'hm-primary font-semibold'
                            : ''
                        }`}
                      >
                        {session.copied ? (
                          <>
                            <Check className="w-3 h-3 text-hm-ok shrink-0" />
                            <span className="text-hm-ok">已复制</span>
                          </>
                        ) : (
                          <>
                            <Copy className="w-3 h-3 text-[var(--hm-muted)] shrink-0" />
                            <span>复制命令</span>
                          </>
                        )}
                      </button>
                    </div>
                    {/* hm:if webssh */}
                    {webSSHEnabled && (
                      <button
                        type="button"
                        onClick={() => promoteActiveGrantToWebSSH('已从原生终端切换至内置 WebSSH')}
                        className="hm-pill-btn w-full h-7 px-2.5 text-[11px] !text-hm-accent"
                      >
                        <Monitor className="w-3 h-3 shrink-0" />
                        <span>改用内置 WebSSH（含 SFTP）</span>
                      </button>
                    )}
                    {/* hm:end */}
                  </div>
                )}

                {/* 当前连接地址：默认仅展示直连地址，多候选时点击展开切换 */}
                {candidates.length > 1 ? (
                  <div className="space-y-1.5">
                    <button
                      type="button"
                      onClick={() => setShowAddrMenu((v) => !v)}
                      title="点击切换连接地址"
                      className="w-full flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-[10px] hm-card-subtle hover:border-hm-accent/40 text-[11px] font-mono text-[var(--hm-text-secondary)] transition"
                    >
                      <span className="truncate">{currentAddrText}</span>
                      <ChevronDown
                        className={`w-3.5 h-3.5 text-[var(--hm-muted)] shrink-0 transition-transform ${
                          showAddrMenu ? 'rotate-180' : ''
                        }`}
                      />
                    </button>
                    {showAddrMenu && (
                      <div className="rounded-[12px] border border-[var(--hm-border)] bg-[var(--hm-surface-elevated)] divide-y divide-[var(--hm-border)] overflow-hidden">
                        {candidates.map((cand) => {
                          const active =
                            session.selectedCandidate?.addr === cand.addr &&
                            session.selectedCandidate?.port === cand.port;
                          return (
                            <button
                              key={`${cand.addr}:${cand.port}`}
                              type="button"
                              onClick={() => handleSwitchCandidate(cand)}
                              className={`w-full px-2.5 py-1.5 flex items-center justify-between gap-2 text-left transition ${
                                active
                                  ? 'bg-hm-accent/14 text-hm-accent font-semibold'
                                  : 'text-[var(--hm-text-secondary)] hover:bg-[var(--hm-surface-2)]'
                              }`}
                            >
                              <span className="font-mono text-[11px] truncate">
                                {formatAddrPort(cand.addr, cand.port, cand.family)}
                              </span>
                              <span className="text-[10px] text-[var(--hm-muted)] shrink-0">
                                {formatCandidateLabel(cand.label, cand.family)}
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    )}
                  </div>
                ) : (
                  <div className="text-[11px] font-mono text-[var(--hm-muted)] truncate" title={currentAddrText}>
                    {currentAddrText}
                  </div>
                )}
              </div>
            )}
          </div>
        </div>
      )}

      {/* hm:if webssh */}
      {workbench(handleFallbackToCommand)}
      {/* hm:end */}
    </>
  );
};

export default DirectSSHRuntime;
