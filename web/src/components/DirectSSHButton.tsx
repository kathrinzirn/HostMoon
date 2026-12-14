import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Lock, RefreshCw, Terminal } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import { apiFetch } from '../api';
import { lazyWithRetry } from './ErrorBoundary';
import {
  DirectSSHContext,
  useDirectSSHContext,
  type DirectSSHContextValue,
  type DirectSSHPreflight,
  type DirectSSHTriggerOptions,
  type DirectSSHTriggerRequest,
} from './DirectSSHContext';
import {
  type DirectSSHGrantResponse,
  type DirectSSHPreferredFamily,
  type DirectSSHSettings,
  SSH_NATIVE_TERMINAL_PREF_EVENT,
  SSH_NATIVE_TERMINAL_PREF_STORAGE_KEY,
  // hm:if webssh
  SSH_WEB_ENABLED_PREF_EVENT,
  SSH_WEB_ENABLED_PREF_STORAGE_KEY,
  getWebSSHEnabledPref,
  saveWebSSHEnabledPref,
  // hm:end
  detectDefaultSSHTemplate,
  detectNativeSSHTerminalSupport,
  evaluateHostDirectSSHReadiness,
  getLaunchNativeTerminalPref,
  getValidCandidates,
  saveLaunchNativeTerminalPref,
  isMobileTouchDevice,
  renderDirectSSHCommand,
  resolveDirectSSHLaunchAction,
  selectPreferredCandidate,
} from '../utils/directSsh';

const LazyDirectSSHRuntime = lazyWithRetry(() => import('./DirectSSHRuntime'));

export type { DirectSSHContextValue, DirectSSHTriggerOptions };
export { useDirectSSHContext };

/** 首次点击尚未挂载 DirectSSHRuntime 时，在当前同步用户手势内并行预发起 Grant 与 Safari 兼容的剪贴板写入 */
function createSyncPreflight(
  hostId: string,
  action: 'native' | 'copy',
  opts?: DirectSSHTriggerOptions
): DirectSSHPreflight {
  const templateId = detectDefaultSSHTemplate();
  const grantReqBody: Record<string, string> = {};
  if (opts?.preferredFamily) grantReqBody.preferred_family = opts.preferredFamily;
  if (opts?.preferredIP) grantReqBody.preferred_ip = opts.preferredIP;
  const grantPromise = apiFetch<DirectSSHGrantResponse>(`/api/v1/hosts/${hostId}/ssh/grant`, {
    method: 'POST',
    body: JSON.stringify(grantReqBody),
  });
  // 防止 DirectSSHRuntime chunk 尚未挂载完成时提前触发 unhandledrejection
  void grantPromise.catch(() => {});

  let syncClipboardPromise: Promise<boolean> | null = null;
  const canSyncClipboardItem =
    action === 'copy' &&
    typeof navigator !== 'undefined' &&
    typeof navigator.clipboard?.write === 'function' &&
    typeof ClipboardItem !== 'undefined' &&
    typeof window !== 'undefined' &&
    window.isSecureContext;

  if (canSyncClipboardItem) {
    try {
      const blobPromise = grantPromise.then((g) => {
        const cands = getValidCandidates(g);
        const firstCand = selectPreferredCandidate(cands, opts?.preferredFamily, opts?.preferredIP) || {
          addr: g.addr,
          port: g.port,
          label: 'default',
        };
        return new Blob([renderDirectSSHCommand(g, templateId, firstCand)], { type: 'text/plain' });
      });
      syncClipboardPromise = navigator.clipboard
        .write([new ClipboardItem({ 'text/plain': blobPromise })])
        .then(() => true)
        .catch(() => false);
    } catch {
      syncClipboardPromise = null;
    }
  }

  return {
    launchAction: action,
    templateId,
    grantPromise,
    syncClipboardPromise,
  };
}

function useLaunchPreference(key: string, eventName: string, read: () => boolean) {
  const [enabled, setEnabled] = useState(read);
  useEffect(() => {
    const changed = (event: Event) => {
      const value = (event as CustomEvent<boolean>).detail;
      if (typeof value === 'boolean') setEnabled(value);
    };
    const storage = (event: StorageEvent) => {
      if (event.key === key) setEnabled(read());
    };
    window.addEventListener(eventName, changed);
    window.addEventListener('storage', storage);
    return () => {
      window.removeEventListener(eventName, changed);
      window.removeEventListener('storage', storage);
    };
  }, [key, eventName, read]);
  return [enabled, setEnabled] as const;
}

export const DirectSSHProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const nativeSupport = useMemo(() => detectNativeSSHTerminalSupport(), []);
  const isMobileTouch = useMemo(() => isMobileTouchDevice(), []);
  const [launchNativePref] = useLaunchPreference(
    SSH_NATIVE_TERMINAL_PREF_STORAGE_KEY, SSH_NATIVE_TERMINAL_PREF_EVENT, getLaunchNativeTerminalPref,
  );
  // hm:if webssh
  const [webSSHEnabled, setWebSSHEnabled] = useLaunchPreference(
    SSH_WEB_ENABLED_PREF_STORAGE_KEY, SSH_WEB_ENABLED_PREF_EVENT, getWebSSHEnabledPref,
  );
  // hm:end

  const [runtimeMounted, setRuntimeMounted] = useState(false);
  const [activeHostId, setActiveHostId] = useState<string | null>(null);
  const [pendingRequests, setPendingRequests] = useState<DirectSSHTriggerRequest[]>([]);
  const reqSeqRef = useRef(0);
  const runtimeDispatchRef = useRef<((req: DirectSSHTriggerRequest) => void) | null>(null);

  // 同步服务端设置。读取失败时继续使用本机偏好。
  useEffect(() => {
    const controller = new AbortController();
    apiFetch<DirectSSHSettings>('/api/v1/settings/direct-ssh', { cacheTtlMs: 0, signal: controller.signal })
      .then(cfg => {
        if (!cfg || controller.signal.aborted) return;
        saveLaunchNativeTerminalPref(cfg.launch_native_terminal !== false);
        // hm:if webssh
        saveWebSSHEnabledPref(cfg.web_ssh_enabled !== false);
        // hm:end
      })
      .catch(() => {});
    return () => controller.abort();
  }, []);

  const launchAction = resolveDirectSSHLaunchAction({
    launchNativeTerminal: launchNativePref,
    nativeSupported: nativeSupport.supported,
    isMobile: isMobileTouch,
    // hm:if webssh
    webSSHEnabled,
    // hm:end
  });
  const launchActionRef = useRef(launchAction);
  launchActionRef.current = launchAction;
  const willLaunchNativeTerminal = launchAction === 'native';

  const handleConsumeRequests = useCallback((upToSeq: number) => {
    setPendingRequests((prev) => {
      const next = prev.filter((item) => item.seq > upToSeq);
      return next.length === prev.length ? prev : next;
    });
  }, []);

  const triggerCopySSH = useCallback(
    (host: any, opts?: DirectSSHTriggerOptions) => {
      if (!host?.id) return;
      opts?.onStarted?.();
      const seq = ++reqSeqRef.current;
      const directDispatch = runtimeDispatchRef.current;
      if (directDispatch) {
        // 运行时已就绪：直接在当前点击同步栈执行，保留浏览器用户手势激活态
        directDispatch({ seq, host, opts });
        return;
      }

      let preflight: DirectSSHPreflight | undefined;
      if (!host.inbound?.ssh_require_passkey) {
        const nextAction = launchActionRef.current;
        if (nextAction === 'native' || nextAction === 'copy') {
          preflight = createSyncPreflight(host.id, nextAction, opts);
        }
        setActiveHostId(host.id);
      }

      setRuntimeMounted(true);
      setPendingRequests((prev) => [...prev, { seq, host, opts, preflight }]);
    },
    []
  );

  const ctxValue = useMemo<DirectSSHContextValue>(
    () => ({
      activeHostId,
      willLaunchNativeTerminal,
      launchAction,
      triggerCopySSH,
    }),
    [activeHostId, willLaunchNativeTerminal, launchAction, triggerCopySSH]
  );

  return (
    <DirectSSHContext.Provider value={ctxValue}>
      {children}
      {runtimeMounted && (
        <Suspense fallback={null}>
          <LazyDirectSSHRuntime
            // hm:if webssh
            webSSHEnabled={webSSHEnabled}
            onWebSSHEnabledChange={setWebSSHEnabled}
            // hm:end
            launchAction={launchAction}
            willLaunchNativeTerminal={willLaunchNativeTerminal}
            pendingRequests={pendingRequests}
            onConsumeRequests={handleConsumeRequests}
            onActiveHostIdChange={setActiveHostId}
            dispatchRef={runtimeDispatchRef}
          />
        </Suspense>
      )}
    </DirectSSHContext.Provider>
  );
};

export interface DirectSSHButtonProps {
  host: any;
  online: boolean;
  publicIPv4?: string;
  publicIPv6?: string;
  preferredFamily?: DirectSSHPreferredFamily | null;
  preferredIP?: string | null;
  size?: 'xs' | 'sm' | 'pill' | 'mobile-icon' | 'mobile-primary';
  label?: string;
  className?: string;
  onIssued?: () => void;
}

export const DirectSSHButton: React.FC<DirectSSHButtonProps> = React.memo(({
  host,
  online,
  publicIPv4,
  publicIPv6,
  preferredFamily,
  preferredIP,
  size = 'sm',
  label,
  className = '',
  onIssued,
}) => {
  const ctx = useDirectSSHContext();
  const readiness = useMemo(
    () =>
      evaluateHostDirectSSHReadiness(host, online, {
        public_ipv4: publicIPv4,
        public_ipv6: publicIPv6,
        launchNativeTerminal: Boolean(ctx?.willLaunchNativeTerminal),
        launchAction: ctx?.launchAction,
        preferredFamily,
      }),
    [host, online, publicIPv4, publicIPv6, ctx?.willLaunchNativeTerminal, ctx?.launchAction, preferredFamily]
  );
  const busy = ctx?.activeHostId === host?.id;

  const handleClick = (e: React.MouseEvent) => {
    e.stopPropagation();
    if (!readiness.ready || !ctx || busy) return;
    ctx.triggerCopySSH(host, {
      onStarted: onIssued,
      preferredFamily,
      preferredIP,
    });
  };

  if (size === 'mobile-primary') {
    const iconNode = busy ? (
      <RefreshCw className="animate-spin" />
    ) : host?.inbound?.ssh_require_passkey && readiness.ready ? (
      <Lock />
    ) : (
      <Terminal />
    );
    return (
      <GlassButton
        size="md"
        material={readiness.ready ? 'tinted' : 'clear'}
        onClick={handleClick}
        disabled={!readiness.ready || busy}
        title={readiness.reason}
        aria-label={readiness.reason}
        iconPosition="start"
        icon={iconNode}
        className={`w-full ${
          readiness.ready ? 'hm-primary' : ''
        } ${className}`}
      >
        {busy ? '准备 SSH 中...' : readiness.ready ? (label || 'SSH') : `SSH ${readiness.modeLabel}`}
      </GlassButton>
    );
  }

  if (size === 'mobile-icon') {
    return (
      <button
        type="button"
        onClick={handleClick}
        disabled={!readiness.ready || busy}
        title={readiness.reason}
        aria-label={readiness.reason}
        className={`hm-icon-btn w-11 h-11 rounded-full border shrink-0 transition inline-flex items-center justify-center ${
          readiness.ready
            ? 'border-hm-accent/32 bg-hm-accent/12 text-hm-accent active:bg-hm-accent/22 cursor-pointer'
            : 'border-[var(--hm-border)] bg-[var(--hm-surface-2)] text-[var(--hm-muted)]/45 cursor-not-allowed'
        } ${className}`}
      >
        {busy ? (
          <RefreshCw className="w-4 h-4 animate-spin text-hm-accent" />
        ) : host?.inbound?.ssh_require_passkey && readiness.ready ? (
          <Lock className="w-4 h-4" />
        ) : (
          <Terminal className="w-4 h-4" />
        )}
      </button>
    );
  }

  if (size === 'pill') {
    const iconNode = busy ? (
      <RefreshCw className="animate-spin" />
    ) : host?.inbound?.ssh_require_passkey && readiness.ready ? (
      <Lock />
    ) : (
      <Terminal />
    );
    return (
      <GlassButton
        size="sm"
        material={readiness.ready ? 'tinted' : 'clear'}
        onClick={handleClick}
        disabled={!readiness.ready || busy}
        title={readiness.reason}
        iconPosition="start"
        icon={iconNode}
        className={`${
          readiness.ready ? 'hm-primary' : ''
        } ${className}`}
      >
        {busy ? '连接中...' : label || 'SSH'}
      </GlassButton>
    );
  }

  const iconSize = size === 'xs' ? 'w-3 h-3' : 'w-3.5 h-3.5';

  return (
    <button
      type="button"
      onClick={handleClick}
      disabled={!readiness.ready || busy}
      title={readiness.reason}
      aria-label={readiness.reason}
      className={`p-1 ${size === 'sm' ? 'mobile:min-w-[44px] mobile:min-h-[44px] mobile:rounded-full' : ''} rounded-full shrink-0 transition inline-flex items-center justify-center ${
        readiness.ready
          ? 'text-[var(--hm-muted)] hover:text-hm-accent hover:bg-hm-accent/12 cursor-pointer'
          : 'text-[var(--hm-muted)]/35 cursor-not-allowed'
      } ${className}`}
    >
      {busy ? <RefreshCw className={`${iconSize} animate-spin text-hm-accent`} /> : <Terminal className={iconSize} />}
    </button>
  );
});
DirectSSHButton.displayName = 'DirectSSHButton';
