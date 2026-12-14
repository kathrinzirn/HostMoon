import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from 'react';
import { createPortal } from 'react-dom';
import { Maximize2, Minimize2 } from 'lucide-react';
import { useOverlayStackEntry } from './ui/Sheet';
import { useIsMobile } from '../hooks/useMediaQuery';
import { useBodyScrollLock } from '../hooks/useBodyScrollLock';

interface GlobeWindowControls {
  expanded: boolean;
  toggle: () => void;
  buttonRef: RefObject<HTMLButtonElement | null>;
}

const GlobeWindowContext = createContext<GlobeWindowControls | null>(null);
export const useGlobeWindow = () => useContext(GlobeWindowContext);

export function GlobeWindowButton() {
  const controls = useGlobeWindow();
  if (!controls) return null;
  const { expanded, toggle, buttonRef } = controls;
  return (
    <button ref={buttonRef} type="button" onClick={toggle}
      className="hm-pill-btn inline-flex h-7 shrink-0 items-center gap-1 px-2.5 text-xs"
      aria-label={expanded ? '退出地球主窗口全屏' : '地球主窗口全屏'}>
      {expanded ? <Minimize2 className="size-3.5" /> : <Maximize2 className="size-3.5" />}
      {expanded ? '退出全屏' : '全屏'}
    </button>
  );
}

/** Keep a single mounted workspace, including the canvas, while moving it above the app shell. */
export function GlobeMainWindow({ title, className, children }: {
  title: string;
  className?: string;
  children: ReactNode;
}) {
  const anchor = useRef<HTMLDivElement>(null);
  const [host, setHost] = useState<HTMLElement | null>(null);
  const [expanded, setExpanded] = useState(false);
  const requested = useRef(false);
  const ownsNative = useRef(false);
  const windowButton = useRef<HTMLButtonElement>(null);
  const isMobile = useIsMobile();
  const useHistory = useRef(false);

  useLayoutEffect(() => {
    const mount = anchor.current!;
    const node = document.createElement('section');
    mount.appendChild(node);
    setHost(node);
    return () => { node.remove(); };
  }, []);

  const leaveNative = useCallback(() => {
    if (ownsNative.current && document.fullscreenElement === document.documentElement) {
      void document.exitFullscreen().catch(() => {});
    }
  }, []);

  const close = useCallback(() => {
    requested.current = false;
    setExpanded(false);
    leaveNative();
  }, [leaveNative]);

  useEffect(() => {
    const changed = () => {
      if (ownsNative.current && !document.fullscreenElement) {
        ownsNative.current = false;
        requested.current = false;
        setExpanded(false);
      }
    };
    document.addEventListener('fullscreenchange', changed);
    return () => {
      requested.current = false;
      document.removeEventListener('fullscreenchange', changed);
      leaveNative();
    };
  }, [leaveNative]);

  const enter = useCallback(() => {
    if (requested.current) return;
    requested.current = true;
    useHistory.current = isMobile;
    setExpanded(true);
    // The document hosts menus, sheets and nested chart portals as siblings of the workspace.
    // Keep them reachable in native fullscreen. Restricted browsers use the same viewport layout.
    if (!document.fullscreenElement && document.fullscreenEnabled && document.documentElement.requestFullscreen) {
      ownsNative.current = true;
      void document.documentElement.requestFullscreen().then(() => {
        if (!requested.current) leaveNative();
      }).catch(() => { ownsNative.current = false; });
    }
  }, [isMobile, leaveNative]);

  const { zIndex } = useOverlayStackEntry({ open: expanded, onClose: close, useHistory: useHistory.current, isFullscreen: true });
  useBodyScrollLock(expanded);

  useLayoutEffect(() => {
    const mount = anchor.current;
    if (!host || !mount || !expanded) return;
    const appRoot = mount.closest<HTMLElement>('#root');
    const wasInert = appRoot?.inert ?? false;
    mount.style.height = `${host.getBoundingClientRect().height}px`;
    document.body.appendChild(host);
    host.dataset.globeWindowFullscreen = '';
    host.setAttribute('role', 'dialog');
    host.setAttribute('aria-modal', 'true');
    if (appRoot) appRoot.inert = true;
    windowButton.current?.focus({ preventScroll: true });
    return () => {
      if (appRoot) appRoot.inert = wasInert;
      delete host.dataset.globeWindowFullscreen;
      host.removeAttribute('role');
      host.removeAttribute('aria-modal');
      mount.appendChild(host);
      mount.style.height = '';
      windowButton.current?.focus({ preventScroll: true });
    };
  }, [expanded, host]);

  useLayoutEffect(() => {
    if (!host) return;
    host.setAttribute('aria-label', title);
    host.style.zIndex = expanded ? String(zIndex) : '';
  }, [expanded, host, title, zIndex]);

  const controls = useMemo(() => ({ expanded, toggle: expanded ? close : enter, buttonRef: windowButton }), [expanded, close, enter]);
  return (
    <div ref={anchor} className="min-w-0">
      {host && createPortal(
        <GlobeWindowContext.Provider value={controls}>
          <div className={`hm-globe-window-body ${className ?? ''}`}>{children}</div>
        </GlobeWindowContext.Provider>, host)}
    </div>
  );
}
