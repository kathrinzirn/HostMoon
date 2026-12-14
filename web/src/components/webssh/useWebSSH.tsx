import { Suspense, useCallback, useEffect, useRef, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { apiFetch } from '../../api';
import { type DirectSSHAddressCandidate, type DirectSSHPreferredFamily, saveWebSSHEnabledPref } from '../../utils/directSsh';
import { lazyWithRetry } from '../ErrorBoundary';
import type { StepUpPromptState } from '../DirectSSHRuntime';
import { notify } from '../ui/GlassSurface';
import type { WebSSHOpenTarget, WebSSHSessionInfo, WebSSHTabRecord } from './types';

const LazyWebSSHWorkbench = lazyWithRetry(() =>
  import('../WebSSHWorkbench').then((m) => ({ default: m.WebSSHWorkbench }))
);

function estimateInitialTerminalSize(): { cols: number; rows: number } {
  if (typeof window === 'undefined') return { cols: 100, rows: 32 };
  const w = window.visualViewport?.width ?? window.innerWidth ?? 1024;
  const h = window.visualViewport?.height ?? window.innerHeight ?? 768;
  const mobile = w < 1024;
  const charW = mobile ? 7.8 : 8.5;
  const lineH = mobile ? 16.5 : 17.6;
  const chromeH = mobile ? 102 : 58;
  const cols = Math.min(220, Math.max(36, Math.floor((w - 20) / charW)));
  const rows = Math.min(80, Math.max(12, Math.floor((h - chromeH) / lineH)));
  return { cols, rows };
}

export function useWebSSH(
  webSSHEnabled: boolean,
  onWebSSHEnabledChange: (enabled: boolean) => void,
  setStepUp: (prompt: StepUpPromptState) => void,
) {
  const [webTabs, setWebTabs] = useState<WebSSHTabRecord[]>([]);
  const [activeWebTabId, setActiveWebTabId] = useState<string | null>(null);
  const [webMinimized, setWebMinimized] = useState(false);
  const webOpenSeqRef = useRef<Map<string, number>>(new Map());

  const updateWebTab = useCallback((tabId: string, patch: Partial<WebSSHTabRecord>) => {
    setWebTabs((prev) => prev.map((t) => (t.tabId === tabId ? { ...t, ...patch } : t)));
  }, []);

  const closeRemoteWebSession = useCallback((sessionId?: string | null) => {
    if (!sessionId) return;
    void apiFetch(`/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/close`, {
      method: 'POST',
      body: JSON.stringify({}),
    }).catch(() => {
      // 会话已结束或网络离线时静默忽略
    });
  }, []);

  const openWebSSHTab = useCallback(
    (target: WebSSHOpenTarget, replaceTabId?: string) => {
      const tabId = replaceTabId || `wtab_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`;
      const openSeq = (webOpenSeqRef.current.get(tabId) || 0) + 1;
      webOpenSeqRef.current.set(tabId, openSeq);

      setWebMinimized(false);
      setActiveWebTabId(tabId);
      setWebTabs((prev) => {
        const idx = prev.findIndex((t) => t.tabId === tabId);
        const nextRec: WebSSHTabRecord = {
          tabId,
          hostId: target.hostId,
          hostName: target.hostName,
          requirePasskey: Boolean(target.requirePasskey),
          preferredFamily: target.preferredFamily,
          preferredIP: target.preferredIP,
          targetUser: target.targetUser,
          session: null,
          status: 'connecting',
          error: undefined,
          exitCode: null,
          closeReason: undefined,
          rttMs: null,
          transportKind: undefined,
          candidateKind: undefined,
          remotePeerAddr: undefined,
          remotePeerProtocol: undefined,
          wsRttMs: null,
          upstreamRttMs: null,
          transportNote: undefined,
          sftpActivated: idx >= 0 ? prev[idx].sftpActivated : false,
        };
        if (idx >= 0) {
          const copy = [...prev];
          copy[idx] = nextRec;
          return copy;
        }
        return [...prev, nextRec];
      });

      const { cols, rows } = estimateInitialTerminalSize();
      const body: Record<string, any> = {
        host_id: target.hostId,
        term: 'xterm-256color',
        cols,
        rows,
        transport: target.preferredTransport || 'auto',
      };
      if (target.targetUser) body.target_user = target.targetUser;
      if (target.preferredFamily) body.preferred_family = target.preferredFamily;
      if (target.preferredIP) body.preferred_ip = target.preferredIP;
      if (target.stepupToken) body.stepup_token = target.stepupToken;
      if (target.reuseGrantId && target.reuseGrantToken) {
        body.reuse_grant_id = target.reuseGrantId;
        body.reuse_grant_token = target.reuseGrantToken;
      }

      apiFetch<WebSSHSessionInfo>('/api/v1/ssh/web/sessions', {
        method: 'POST',
        body: JSON.stringify(body),
      })
        .then((info) => {
          if (webOpenSeqRef.current.get(tabId) !== openSeq) {
            closeRemoteWebSession(info?.session_id);
            return;
          }
          setWebTabs((prev) =>
            prev.map((t) =>
              t.tabId === tabId
                ? {
                    ...t,
                    hostName: info.host_name || t.hostName,
                    session: info,
                    transportKind: info.transport_mode,
                    status: 'connecting',
                    error: undefined,
                    exitCode: null,
                    closeReason: undefined,
                  }
                : t
            )
          );
          if (target.fallbackNotice) {
            notify.info('已切换至 WebSSH', target.fallbackNotice);
          }
        })
        .catch((err: any) => {
          if (webOpenSeqRef.current.get(tabId) !== openSeq) return;
          if (err?.code === 'ssh_passkey_stepup_required') {
            if (!replaceTabId) {
              setWebTabs((prev) => {
                const next = prev.filter((t) => t.tabId !== tabId);
                setActiveWebTabId((cur) => (cur === tabId ? next[next.length - 1]?.tabId ?? null : cur));
                return next;
              });
            } else {
              updateWebTab(tabId, { status: 'closed', error: undefined, closeReason: '需要 Passkey 验证后重连' });
            }
            setStepUp({
              hostId: target.hostId,
              hostName: target.hostName,
              targetUser: target.targetUser,
              preferredFamily: target.preferredFamily,
              preferredIP: target.preferredIP,
              purpose: 'webssh',
              replaceTabId,
              busy: false,
              error: '',
            });
            return;
          }
          if (err?.code === 'web_ssh_disabled') {
            onWebSSHEnabledChange(false);
            saveWebSSHEnabledPref(false);
            setWebTabs([]);
            setActiveWebTabId(null);
            notify.info('内置 WebSSH 已关闭', '请在系统设置的 SSH 页面重新开启后再使用');
            return;
          }
          updateWebTab(tabId, {
            status: 'error',
            error: err?.message || '建立 WebSSH 连接失败',
          });
        });
    },
    [closeRemoteWebSession, onWebSSHEnabledChange, setStepUp, updateWebTab]
  );

  const closeWebSSHTab = useCallback(
    (tabId: string) => {
      webOpenSeqRef.current.delete(tabId);
      setWebTabs((prev) => {
        const target = prev.find((t) => t.tabId === tabId);
        if (target?.session?.session_id) {
          closeRemoteWebSession(target.session.session_id);
        }
        const next = prev.filter((t) => t.tabId !== tabId);
        setActiveWebTabId((cur) => {
          if (cur !== tabId) return cur;
          const idx = prev.findIndex((t) => t.tabId === tabId);
          return next[Math.min(idx, next.length - 1)]?.tabId ?? null;
        });
        if (next.length === 0) {
          setWebMinimized(false);
        }
        return next;
      });
    },
    [closeRemoteWebSession]
  );

  const closeAllWebSSHTabs = useCallback(() => {
    webOpenSeqRef.current.clear();
    setWebTabs((prev) => {
      for (const tab of prev) {
        if (tab.session?.session_id) {
          closeRemoteWebSession(tab.session.session_id);
        }
      }
      return [];
    });
    setActiveWebTabId(null);
    setWebMinimized(false);
  }, [closeRemoteWebSession]);

  useEffect(() => {
    if (!webSSHEnabled) {
      closeAllWebSSHTabs();
    }
  }, [webSSHEnabled, closeAllWebSSHTabs]);

  const reconnectWebSSHTab = useCallback(
    (tab: WebSSHTabRecord, candidate?: DirectSSHAddressCandidate) => {
      if (tab.session?.session_id) {
        closeRemoteWebSession(tab.session.session_id);
      }
      const nextFamily: DirectSSHPreferredFamily | null | undefined =
        candidate?.family === 'ipv6'
          ? 'ipv6'
          : candidate?.family === 'ipv4'
            ? 'ipv4'
            : tab.preferredFamily;
      const nextIP = candidate ? candidate.addr : tab.preferredIP;
      if (tab.requirePasskey) {
        setStepUp({
          hostId: tab.hostId,
          hostName: tab.hostName,
          targetUser: tab.targetUser || tab.session?.target_user,
          preferredFamily: nextFamily,
          preferredIP: nextIP,
          purpose: 'webssh',
          replaceTabId: tab.tabId,
          busy: false,
          error: '',
        });
        return;
      }
      openWebSSHTab(
        {
          hostId: tab.hostId,
          hostName: tab.hostName,
          requirePasskey: tab.requirePasskey,
          targetUser: tab.targetUser || tab.session?.target_user,
          preferredFamily: nextFamily,
          preferredIP: nextIP,
        },
        tab.tabId
      );
    },
    [closeRemoteWebSession, openWebSSHTab, setStepUp]
  );

  const duplicateWebSSHTab = useCallback(
    (tab: WebSSHTabRecord) => {
      if (tab.requirePasskey) {
        setStepUp({
          hostId: tab.hostId,
          hostName: tab.hostName,
          targetUser: tab.targetUser || tab.session?.target_user,
          preferredFamily: tab.preferredFamily,
          preferredIP: tab.preferredIP,
          purpose: 'webssh',
          busy: false,
          error: '',
        });
        return;
      }
      openWebSSHTab({
        hostId: tab.hostId,
        hostName: tab.hostName,
        requirePasskey: tab.requirePasskey,
        targetUser: tab.targetUser || tab.session?.target_user,
        preferredFamily: tab.preferredFamily,
        preferredIP: tab.preferredIP,
      });
    },
    [openWebSSHTab, setStepUp]
  );

  const workbench = (handleFallbackToCommand: (tab: WebSSHTabRecord) => void) =>
    webTabs.length > 0 ? (
      <Suspense
        fallback={
          !webMinimized ? (
            <div className="fixed inset-0 z-[68] bg-[#090d14] text-zinc-100 flex items-center justify-center gap-3 text-sm">
              <RefreshCw className="w-4 h-4 animate-spin text-hm-accent" />
              <span>正在加载 WebSSH 工作台…</span>
            </div>
          ) : null
        }
      >
        <LazyWebSSHWorkbench
          tabs={webTabs}
          activeTabId={activeWebTabId}
          minimized={webMinimized}
          onSelectTab={setActiveWebTabId}
          onCloseTab={closeWebSSHTab}
          onDuplicateTab={duplicateWebSSHTab}
          onReconnectTab={reconnectWebSSHTab}
          onUpdateTab={updateWebTab}
          onSetMinimized={setWebMinimized}
          onCloseAll={closeAllWebSSHTabs}
          onFallbackToCommand={handleFallbackToCommand}
        />
      </Suspense>
    ) : null;

  return { openWebSSHTab, workbench };
}
