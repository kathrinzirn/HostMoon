import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  Bookmark,
  Check,
  ClipboardPaste,
  Columns2,
  Copy,
  CornerDownLeft,
  Ellipsis,
  Eraser,
  FileText,
  FolderOpen,
  Maximize2,
  Minimize2,
  Minus,
  Network,
  Plus,
  RefreshCw,
  Search,
  Server,
  Shield,
  Terminal,
  Trash2,
  X,
} from 'lucide-react';
import { copyToClipboard } from '../api';
import { useBodyScrollLock } from '../hooks/useBodyScrollLock';
import { useMediaQuery } from '../hooks/useMediaQuery';
import {
  type DirectSSHAddressCandidate,
  formatCandidateLabel,
  isMobileTouchDevice,
} from '../utils/directSsh';
import {
  WEBSSH_MAX_FONT_SIZE,
  WEBSSH_MIN_FONT_SIZE,
  WEBSSH_TERMINAL_THEMES,
  type WebSSHSnippet,
  type WebSSHTerminalThemeId,
  clampTerminalFontSize,
  getTerminalTheme,
  loadStoredSnippets,
  loadStoredSplitPct,
  loadStoredTerminalFontSize,
  loadStoredTerminalTheme,
  saveStoredSnippets,
  saveStoredSplitPct,
  saveStoredTerminalFontSize,
  saveStoredTerminalTheme,
} from '../utils/webSsh';
import { GlassButton } from './ui/GlassPrimitives';
import { StatusPill, notify } from './ui/GlassSurface';
import { Sheet, useOverlayStackEntry } from './ui/Sheet';
import { WebSSHSFTPPanel } from './webssh/WebSSHSFTPPanel';
import { type WebSSHTerminalHandle, WebSSHTerminalPane } from './webssh/WebSSHTerminalPane';
import type { WebSSHConnStatus, WebSSHSessionInfo, WebSSHTabRecord } from './webssh/types';
import type { WebSSHRTCStatsInfo, WebSSHRTCTransport } from '../utils/webSshRtc';

interface WebSSHWorkbenchProps {
  tabs: WebSSHTabRecord[];
  activeTabId: string | null;
  minimized: boolean;
  onSelectTab: (tabId: string) => void;
  onCloseTab: (tabId: string) => void;
  onDuplicateTab: (tab: WebSSHTabRecord) => void;
  onReconnectTab: (tab: WebSSHTabRecord, candidate?: DirectSSHAddressCandidate) => void;
  onUpdateTab: (tabId: string, patch: Partial<WebSSHTabRecord>) => void;
  onSetMinimized: (minimized: boolean) => void;
  onCloseAll: () => void;
  onFallbackToCommand?: (tab: WebSSHTabRecord) => void;
}

function statusDotClass(status: WebSSHConnStatus): string {
  switch (status) {
    case 'connected':
      return 'bg-hm-positive shadow-[0_0_8px_rgba(48,209,88,0.65)]';
    case 'connecting':
    case 'reconnecting':
      return 'bg-hm-caution animate-pulse';
    case 'error':
      return 'bg-hm-negative';
    default:
      return 'bg-zinc-500';
  }
}

function statusLabel(status: WebSSHConnStatus): string {
  switch (status) {
    case 'connected':
      return '已连接';
    case 'connecting':
      return '连接中';
    case 'reconnecting':
      return '重连中';
    case 'error':
      return '连接失败';
    default:
      return '已断开';
  }
}

interface TabCallbackBundle {
  setTermRef: (handle: WebSSHTerminalHandle | null) => void;
  setTermPaneEl: (el: HTMLDivElement | null) => void;
  setSftpPaneEl: (el: HTMLDivElement | null) => void;
  onStatusChange: (patch: {
    status?: WebSSHConnStatus;
    exitCode?: number | null;
    closeReason?: string;
    rttMs?: number | null;
    error?: string;
  }) => void;
  onRTCTransportChange: (rtc: WebSSHRTCTransport | null) => void;
  onSessionUpdated: (session: WebSSHSessionInfo) => void;
  onTransportStats: (stats: WebSSHRTCStatsInfo) => void;
  onReconnectSession: () => void;
  onCloseTab: () => void;
  onSyncTerminalCd: (cmd: string) => void;
}

export const WebSSHWorkbench = React.memo<WebSSHWorkbenchProps>(({
  tabs,
  activeTabId,
  minimized,
  onSelectTab,
  onCloseTab,
  onDuplicateTab,
  onReconnectTab,
  onUpdateTab,
  onSetMinimized,
  onCloseAll,
  onFallbackToCommand,
}) => {
  const isOpen = tabs.length > 0;
  const isFullscreen = isOpen && !minimized;
  const isCompactLayout = useMediaQuery('(max-width: 1023px)');
  const isTouchDevice = useMemo(() => isMobileTouchDevice(), []);
  const showMobileToolbar = isCompactLayout || isTouchDevice;
  const showIOSStandaloneHint = useMemo(() => {
    if (typeof window === 'undefined' || typeof navigator === 'undefined') return false;
    const ua = navigator.userAgent || '';
    const isIOS = /iPhone|iPad|iPod/i.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
    if (!isIOS) return false;
    const standalone =
      window.matchMedia?.('(display-mode: standalone)').matches ||
      Boolean((navigator as Navigator & { standalone?: boolean }).standalone);
    return !standalone;
  }, []);

  const [desktopSplit, setDesktopSplit] = useState(false);
  const [mobileFiles, setMobileFiles] = useState(false);
  const [splitPct, setSplitPct] = useState<number>(() => loadStoredSplitPct());
  const [themeId, setThemeId] = useState<WebSSHTerminalThemeId>(() => loadStoredTerminalTheme());
  const theme = useMemo(() => getTerminalTheme(themeId), [themeId]);
  const [fontSize, setFontSize] = useState<number>(() =>
    loadStoredTerminalFontSize(showMobileToolbar ? 13 : 14)
  );
  const [menuOpen, setMenuOpen] = useState(false);
  const [snippetsOpen, setSnippetsOpen] = useState(false);
  const [snippets, setSnippets] = useState<WebSSHSnippet[]>(() => loadStoredSnippets());
  const [newSnippetLabel, setNewSnippetLabel] = useState('');
  const [newSnippetCmd, setNewSnippetCmd] = useState('');
  const [copiedFp, setCopiedFp] = useState(false);
  const [switchingTransport, setSwitchingTransport] = useState(false);
  const [rtcByTabId, setRtcByTabId] = useState<Record<string, WebSSHRTCTransport | null>>({});

  const termHandlesRef = useRef<Map<string, WebSSHTerminalHandle>>(new Map());
  const rtcHandlesRef = useRef<Map<string, WebSSHRTCTransport | null>>(new Map());
  const termPaneElsRef = useRef<Map<string, HTMLDivElement>>(new Map());
  const sftpPaneElsRef = useRef<Map<string, HTMLDivElement>>(new Map());
  const tabCallbacksMapRef = useRef<Map<string, TabCallbackBundle>>(new Map());
  const bodyAreaRef = useRef<HTMLDivElement | null>(null);
  const draggingSplitRef = useRef(false);
  const splitPctRef = useRef(splitPct);
  splitPctRef.current = splitPct;
  const splitDragCleanupRef = useRef<(() => void) | null>(null);

  // iOS / 移动端全屏 VisualViewport 实时贴合（键盘弹出与收起零遮挡、零偏移）
  const [vvBox, setVvBox] = useState<{
    top: number;
    left: number;
    width: number;
    height: number;
    keyboardOpen: boolean;
  } | null>(null);

  useBodyScrollLock(isFullscreen);
  const { zIndex } = useOverlayStackEntry({
    open: isFullscreen,
    // 不让终端内按 Esc 误关闭整个 SSH 会话工作台
    onClose: () => {},
    dismissible: false,
    isFullscreen: true,
    baseZIndex: 68,
  });

  // 全屏打开 WebSSH 时临时锁定 viewport 阻止 iOS 整页缩放（终端内部支持双指捏合平滑调节字号），最小化或关闭时精确还原
  useEffect(() => {
    if (!isFullscreen || !showMobileToolbar || typeof document === 'undefined') return;
    const meta = document.querySelector<HTMLMetaElement>('meta[name="viewport"]');
    if (!meta) return;
    const prevContent = meta.getAttribute('content') || 'width=device-width, initial-scale=1, viewport-fit=cover';
    meta.setAttribute(
      'content',
      'width=device-width, initial-scale=1, maximum-scale=1, user-scalable=no, viewport-fit=cover, interactive-widget=resizes-content'
    );
    return () => {
      meta.setAttribute('content', prevContent);
    };
  }, [isFullscreen, showMobileToolbar]);

  // 全屏打开时隔离底层 #root 与文档背景/theme-color，彻底避免 iOS 26 Safari Liquid Glass
  // 悬浮地址胶囊与键盘辅助条透出下方页面内容，并阻止后台页面表单项进入键盘 ^ / v 焦点跳转。
  useEffect(() => {
    if (!isFullscreen || typeof document === 'undefined') return;
    const docEl = document.documentElement;
    const body = document.body;
    const appRoot = document.getElementById('root');

    const prevDocBg = docEl.style.backgroundColor;
    const prevDocBgImg = docEl.style.backgroundImage;
    const prevDocScheme = docEl.style.colorScheme;
    const prevBodyBg = body.style.backgroundColor;
    const prevBodyBgImg = body.style.backgroundImage;
    const prevRootVis = appRoot?.style.visibility ?? '';
    const prevRootHadInert = appRoot?.hasAttribute('inert') ?? false;

    const themeMetas = Array.from(document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]'));
    const prevMetaContents = themeMetas.map((m) => m.getAttribute('content'));

    docEl.style.backgroundColor = theme.surfaceBg;
    docEl.style.backgroundImage = 'none';
    docEl.style.colorScheme = theme.isLight ? 'light' : 'dark';
    body.style.backgroundColor = theme.surfaceBg;
    body.style.backgroundImage = 'none';
    if (appRoot) {
      appRoot.style.visibility = 'hidden';
      appRoot.setAttribute('inert', '');
    }
    for (const m of themeMetas) {
      m.setAttribute('content', theme.chromeBg);
    }

    return () => {
      docEl.style.backgroundColor = prevDocBg;
      docEl.style.backgroundImage = prevDocBgImg;
      docEl.style.colorScheme = prevDocScheme;
      body.style.backgroundColor = prevBodyBg;
      body.style.backgroundImage = prevBodyBgImg;
      if (appRoot) {
        appRoot.style.visibility = prevRootVis;
        if (!prevRootHadInert) {
          appRoot.removeAttribute('inert');
        }
      }
      themeMetas.forEach((m, idx) => {
        const prev = prevMetaContents[idx];
        if (prev === null) {
          m.removeAttribute('content');
        } else {
          m.setAttribute('content', prev);
        }
      });
    };
  }, [isFullscreen, theme.surfaceBg, theme.chromeBg, theme.isLight]);

  useEffect(() => {
    if (!isFullscreen || !showMobileToolbar || typeof window === 'undefined') {
      setVvBox(null);
      return;
    }
    const vv = window.visualViewport;
    let maxHeightSeen = window.innerHeight || vv?.height || 0;
    let rafId: number | null = null;
    const timers: number[] = [];

    const clearTimers = () => {
      while (timers.length > 0) {
        const id = timers.pop();
        if (id !== undefined) window.clearTimeout(id);
      }
    };

    const sync = () => {
      rafId = null;
      const innerW = window.innerWidth || 0;
      const innerH = window.innerHeight || 0;
      if (innerH > maxHeightSeen || Math.abs(innerW - (vv?.width || innerW)) > 120) {
        maxHeightSeen = innerH;
      }
      if (!vv) {
        setVvBox({ top: 0, left: 0, width: innerW, height: innerH, keyboardOpen: false });
        return;
      }
      const top = Math.max(0, Math.floor(vv.offsetTop));
      const left = Math.max(0, Math.floor(vv.offsetLeft));
      const width = Math.ceil(vv.width);
      const height = Math.ceil(vv.height);
      const shrink = Math.max(innerH - height - top, maxHeightSeen - height);
      const keyboardOpen = shrink >= 120;
      setVvBox((prev) =>
        prev &&
        prev.top === top &&
        prev.left === left &&
        prev.width === width &&
        prev.height === height &&
        prev.keyboardOpen === keyboardOpen
          ? prev
          : { top, left, width, height, keyboardOpen }
      );
      if (window.scrollY !== 0 || window.scrollX !== 0) {
        try {
          window.scrollTo({ top: 0, left: 0, behavior: 'instant' as ScrollBehavior });
        } catch {
          window.scrollTo(0, 0);
        }
      }
    };

    const scheduleSync = () => {
      if (rafId === null) {
        rafId = window.requestAnimationFrame(sync);
      }
    };

    // 兜底 iOS 26 Safari 键盘弹出/收起动画结束后的 visualViewport.offsetTop 残留与最终高度校准
    const scheduleSettleSync = (isFocusOut: boolean) => {
      clearTimers();
      for (const delay of [80, 220, 420]) {
        timers.push(
          window.setTimeout(() => {
            if (isFocusOut) {
              const activeTag = document.activeElement?.tagName;
              if (activeTag !== 'INPUT' && activeTag !== 'TEXTAREA') {
                try {
                  window.scrollTo({ top: 0, left: 0, behavior: 'instant' as ScrollBehavior });
                } catch {
                  window.scrollTo(0, 0);
                }
              }
            }
            sync();
          }, delay)
        );
      }
    };

    const onFocusIn = () => scheduleSettleSync(false);
    const onFocusOut = () => scheduleSettleSync(true);

    sync();
    vv?.addEventListener('resize', scheduleSync);
    vv?.addEventListener('scroll', scheduleSync);
    window.addEventListener('resize', scheduleSync);
    window.addEventListener('orientationchange', onFocusOut);
    document.addEventListener('focusin', onFocusIn, true);
    document.addEventListener('focusout', onFocusOut, true);
    return () => {
      if (rafId !== null) window.cancelAnimationFrame(rafId);
      clearTimers();
      vv?.removeEventListener('resize', scheduleSync);
      vv?.removeEventListener('scroll', scheduleSync);
      window.removeEventListener('resize', scheduleSync);
      window.removeEventListener('orientationchange', onFocusOut);
      document.removeEventListener('focusin', onFocusIn, true);
      document.removeEventListener('focusout', onFocusOut, true);
    };
  }, [isFullscreen, showMobileToolbar]);

  const activeTab = useMemo(
    () => tabs.find((t) => t.tabId === activeTabId) ?? tabs[0] ?? null,
    [tabs, activeTabId]
  );
  const currentActiveTabId = activeTab?.tabId ?? null;

  const tabsByIdRef = useRef<Map<string, WebSSHTabRecord>>(new Map());
  const nextTabsById = new Map<string, WebSSHTabRecord>();
  for (const t of tabs) {
    nextTabsById.set(t.tabId, t);
  }
  tabsByIdRef.current = nextTabsById;

  const activeTabRef = useRef<WebSSHTabRecord | null>(activeTab);
  activeTabRef.current = activeTab;
  const isCompactLayoutRef = useRef(isCompactLayout);
  isCompactLayoutRef.current = isCompactLayout;
  const callbacksRef = useRef({ onUpdateTab, onReconnectTab, onCloseTab });
  callbacksRef.current = { onUpdateTab, onReconnectTab, onCloseTab };

  const getTabCallbacks = (tabId: string): TabCallbackBundle => {
    let bundle = tabCallbacksMapRef.current.get(tabId);
    if (!bundle) {
      bundle = {
        setTermRef: (handle) => {
          if (handle) termHandlesRef.current.set(tabId, handle);
          else termHandlesRef.current.delete(tabId);
        },
        setTermPaneEl: (el) => {
          if (el) termPaneElsRef.current.set(tabId, el);
          else termPaneElsRef.current.delete(tabId);
        },
        setSftpPaneEl: (el) => {
          if (el) sftpPaneElsRef.current.set(tabId, el);
          else sftpPaneElsRef.current.delete(tabId);
        },
        onStatusChange: (patch) => {
          callbacksRef.current.onUpdateTab(tabId, patch);
        },
        onRTCTransportChange: (rtc) => {
          if (rtcHandlesRef.current.get(tabId) === rtc) return;
          if (rtc) rtcHandlesRef.current.set(tabId, rtc);
          else rtcHandlesRef.current.delete(tabId);
          setRtcByTabId((prev) => {
            if ((prev[tabId] ?? null) === rtc) return prev;
            if (!rtc) {
              const next = { ...prev };
              delete next[tabId];
              return next;
            }
            return { ...prev, [tabId]: rtc };
          });
        },
        onSessionUpdated: (nextSession) => {
          callbacksRef.current.onUpdateTab(tabId, {
            session: nextSession,
            transportKind: nextSession.transport_mode,
          });
        },
        onTransportStats: (stats) => {
          const patch: Partial<WebSSHTabRecord> = {
            transportKind: stats.transport,
            candidateKind: stats.candidateKind,
          };
          if ('remoteAddr' in stats) patch.remotePeerAddr = stats.remoteAddr;
          if ('protocol' in stats) patch.remotePeerProtocol = stats.protocol;
          if ('rttMs' in stats) patch.rttMs = stats.rttMs;
          if ('wsRttMs' in stats) patch.wsRttMs = stats.wsRttMs;
          if ('upstreamRttMs' in stats) patch.upstreamRttMs = stats.upstreamRttMs;
          callbacksRef.current.onUpdateTab(tabId, patch);
        },
        onReconnectSession: () => {
          const latestTab = tabsByIdRef.current.get(tabId);
          if (latestTab) callbacksRef.current.onReconnectTab(latestTab);
        },
        onCloseTab: () => {
          callbacksRef.current.onCloseTab(tabId);
        },
        onSyncTerminalCd: (cmd) => {
          termHandlesRef.current.get(tabId)?.sendCommand(cmd, true);
          if (isCompactLayoutRef.current) {
            setMobileFiles(false);
          }
        },
      };
      tabCallbacksMapRef.current.set(tabId, bundle);
    }
    return bundle;
  };

  useEffect(() => {
    const liveIds = new Set(tabs.map((t) => t.tabId));
    let removedRtc = false;
    for (const id of tabCallbacksMapRef.current.keys()) {
      if (!liveIds.has(id)) {
        tabCallbacksMapRef.current.delete(id);
        termPaneElsRef.current.delete(id);
        sftpPaneElsRef.current.delete(id);
      }
    }
    for (const id of rtcHandlesRef.current.keys()) {
      if (!liveIds.has(id)) {
        rtcHandlesRef.current.delete(id);
        removedRtc = true;
      }
    }
    if (removedRtc) {
      setRtcByTabId((prev) => {
        let changed = false;
        const next: Record<string, WebSSHRTCTransport | null> = {};
        for (const [id, val] of Object.entries(prev)) {
          if (liveIds.has(id)) next[id] = val;
          else changed = true;
        }
        return changed ? next : prev;
      });
    }
  }, [tabs]);

  useEffect(() => {
    return () => {
      splitDragCleanupRef.current?.();
      splitDragCleanupRef.current = null;
    };
  }, []);

  // 从最小化悬浮胶囊恢复展开时重新贴合当前激活终端行列尺寸
  const prevMinimizedRef = useRef(minimized);
  useEffect(() => {
    const wasMinimized = prevMinimizedRef.current;
    prevMinimizedRef.current = minimized;
    if (!wasMinimized || minimized || !currentActiveTabId) return;
    const rafId = requestAnimationFrame(() => {
      termHandlesRef.current.get(currentActiveTabId)?.fit();
    });
    return () => cancelAnimationFrame(rafId);
  }, [minimized, currentActiveTabId]);

  // VisualViewport 高度落地后同步贴合当前激活终端行列，消除键盘动画末帧黑边
  useEffect(() => {
    if (!isFullscreen || !vvBox || !currentActiveTabId) return;
    const rafId = requestAnimationFrame(() => {
      termHandlesRef.current.get(currentActiveTabId)?.fit();
    });
    return () => cancelAnimationFrame(rafId);
  }, [isFullscreen, vvBox, currentActiveTabId]);

  // 宽屏在终端旁展开文件面板，窄屏在两者间切换。两种布局各自记住选择。
  const isSplit = !isCompactLayout && desktopSplit;
  const sftpVisibleNow = isCompactLayout ? mobileFiles : desktopSplit;
  const terminalVisibleNow = !isCompactLayout || !mobileFiles;
  const setFilesVisible = isCompactLayout ? setMobileFiles : setDesktopSplit;

  // 首次显示文件面板时再激活当前标签的 SFTP 通道。
  useEffect(() => {
    if (!activeTab || !isFullscreen || !sftpVisibleNow) return;
    if (activeTab.session?.session_id && !activeTab.sftpActivated) {
      onUpdateTab(activeTab.tabId, { sftpActivated: true });
    }
  }, [activeTab, isFullscreen, sftpVisibleNow, onUpdateTab]);

  // 切到移动端 SFTP 时收起终端软键盘，释放完整浏览视野
  useEffect(() => {
    if (isCompactLayout && mobileFiles && activeTab) {
      termHandlesRef.current.get(activeTab.tabId)?.blur();
    }
  }, [isCompactLayout, mobileFiles, activeTab]);

  const handleFontSizeChange = useCallback((next: number) => {
    const clamped = clampTerminalFontSize(next);
    setFontSize(clamped);
    saveStoredTerminalFontSize(clamped);
  }, []);

  const handleThemeChange = useCallback((next: WebSSHTerminalThemeId) => {
    setThemeId(next);
    saveStoredTerminalTheme(next);
  }, []);

  const beginSplitDrag = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault();
    splitDragCleanupRef.current?.();
    const targetTabId = activeTabRef.current?.tabId ?? null;
    draggingSplitRef.current = true;
    let latestPct = splitPctRef.current;
    let rafId: number | null = null;

    const applyDomWidth = () => {
      rafId = null;
      if (!targetTabId) return;
      const termPaneEl = termPaneElsRef.current.get(targetTabId);
      const sftpPaneEl = sftpPaneElsRef.current.get(targetTabId);
      if (termPaneEl) termPaneEl.style.width = `${100 - latestPct}%`;
      if (sftpPaneEl) sftpPaneEl.style.width = `${latestPct}%`;
    };

    const onMove = (ev: PointerEvent) => {
      if (!draggingSplitRef.current || !bodyAreaRef.current) return;
      const rect = bodyAreaRef.current.getBoundingClientRect();
      if (rect.width <= 0) return;
      const rightPct = ((rect.right - ev.clientX) / rect.width) * 100;
      const clamped = Math.min(68, Math.max(26, Math.round(rightPct)));
      if (clamped === latestPct) return;
      latestPct = clamped;
      splitPctRef.current = clamped;
      if (rafId === null) {
        rafId = requestAnimationFrame(applyDomWidth);
      }
    };

    const detach = () => {
      draggingSplitRef.current = false;
      if (rafId !== null) {
        cancelAnimationFrame(rafId);
        rafId = null;
      }
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      window.removeEventListener('pointercancel', onUp);
      if (splitDragCleanupRef.current === detach) {
        splitDragCleanupRef.current = null;
      }
    };

    const onUp = () => {
      detach();
      applyDomWidth();
      splitPctRef.current = latestPct;
      setSplitPct(latestPct);
      saveStoredSplitPct(latestPct);
      if (targetTabId) {
        requestAnimationFrame(() => termHandlesRef.current.get(targetTabId)?.fit());
      }
    };

    splitDragCleanupRef.current = detach;
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
    window.addEventListener('pointercancel', onUp);
  }, []);

  const activeHandle = () => (activeTab ? termHandlesRef.current.get(activeTab.tabId) : undefined);

  const handleAddSnippet = (e: React.FormEvent) => {
    e.preventDefault();
    const label = newSnippetLabel.trim();
    const command = newSnippetCmd.trim();
    if (!label || !command) return;
    const next: WebSSHSnippet[] = [
      ...snippets,
      { id: `sn_${Date.now().toString(36)}`, label, command },
    ];
    setSnippets(next);
    saveStoredSnippets(next);
    setNewSnippetLabel('');
    setNewSnippetCmd('');
    notify.success('已保存快捷命令', label);
  };

  const handleDeleteSnippet = (id: string) => {
    const next = snippets.filter((s) => s.id !== id);
    setSnippets(next);
    saveStoredSnippets(next);
  };

  if (!isOpen || !activeTab) return null;

  const connectedCount = minimized ? tabs.filter((t) => t.status === 'connected').length : 0;
  const renderSplitPct = draggingSplitRef.current ? splitPctRef.current : splitPct;

  const textPrimary = theme.isLight ? 'text-slate-900' : 'text-zinc-100';
  const textMuted = theme.isLight ? 'text-slate-500' : 'text-zinc-400';
  const headerBtnCls = theme.isLight
    ? 'text-slate-600 hover:text-slate-900 hover:bg-black/[0.06] active:bg-black/[0.12]'
    : 'text-zinc-300 hover:text-white hover:bg-white/[0.1] active:bg-white/[0.18]';
  const candidates = activeTab.session?.candidates || [];
  const effectiveTransport = activeTab.transportKind ?? activeTab.session?.transport_mode;
  const isWebRTCActive = effectiveTransport === 'webrtc';
  const rtcShortTag = activeTab.candidateKind === 'lan' ? 'LAN' : 'P2P';
  const rtcTextCls = theme.isLight ? 'text-hm-ok' : 'text-[#4ade80]';
  const transportModeLabel =
    activeTab.status !== 'connected' && !effectiveTransport
      ? '正在协商链路…'
      : isWebRTCActive
        ? activeTab.candidateKind === 'lan'
          ? 'WebRTC 局域网直连'
          : 'WebRTC P2P 直连'
        : effectiveTransport === 'relay'
          ? '面板机 WSS 中转'
          : '面板机 WSS 中转';

  const isKeyboardOpen = Boolean(vvBox?.keyboardOpen);
  const isKeyboardCompact = isCompactLayout && isKeyboardOpen;
  const headerTopPadding =
    vvBox && vvBox.top > 0
      ? `max(0px, calc(env(safe-area-inset-top, 0px) - ${vvBox.top}px))`
      : 'env(safe-area-inset-top, 0px)';
  const iconBtnSizeCls = isKeyboardCompact ? 'size-7' : 'size-8';

  const rootStyle: React.CSSProperties = vvBox
    ? {
        position: 'fixed',
        top: `${vvBox.top}px`,
        left: `${vvBox.left}px`,
        width: `${vvBox.width}px`,
        height: `${vvBox.height}px`,
        zIndex,
        backgroundColor: theme.surfaceBg,
        ...(minimized ? { display: 'none' } : undefined),
      }
    : {
        position: 'fixed',
        inset: 0,
        zIndex,
        backgroundColor: theme.surfaceBg,
        ...(minimized ? { display: 'none' } : undefined),
      };

  const content = (
    <>
      {/* 超幅全屏不透明底幕：完整封死 large viewport、橡皮筋过滚区与 iOS 26 Safari 悬浮玻璃胶囊/键盘周围缝隙 */}
      {!minimized && (
        <div
          aria-hidden="true"
          className="hm-webssh-backdrop"
          style={{
            position: 'fixed',
            top: '-240px',
            left: '-240px',
            right: '-240px',
            bottom: '-240px',
            zIndex: zIndex - 1,
            backgroundColor: theme.surfaceBg,
            touchAction: 'none',
            overscrollBehavior: 'none',
          }}
        />
      )}
      {/* 键盘弹出态底部无缝承接托盘：自扩展键栏底边向下自然过渡，让系统地址胶囊与表单辅助条融入终端色调 */}
      {!minimized && vvBox && isKeyboardOpen && (
        <div
          aria-hidden="true"
          style={{
            position: 'fixed',
            top: `${Math.max(0, vvBox.top + vvBox.height - 1)}px`,
            left: '-40px',
            right: '-40px',
            bottom: '-240px',
            zIndex: zIndex - 1,
            background: `linear-gradient(180deg, ${theme.chromeBg} 0%, ${theme.surfaceBg} 56px, ${theme.surfaceBg} 100%)`,
            touchAction: 'none',
            pointerEvents: 'none',
          }}
        />
      )}
      <div
        className={`hm-webssh-root flex flex-col overflow-hidden ${textPrimary}`}
        style={rootStyle}
        role="dialog"
        aria-modal={!minimized}
        aria-hidden={minimized || undefined}
        aria-label={`WebSSH 终端 - ${activeTab.hostName}`}
      >
      {/* 顶部控制栏（适配刘海/灵动岛安全区，移动端软键盘展开时自动收紧至 36px 释放更多终端行） */}
      <header
        className="shrink-0 border-b select-none"
        style={{
          backgroundColor: theme.chromeBg,
          borderColor: theme.borderColor,
          paddingTop: headerTopPadding,
          paddingLeft: 'env(safe-area-inset-left, 0px)',
          paddingRight: 'env(safe-area-inset-right, 0px)',
        }}
      >
        <div className={`${isKeyboardCompact ? 'h-[36px] px-2' : 'h-[46px] px-2.5'} lg:h-[48px] lg:px-3.5 flex items-center justify-between gap-1.5 lg:gap-2`}>
          {/* 左：节点名称、连接态与目标地址 */}
          <div className="flex items-center gap-2 min-w-0 flex-1">
            <span className={`size-2.5 rounded-full shrink-0 ${statusDotClass(activeTab.status)}`} />
            <div className="min-w-0">
              <div className="flex items-center gap-1.5 min-w-0">
                <span className="font-semibold text-[13.5px] lg:text-sm truncate leading-tight">
                  {activeTab.hostName}
                </span>
                {activeTab.status === 'connected' && isWebRTCActive && (
                  <span
                    className={`font-mono text-[10px] sm:text-[10.5px] font-medium tabular-nums shrink-0 whitespace-nowrap ${rtcTextCls}`}
                  >
                    {rtcShortTag}
                    {typeof activeTab.rttMs === 'number' && !isKeyboardCompact ? ` ${activeTab.rttMs}ms` : ''}
                  </span>
                )}
                {activeTab.status === 'connected' && !isWebRTCActive && effectiveTransport === 'relay' && (
                  <>
                    <span className={`hidden sm:inline font-mono text-[10.5px] tabular-nums shrink-0 whitespace-nowrap ${textMuted}`}>
                      中转{typeof activeTab.rttMs === 'number' ? ` · ${activeTab.rttMs}ms` : ''}
                    </span>
                    {!isKeyboardCompact && (
                      <span className={`hidden min-[390px]:inline sm:hidden text-[10px] shrink-0 whitespace-nowrap ${textMuted}`}>
                        中转
                      </span>
                    )}
                  </>
                )}
                {activeTab.status === 'connected' && !effectiveTransport && typeof activeTab.rttMs === 'number' && (
                  <span className={`hidden sm:inline font-mono text-[10.5px] tabular-nums shrink-0 whitespace-nowrap ${textMuted}`}>
                    {activeTab.rttMs}ms
                  </span>
                )}
              </div>
              <div className={`hidden sm:flex items-center gap-1.5 font-mono text-[11px] truncate leading-tight ${textMuted}`}>
                <span className="truncate">
                  {activeTab.session
                    ? `${activeTab.session.target_user}@${activeTab.session.connected_addr}`
                    : statusLabel(activeTab.status)}
                </span>
              </div>
            </div>
          </div>

          <div
            role="group"
            aria-label="工作台布局"
            className={`p-0.5 rounded-full border inline-flex items-center shrink-0 text-xs font-medium ${
              theme.isLight ? 'bg-black/[0.05] border-black/10' : 'bg-white/[0.07] border-white/12'
            }`}
          >
            {[
              { files: false, label: '终端', Icon: Terminal },
              { files: true, label: isCompactLayout ? 'SFTP' : '分屏', Icon: isCompactLayout ? FolderOpen : Columns2 },
            ].map(({ files, label, Icon }) => (
              <button
                key={label}
                type="button"
                aria-pressed={sftpVisibleNow === files}
                onClick={() => setFilesVisible(files)}
                className={`${isKeyboardCompact ? 'h-6 px-2.5 text-[11.5px]' : 'h-7 px-3'} rounded-full inline-flex items-center gap-1 lg:gap-1.5 transition ${
                  sftpVisibleNow === files ? 'hm-primary shadow-sm' : `${textMuted} hover:text-current`
                }`}
              >
                <Icon className="w-3.5 h-3.5" />
                <span>{label}</span>
              </button>
            ))}
          </div>

          {/* 右：快捷操作 + 最小化 + 关闭 */}
          <div className="flex items-center justify-end gap-0.5 lg:gap-1 shrink-0 lg:flex-1">
            {!isCompactLayout && (
              <>
                <button
                  type="button"
                  onClick={() => activeHandle()?.openSearch()}
                  title="搜索终端输出 (Cmd/Ctrl+F)"
                  aria-label="搜索终端输出"
                  className={`size-8 rounded-lg inline-flex items-center justify-center transition ${headerBtnCls}`}
                >
                  <Search className="w-4 h-4" />
                </button>
                <button
                  type="button"
                  onClick={() => activeHandle()?.openPaste()}
                  title="安全粘贴文本"
                  aria-label="粘贴文本到终端"
                  className={`size-8 rounded-lg inline-flex items-center justify-center transition ${headerBtnCls}`}
                >
                  <ClipboardPaste className="w-4 h-4" />
                </button>
                <button
                  type="button"
                  onClick={() => setSnippetsOpen(true)}
                  title="快捷命令片段"
                  aria-label="快捷命令片段"
                  className={`size-8 rounded-lg inline-flex items-center justify-center transition ${headerBtnCls}`}
                >
                  <Bookmark className="w-4 h-4" />
                </button>
                <button
                  type="button"
                  onClick={() => onDuplicateTab(activeTab)}
                  title="为此节点新开终端标签"
                  aria-label="新开终端标签"
                  className={`size-8 rounded-lg inline-flex items-center justify-center transition ${headerBtnCls}`}
                >
                  <Plus className="w-4 h-4" />
                </button>
              </>
            )}
            <button
              type="button"
              onClick={() => {
                activeHandle()?.blur();
                setMenuOpen(true);
              }}
              title="终端设置与更多操作"
              aria-label="终端设置与更多操作"
              className={`${iconBtnSizeCls} rounded-lg inline-flex items-center justify-center transition ${headerBtnCls}`}
            >
              <Ellipsis className="w-4 h-4" />
            </button>
            <button
              type="button"
              onClick={() => onSetMinimized(true)}
              title="最小化（保持后台连接）"
              aria-label="最小化 WebSSH"
              className={`${iconBtnSizeCls} rounded-lg inline-flex items-center justify-center transition ${headerBtnCls}`}
            >
              <Minimize2 className="w-4 h-4" />
            </button>
            <button
              type="button"
              onClick={() => onCloseTab(activeTab.tabId)}
              title="断开并关闭当前会话"
              aria-label="关闭当前会话"
              className={`${iconBtnSizeCls} rounded-lg inline-flex items-center justify-center text-red-400 hover:bg-red-500/18 active:bg-red-500/28 transition`}
            >
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>

        {/* 多会话标签条（仅超过 1 个会话时展示，避免单会话浪费移动端宝贵纵高） */}
        {tabs.length > 1 && (
          <div
            className="hm-no-scrollbar px-2.5 pb-1.5 flex items-center gap-1.5 overflow-x-auto touch-pan-x"
          >
            {tabs.map((tab, idx) => {
              const selected = tab.tabId === activeTab.tabId;
              return (
                <div
                  key={tab.tabId}
                  onClick={() => onSelectTab(tab.tabId)}
                  className={`h-7 pl-2.5 pr-1 rounded-full border inline-flex items-center gap-1.5 text-[11.5px] cursor-pointer shrink-0 max-w-[180px] transition ${
                    selected
                      ? theme.isLight
                        ? 'bg-hm-accent/14 border-hm-accent/35 text-hm-accent font-semibold'
                        : 'bg-white/[0.15] border-white/22 text-white font-semibold'
                      : theme.isLight
                        ? 'bg-black/[0.03] border-black/8 text-slate-600'
                        : 'bg-white/[0.04] border-white/8 text-zinc-400 hover:text-zinc-200'
                  }`}
                >
                  <span className={`size-1.5 rounded-full shrink-0 ${statusDotClass(tab.status)}`} />
                  <span className="truncate">
                    {tab.hostName}
                    {tabs.filter((x) => x.hostId === tab.hostId).length > 1 ? ` #${idx + 1}` : ''}
                  </span>
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      onCloseTab(tab.tabId);
                    }}
                    aria-label={`关闭标签 ${tab.hostName}`}
                    className="size-5 rounded-full inline-flex items-center justify-center hover:bg-black/15 dark:hover:bg-white/15 shrink-0"
                  >
                    <X className="w-3 h-3" />
                  </button>
                </div>
              );
            })}
            <button
              type="button"
              onClick={() => onDuplicateTab(activeTab)}
              title="新开同节点会话"
              aria-label="新开同节点会话"
              className={`size-7 rounded-full border inline-flex items-center justify-center shrink-0 transition ${
                theme.isLight ? 'border-black/10 text-slate-600' : 'border-white/12 text-zinc-300'
              }`}
            >
              <Plus className="w-3.5 h-3.5" />
            </button>
          </div>
        )}
      </header>

      {/* 主舞台区：全部标签保活挂载，切换标签或切 SFTP 时绝不丢失终端历史与 vim 画面 */}
      <div
        ref={bodyAreaRef}
        className="relative flex-1 min-h-0 min-w-0 flex overflow-hidden"
        style={{
          paddingLeft: 'env(safe-area-inset-left, 0px)',
          paddingRight: 'env(safe-area-inset-right, 0px)',
        }}
      >
        {tabs.map((tab) => {
          const isCurrent = tab.tabId === activeTab.tabId;
          const showTerm = isCurrent && terminalVisibleNow;
          const showSftp = isCurrent && sftpVisibleNow;
          const tabCbs = getTabCallbacks(tab.tabId);
          return (
            <div
              key={tab.tabId}
              aria-hidden={!isCurrent || undefined}
              className={isCurrent ? 'flex flex-1 min-w-0 min-h-0 overflow-hidden' : 'hidden'}
            >
              <div
                ref={tabCbs.setTermPaneEl}
                className={showTerm ? 'flex flex-col min-w-0 min-h-0 overflow-hidden' : 'hidden'}
                style={isSplit ? { width: `${100 - renderSplitPct}%` } : { flex: 1 }}
              >
                <WebSSHTerminalPane
                  ref={tabCbs.setTermRef}
                  session={tab.session}
                  sessionId={tab.session?.session_id ?? null}
                  active={isCurrent}
                  visible={isFullscreen && showTerm}
                  status={tab.status}
                  error={tab.error}
                  exitCode={tab.exitCode}
                  closeReason={tab.closeReason}
                  theme={theme}
                  fontSize={fontSize}
                  showMobileToolbar={showMobileToolbar}
                  keyboardOpen={Boolean(vvBox?.keyboardOpen)}
                  onFontSizeChange={handleFontSizeChange}
                  onStatusChange={tabCbs.onStatusChange}
                  onRTCTransportChange={tabCbs.onRTCTransportChange}
                  onSessionUpdated={tabCbs.onSessionUpdated}
                  onTransportStats={tabCbs.onTransportStats}
                  onReconnectSession={tabCbs.onReconnectSession}
                  onCloseTab={tabCbs.onCloseTab}
                />
              </div>

              {isSplit && (
                <div
                  role="separator"
                  aria-orientation="vertical"
                  aria-label="调整终端与 SFTP 面板宽度"
                  onPointerDown={beginSplitDrag}
                  className="w-1.5 shrink-0 cursor-col-resize relative group flex items-center justify-center transition hover:bg-hm-accent/35"
                  style={{ backgroundColor: theme.borderColor }}
                >
                  <span className="w-0.5 h-8 rounded-full bg-white/30 group-hover:bg-hm-accent" />
                </div>
              )}

              {tab.sftpActivated && (
                <div
                  ref={tabCbs.setSftpPaneEl}
                  className={showSftp ? 'flex flex-col min-w-0 min-h-0 overflow-hidden' : 'hidden'}
                  style={isSplit ? { width: `${renderSplitPct}%` } : { flex: 1 }}
                >
                  <WebSSHSFTPPanel
                    sessionId={tab.session?.session_id ?? null}
                    sessionClosed={tab.status === 'closed' || tab.status === 'error'}
                    rtcTransport={rtcByTabId[tab.tabId] ?? null}
                    isLight={theme.isLight}
                    chromeBg={theme.chromeBg}
                    surfaceBg={theme.surfaceBg}
                    borderColor={theme.borderColor}
                    onSyncTerminalCd={tabCbs.onSyncTerminalCd}
                  />
                </div>
              )}
            </div>
          );
        })}
      </div>

      {/* 终端设置与更多操作 Sheet */}
      <Sheet
        open={!minimized && menuOpen}
        onClose={() => setMenuOpen(false)}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-md"
        title={activeTab.hostName}
        subtitle={
          activeTab.session
            ? `${activeTab.session.target_user}@${activeTab.session.connected_addr} · ${statusLabel(activeTab.status)}`
            : statusLabel(activeTab.status)
        }
      >
        <div className="space-y-4 text-xs">
          {/* 快捷动作网格 */}
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
            {[
              {
                label: '搜索输出',
                icon: <Search className="w-4 h-4 text-hm-accent" />,
                onClick: () => {
                  setMenuOpen(false);
                  if (isCompactLayout) setMobileFiles(false);
                  window.setTimeout(() => activeHandle()?.openSearch(), 80);
                },
              },
              {
                label: '粘贴文本',
                icon: <ClipboardPaste className="w-4 h-4 text-hm-accent" />,
                onClick: () => {
                  setMenuOpen(false);
                  if (isCompactLayout) setMobileFiles(false);
                  window.setTimeout(() => activeHandle()?.openPaste(), 80);
                },
              },
              {
                label: '选词复制',
                icon: <FileText className="w-4 h-4 text-hm-ok" />,
                onClick: () => {
                  setMenuOpen(false);
                  window.setTimeout(() => activeHandle()?.openCopyReader(), 80);
                },
              },
              {
                label: '快捷命令',
                icon: <Bookmark className="w-4 h-4 text-hm-warn" />,
                onClick: () => {
                  setMenuOpen(false);
                  setSnippetsOpen(true);
                },
              },
            ].map((item) => (
              <button
                key={item.label}
                type="button"
                onClick={item.onClick}
                className="hm-card-subtle min-h-[60px] px-2 py-2.5 rounded-[14px] flex flex-col items-center justify-center gap-1.5 text-[var(--hm-text)] hover:border-[var(--hm-border-strong)] transition"
              >
                {item.icon}
                <span className="text-[11.5px] font-medium">{item.label}</span>
              </button>
            ))}
          </div>

          {/* 连接链路状态与一键切换 */}
          {activeTab.session && (
            <div className="hm-card-subtle p-3.5 space-y-2">
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5 text-[11px] font-medium text-[var(--hm-muted)]">
                  <Network className={`w-3.5 h-3.5 ${isWebRTCActive ? 'text-hm-ok' : 'text-hm-accent'}`} />
                  <span>连接链路</span>
                </span>
                {activeTab.status === 'connected' && isWebRTCActive && (
                  <button
                    type="button"
                    disabled={switchingTransport}
                    onClick={() => {
                      const handle = activeHandle();
                      if (!handle || switchingTransport) return;
                      setSwitchingTransport(true);
                      void handle.switchToRelay().finally(() => setSwitchingTransport(false));
                    }}
                    className="hm-pill-btn h-7 px-2.5 text-[11px] disabled:opacity-45"
                  >
                    {switchingTransport ? '切换中…' : '切至面板中转'}
                  </button>
                )}
                {activeTab.status === 'connected' && !isWebRTCActive && activeTab.session.webrtc_supported && (
                  <button
                    type="button"
                    disabled={switchingTransport}
                    onClick={() => {
                      const handle = activeHandle();
                      if (!handle || switchingTransport) return;
                      setSwitchingTransport(true);
                      void handle.retryWebRTC().finally(() => setSwitchingTransport(false));
                    }}
                    className="hm-pill-btn h-7 px-2.5 text-[11px] disabled:opacity-45"
                  >
                    {switchingTransport ? '连接中…' : '重试 P2P 直连'}
                  </button>
                )}
              </div>
              <div className="flex items-baseline justify-between gap-2">
                <span className={`font-semibold text-[12.5px] ${isWebRTCActive ? rtcTextCls : 'text-[var(--hm-text)]'}`}>
                  {transportModeLabel}
                </span>
                <span className="font-mono text-[11px] tabular-nums text-[var(--hm-text)] shrink-0">
                  {typeof activeTab.rttMs === 'number' ? `RTT ${activeTab.rttMs} ms` : 'RTT 测量中…'}
                </span>
              </div>
              {isWebRTCActive && activeTab.remotePeerAddr && (
                <div className="font-mono text-[11px] text-[var(--hm-muted)] truncate" title={activeTab.remotePeerAddr}>
                  对端：{activeTab.remotePeerAddr}
                  {activeTab.remotePeerProtocol ? ` (${activeTab.remotePeerProtocol.toUpperCase()})` : ''}
                </div>
              )}
              {!isWebRTCActive &&
                typeof activeTab.wsRttMs === 'number' &&
                typeof activeTab.upstreamRttMs === 'number' && (
                  <div className="font-mono text-[11px] tabular-nums text-[var(--hm-muted)]">
                    浏览器→面板 {activeTab.wsRttMs}ms / 面板→节点 {activeTab.upstreamRttMs}ms
                  </div>
                )}
            </div>
          )}

          {/* 字体大小调节 */}
          <div className="hm-card-subtle p-3.5 flex items-center justify-between gap-3">
            <div>
              <div className="font-medium text-[var(--hm-text)]">终端字号</div>
              <div className="text-[11px] text-[var(--hm-muted)] mt-0.5">
                {showMobileToolbar ? '也支持在终端内双指捏合实时缩放字号' : '自动同步调整远端 PTY 行列尺寸'}
              </div>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <button
                type="button"
                disabled={fontSize <= WEBSSH_MIN_FONT_SIZE}
                onClick={() => handleFontSizeChange(fontSize - 1)}
                aria-label="减小字号"
                className="hm-pill-btn size-8 !p-0 disabled:opacity-35"
              >
                <Minus className="w-3.5 h-3.5" />
              </button>
              <span className="font-mono font-semibold tabular-nums w-11 text-center text-[var(--hm-text)]">
                {fontSize}px
              </span>
              <button
                type="button"
                disabled={fontSize >= WEBSSH_MAX_FONT_SIZE}
                onClick={() => handleFontSizeChange(fontSize + 1)}
                aria-label="增大字号"
                className="hm-pill-btn size-8 !p-0 disabled:opacity-35"
              >
                <Plus className="w-3.5 h-3.5" />
              </button>
            </div>
          </div>

          {/* 配色主题选择 */}
          <div className="space-y-2">
            <div className="font-medium text-[var(--hm-muted)] text-[11px]">终端配色</div>
            <div className="grid grid-cols-2 gap-2">
              {WEBSSH_TERMINAL_THEMES.map((item) => {
                const selected = item.id === themeId;
                return (
                  <button
                    key={item.id}
                    type="button"
                    onClick={() => handleThemeChange(item.id)}
                    className={`min-h-[46px] px-3 py-2 rounded-[14px] border flex items-center justify-between gap-2 transition ${
                      selected
                        ? 'border-hm-accent/60 bg-hm-accent/12 text-hm-accent font-semibold'
                        : 'hm-card-subtle text-[var(--hm-text)]'
                    }`}
                  >
                    <span className="truncate">{item.label}</span>
                    <span className="inline-flex items-center gap-1 shrink-0">
                      {item.previewSwatches.map((hex, i) => (
                        <span
                          key={i}
                          className="size-3 rounded-full border border-white/25"
                          style={{ backgroundColor: hex }}
                        />
                      ))}
                    </span>
                  </button>
                );
              })}
            </div>
          </div>

          {/* 候选连接地址切换 */}
          {candidates.length > 1 && (
            <div className="space-y-1.5">
              <div className="font-medium text-[var(--hm-muted)] text-[11px]">切换节点地址重连</div>
              <div className="rounded-[14px] border border-[var(--hm-border)] divide-y divide-[var(--hm-border)] overflow-hidden">
                {candidates.map((cand) => {
                  const addrPort = cand.family === 'ipv6' || cand.addr.includes(':')
                    ? `[${cand.addr}]:${cand.port}`
                    : `${cand.addr}:${cand.port}`;
                  const current = activeTab.session?.connected_addr === addrPort;
                  return (
                    <button
                      key={addrPort}
                      type="button"
                      onClick={() => {
                        setMenuOpen(false);
                        onReconnectTab(activeTab, cand);
                      }}
                      className={`w-full min-h-[42px] px-3 py-2 flex items-center justify-between gap-2 text-left transition ${
                        current
                          ? 'bg-hm-accent/12 text-hm-accent font-semibold'
                          : 'text-[var(--hm-text)] hover:bg-[var(--hm-surface-2)]'
                      }`}
                    >
                      <span className="font-mono text-[11.5px] truncate">{addrPort}</span>
                      <span className="text-[11px] text-[var(--hm-muted)] shrink-0">
                        {current ? '当前' : formatCandidateLabel(cand.label, cand.family)}
                      </span>
                    </button>
                  );
                })}
              </div>
            </div>
          )}

          {/* 主机 Ed25519 公钥指纹 */}
          {activeTab.session?.host_key_fp && (
            <div className="hm-card-subtle p-3 space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5 text-[11px] text-[var(--hm-muted)]">
                  <Shield className="w-3.5 h-3.5 text-hm-ok" />
                  <span>已锁定 Ed25519 主机密钥指纹</span>
                </span>
                <button
                  type="button"
                  onClick={async () => {
                    const fp = activeTab.session?.host_key_fp;
                    if (!fp) return;
                    const ok = await copyToClipboard(fp);
                    if (ok) {
                      setCopiedFp(true);
                      notify.success('已复制主机密钥指纹');
                      window.setTimeout(() => setCopiedFp(false), 1500);
                    }
                  }}
                  className="hm-pill-btn h-7 px-2.5 text-[11px]"
                >
                  {copiedFp ? <Check className="w-3 h-3 text-hm-ok" /> : <Copy className="w-3 h-3" />}
                  <span>{copiedFp ? '已复制' : '复制'}</span>
                </button>
              </div>
              <div className="font-mono text-[11px] text-[var(--hm-text)] break-all select-all">
                {activeTab.session.host_key_fp}
              </div>
            </div>
          )}

          {showIOSStandaloneHint && (
            <div className="text-[11px] leading-relaxed text-[var(--hm-muted)] px-1">
              提示：通过 Safari「分享 → 添加到主屏幕」以独立模式打开，可隐藏键盘上方的系统地址胶囊并增加可视终端行数。
            </div>
          )}

          {/* 会话控制操作 */}
          <div className="grid grid-cols-2 gap-2 pt-1">
            <GlassButton
              size="sm"
              iconPosition="start"
              icon={<Plus />}
              onClick={() => {
                setMenuOpen(false);
                onDuplicateTab(activeTab);
              }}
              className="w-full"
            >
              新开终端标签
            </GlassButton>
            <GlassButton
              size="sm"
              iconPosition="start"
              icon={<Eraser />}
              onClick={() => {
                setMenuOpen(false);
                activeHandle()?.clear();
              }}
              className="w-full"
            >
              清空屏幕
            </GlassButton>
            <GlassButton
              size="sm"
              iconPosition="start"
              icon={<RefreshCw />}
              onClick={() => {
                setMenuOpen(false);
                onReconnectTab(activeTab);
              }}
              className="w-full"
            >
              重新连接
            </GlassButton>
            {onFallbackToCommand ? (
              <GlassButton
                size="sm"
                iconPosition="start"
                icon={<Server />}
                onClick={() => {
                  setMenuOpen(false);
                  onSetMinimized(true);
                  onFallbackToCommand(activeTab);
                }}
                className="w-full"
              >
                复制 SSH 命令
              </GlassButton>
            ) : (
              <GlassButton
                size="sm"
                iconPosition="start"
                icon={<Minimize2 />}
                onClick={() => {
                  setMenuOpen(false);
                  onSetMinimized(true);
                }}
                className="w-full"
              >
                后台最小化
              </GlassButton>
            )}
          </div>

          {tabs.length > 1 && (
            <button
              type="button"
              onClick={() => {
                setMenuOpen(false);
                onCloseAll();
              }}
              className="w-full min-h-[40px] px-3 rounded-full border border-hm-negative/35 bg-hm-negative/12 text-hm-error font-semibold text-xs"
            >
              断开并关闭全部 {tabs.length} 个会话
            </button>
          )}
        </div>
      </Sheet>

      {/* 快捷命令片段 Sheet */}
      <Sheet
        open={!minimized && snippetsOpen}
        onClose={() => setSnippetsOpen(false)}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-md"
        title="快捷命令片段"
        subtitle="保存在当前浏览器本地，轻点一键写入或执行"
      >
        <div className="space-y-3.5 text-xs">
          <div className="space-y-2 max-h-[42dvh] overflow-y-auto pr-0.5">
            {snippets.length === 0 ? (
              <div className="hm-card-subtle py-6 text-center text-[var(--hm-muted)]">暂无快捷命令</div>
            ) : (
              snippets.map((sn) => (
                <div
                  key={sn.id}
                  className="hm-card-subtle p-3 flex items-center justify-between gap-2.5"
                >
                  <button
                    type="button"
                    onClick={() => {
                      activeHandle()?.sendCommand(sn.command, false);
                      setSnippetsOpen(false);
                      if (isCompactLayout) setMobileFiles(false);
                      notify.info('已填入命令', sn.label);
                    }}
                    className="min-w-0 flex-1 text-left space-y-0.5"
                  >
                    <div className="font-semibold text-[var(--hm-text)] truncate">{sn.label}</div>
                    <div className="font-mono text-[11px] text-[var(--hm-muted)] truncate">{sn.command}</div>
                  </button>
                  <div className="flex items-center gap-1 shrink-0">
                    <button
                      type="button"
                      onClick={() => {
                        activeHandle()?.sendCommand(sn.command, true);
                        setSnippetsOpen(false);
                        if (isCompactLayout) setMobileFiles(false);
                      }}
                      title="立即发送并执行"
                      aria-label={`执行 ${sn.label}`}
                      className="h-8 px-2.5 rounded-full hm-primary text-[11px] font-semibold inline-flex items-center gap-1"
                    >
                      <CornerDownLeft className="w-3 h-3" />
                      <span>执行</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => handleDeleteSnippet(sn.id)}
                      title="删除片段"
                      aria-label={`删除 ${sn.label}`}
                      className="size-8 rounded-full inline-flex items-center justify-center text-[var(--hm-muted)] hover:text-hm-error hover:bg-hm-negative/12"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                </div>
              ))
            )}
          </div>

          <form onSubmit={handleAddSnippet} className="pt-3 border-t border-[var(--hm-border)] space-y-2">
            <div className="text-[11px] font-medium text-[var(--hm-muted)]">新增自定义命令</div>
            <input
              value={newSnippetLabel}
              onChange={(e) => setNewSnippetLabel(e.target.value)}
              placeholder="标题，例如：重启 Nginx"
              className="hm-input w-full h-9 px-3 text-[16px] sm:text-xs"
            />
            <div className="flex items-center gap-2">
              <input
                value={newSnippetCmd}
                onChange={(e) => setNewSnippetCmd(e.target.value)}
                placeholder="命令，例如：systemctl reload nginx"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className="hm-input flex-1 h-9 px-3 font-mono text-[16px] sm:text-xs"
              />
              <GlassButton
                type="submit"
                size="sm"
                material="tinted"
                disabled={!newSnippetLabel.trim() || !newSnippetCmd.trim()}
                className="hm-primary shrink-0"
              >
                添加
              </GlassButton>
            </div>
          </form>
        </div>
      </Sheet>
      </div>

      {/* 最小化悬浮胶囊（主舞台保持挂载仅 display:none，确保终端与 SFTP 后台保活） */}
      {minimized && (
        <div
          className="hm-floating-dock fixed bottom-[calc(var(--hm-bottom-inset)+14px)] left-1/2 -translate-x-1/2 md:left-auto md:translate-x-0 md:right-4 md:bottom-4 z-50 rounded-full px-2 py-1.5 flex items-center gap-1.5 max-w-[calc(100vw-24px)] hm-anim-dialog"
          role="region"
          aria-label="已最小化的 WebSSH 会话"
        >
          <button
            type="button"
            onClick={() => onSetMinimized(false)}
            className="h-8 px-2.5 rounded-full inline-flex items-center gap-2 min-w-0 hover:bg-black/5 dark:hover:bg-white/10 transition"
          >
            <span className={`size-2 rounded-full shrink-0 ${statusDotClass(activeTab.status)}`} />
            <Terminal className="w-3.5 h-3.5 text-hm-accent shrink-0" />
            <span className="text-xs font-semibold text-[var(--hm-text)] truncate max-w-[160px]">
              {activeTab.hostName}
            </span>
            {tabs.length > 1 && (
              <StatusPill tone={connectedCount > 0 ? 'info' : 'neutral'} className="font-mono text-[10px] px-1.5 py-0">
                {connectedCount}/{tabs.length}
              </StatusPill>
            )}
            <Maximize2 className="w-3 h-3 text-[var(--hm-muted)] shrink-0" />
          </button>
          <button
            type="button"
            onClick={onCloseAll}
            title="断开并关闭全部 WebSSH"
            aria-label="断开并关闭全部 WebSSH"
            className="hm-pill-btn size-7 !p-0 shrink-0"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}
    </>
  );

  if (typeof document === 'undefined') return content;
  return createPortal(content, document.body);
});

WebSSHWorkbench.displayName = 'WebSSHWorkbench';
