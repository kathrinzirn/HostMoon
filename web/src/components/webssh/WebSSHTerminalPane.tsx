import React, {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
} from 'react';
import { Terminal as XTerm } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { SearchAddon } from '@xterm/addon-search';
import { WebLinksAddon } from '@xterm/addon-web-links';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import { WebglAddon } from '@xterm/addon-webgl';
import '@xterm/xterm/css/xterm.css';
import {
  AlertTriangle,
  ArrowDownToLine,
  Check,
  ChevronDown,
  ChevronUp,
  ClipboardPaste,
  Copy,
  CornerDownLeft,
  RefreshCw,
  Search,
  Send,
  X,
} from 'lucide-react';
import { apiFetch, copyToClipboard } from '../../api';
import { GlassButton } from '../ui/GlassPrimitives';
import { Checkbox } from '../ui/GlassControls';
import { Sheet } from '../ui/Sheet';
import { notify } from '../ui/GlassSurface';
import { SegmentedControl } from '../SegmentedControl';
import {
  type WebSSHTerminalThemeSpec,
  applyTerminalModifiers,
  buildWebSSHWebSocketURL,
  clampTerminalFontSize,
  decodeWSFrame,
  encodeWSInputFrame,
  encodeWSPingFrame,
  encodeWSResizeFrame,
  formatTerminalPaste,
  hasMultilinePaste,
} from '../../utils/webSsh';
import { type ModifierMode, WebSSHMobileToolbar } from './WebSSHMobileToolbar';
import {
  type WebSSHRTCStatsInfo,
  WebSSHRTCTransport,
  isWebRTCDataChannelSupported,
} from '../../utils/webSshRtc';
import type { WebSSHConnStatus, WebSSHSessionInfo } from './types';

const IMMEDIATE_FLUSH_BYTES = 256 * 1024;
const MAX_QUEUED_OUTPUT_BYTES = 4 * 1024 * 1024;
const terminalTextEncoder = new TextEncoder();
const DROPPED_FRAMES_NOTICE = terminalTextEncoder.encode('\r\n\x1b[33m[输出过快，已略过中间帧]\x1b[0m\r\n');

export interface WebSSHTerminalHandle {
  sendRaw: (data: string) => void;
  sendCommand: (cmd: string, withEnter?: boolean) => void;
  fit: () => void;
  focus: () => void;
  blur: () => void;
  clear: () => void;
  openSearch: () => void;
  openPaste: () => void;
  openCopyReader: () => void;
  getSize: () => { cols: number; rows: number };
  switchToRelay: () => Promise<void>;
  retryWebRTC: () => Promise<void>;
}

interface WebSSHTerminalPaneProps {
  session: WebSSHSessionInfo | null;
  sessionId: string | null;
  active: boolean;
  visible: boolean;
  status: WebSSHConnStatus;
  error?: string;
  exitCode?: number | null;
  closeReason?: string;
  theme: WebSSHTerminalThemeSpec;
  fontSize: number;
  showMobileToolbar: boolean;
  keyboardOpen: boolean;
  onFontSizeChange: (nextSize: number) => void;
  onStatusChange: (patch: {
    status?: WebSSHConnStatus;
    exitCode?: number | null;
    closeReason?: string;
    rttMs?: number | null;
    error?: string;
  }) => void;
  onRTCTransportChange?: (rtc: WebSSHRTCTransport | null) => void;
  onSessionUpdated?: (session: WebSSHSessionInfo) => void;
  onTransportStats?: (stats: WebSSHRTCStatsInfo) => void;
  onReconnectSession: () => void;
  onCloseTab: () => void;
}

function extractTerminalText(term: XTerm, scope: 'viewport' | 'scrollback', maxLines = 500): string {
  const buf = term.buffer.active;
  const total = buf.length;
  const start =
    scope === 'viewport'
      ? Math.max(0, buf.viewportY)
      : Math.max(0, total - maxLines);
  const end =
    scope === 'viewport'
      ? Math.min(total, buf.viewportY + term.rows)
      : total;
  const logicalLines: string[] = [];
  for (let i = start; i < end; i++) {
    const line = buf.getLine(i);
    if (!line) continue;
    const nextLine = i + 1 < end ? buf.getLine(i + 1) : undefined;
    const keepRight = Boolean(nextLine?.isWrapped);
    const text = line.translateToString(!keepRight);
    if (line.isWrapped && logicalLines.length > 0) {
      logicalLines[logicalLines.length - 1] += text;
    } else {
      logicalLines.push(text);
    }
  }
  while (logicalLines.length > 0 && logicalLines[logicalLines.length - 1].trim() === '') {
    logicalLines.pop();
  }
  return logicalLines.map((l) => l.replace(/\s+$/g, '')).join('\n');
}

function getTouchDistance(a: Touch, b: Touch): number {
  const dx = a.clientX - b.clientX;
  const dy = a.clientY - b.clientY;
  return Math.hypot(dx, dy);
}

function cycleModifier(prev: ModifierMode): ModifierMode {
  if (prev === 'off') return 'once';
  if (prev === 'once') return 'locked';
  return 'off';
}

export const WebSSHTerminalPane = React.memo(
  forwardRef<WebSSHTerminalHandle, WebSSHTerminalPaneProps>(
  (
    {
      session,
      sessionId,
      active,
      visible,
      status,
      error,
      exitCode,
      closeReason,
      theme,
      fontSize,
      showMobileToolbar,
      keyboardOpen,
      onFontSizeChange,
      onStatusChange,
      onRTCTransportChange,
      onSessionUpdated,
      onTransportStats,
      onReconnectSession,
      onCloseTab,
    },
    ref
  ) => {
    const hostRef = useRef<HTMLDivElement | null>(null);
    const termRef = useRef<XTerm | null>(null);
    const fitRef = useRef<FitAddon | null>(null);
    const searchRef = useRef<SearchAddon | null>(null);
    const webglRef = useRef<WebglAddon | null>(null);
    const wsRef = useRef<WebSocket | null>(null);
    const rtcRef = useRef<WebSSHRTCTransport | null>(null);
    const sessionRef = useRef<WebSSHSessionInfo | null>(session);
    const lastSeqRef = useRef<string>('0');
    const lastPingSentRef = useRef<number>(0);
    const lastPingTsRef = useRef<number>(0);
    const lastWsRttRef = useRef<number | null>(null);
    const mountedRef = useRef(true);
    const activeSessionIdRef = useRef<string | null>(sessionId);
    const onStatusChangeRef = useRef(onStatusChange);
    const onFontSizeChangeRef = useRef(onFontSizeChange);
    const onRTCTransportChangeRef = useRef(onRTCTransportChange);
    const onSessionUpdatedRef = useRef(onSessionUpdated);
    const onTransportStatsRef = useRef(onTransportStats);
    const switchToRelayFnRef = useRef<(() => Promise<void>) | null>(null);
    const retryWebRTCFnRef = useRef<(() => Promise<void>) | null>(null);
    const fontSizeRef = useRef(fontSize);
    const composerOpenRef = useRef(false);
    const [connectingHint, setConnectingHint] = useState('');

    const [ctrlMode, setCtrlMode] = useState<ModifierMode>('off');
    const [altMode, setAltMode] = useState<ModifierMode>('off');
    const ctrlModeRef = useRef<ModifierMode>('off');
    const altModeRef = useRef<ModifierMode>('off');
    ctrlModeRef.current = ctrlMode;
    altModeRef.current = altMode;

    const [composerOpen, setComposerOpen] = useState(false);
    composerOpenRef.current = composerOpen;

    const [scrolledUp, setScrolledUp] = useState(false);
    const scrolledUpRef = useRef(false);
    const [hasSelection, setHasSelection] = useState(false);
    const [zoomHud, setZoomHud] = useState<string | null>(null);
    const zoomHudTimerRef = useRef<number | null>(null);

    const [searchOpen, setSearchOpen] = useState(false);
    const [searchQuery, setSearchQuery] = useState('');
    const searchInputRef = useRef<HTMLInputElement | null>(null);

    const [pasteModal, setPasteModal] = useState<{
      open: boolean;
      text: string;
      hint: string;
      bracketed: boolean;
      stripTrailing: boolean;
    }>({
      open: false,
      text: '',
      hint: '',
      bracketed: true,
      stripTrailing: true,
    });
    const pasteAreaRef = useRef<HTMLTextAreaElement | null>(null);

    const [readerModal, setReaderModal] = useState<{
      open: boolean;
      scope: 'viewport' | 'scrollback';
      text: string;
      filter: string;
      copied: boolean;
    }>({
      open: false,
      scope: 'scrollback',
      text: '',
      filter: '',
      copied: false,
    });
    const readerPreRef = useRef<HTMLPreElement | null>(null);

    onStatusChangeRef.current = onStatusChange;
    onFontSizeChangeRef.current = onFontSizeChange;
    onRTCTransportChangeRef.current = onRTCTransportChange;
    onSessionUpdatedRef.current = onSessionUpdated;
    onTransportStatsRef.current = onTransportStats;
    sessionRef.current = session;
    fontSizeRef.current = fontSize;
    activeSessionIdRef.current = sessionId;

    const showZoomHud = useCallback((sz: number) => {
      const t = termRef.current;
      const dim = t ? ` · ${t.cols}×${t.rows}` : '';
      setZoomHud(`${sz}px${dim}`);
      if (zoomHudTimerRef.current !== null) {
        window.clearTimeout(zoomHudTimerRef.current);
      }
      zoomHudTimerRef.current = window.setTimeout(() => {
        zoomHudTimerRef.current = null;
        setZoomHud(null);
      }, 750);
    }, []);

    const sendRaw = useCallback((data: string) => {
      if (!data) return;
      const rtc = rtcRef.current;
      if (rtc && rtc.isOpen()) {
        rtc.sendInput(data);
        return;
      }
      const ws = wsRef.current;
      if (!ws || ws.readyState !== WebSocket.OPEN) return;
      ws.send(encodeWSInputFrame(data));
    }, []);

    const sendResize = useCallback(() => {
      const term = termRef.current;
      if (!term || term.cols <= 0 || term.rows <= 0) return;
      const rtc = rtcRef.current;
      if (rtc && rtc.isOpen()) {
        rtc.sendResize(term.cols, term.rows);
        return;
      }
      const ws = wsRef.current;
      if (!ws || ws.readyState !== WebSocket.OPEN) return;
      ws.send(encodeWSResizeFrame(term.cols, term.rows));
    }, []);

    const doFit = useCallback(() => {
      const el = hostRef.current;
      const fit = fitRef.current;
      if (!el || !fit) return;
      if (el.clientWidth < 32 || el.clientHeight < 32) return;
      try {
        fit.fit();
        sendResize();
      } catch {
        // 容器不可见或过渡动画阶段忽略单次测量异常
      }
    }, [sendResize]);

    const openPasteSheet = useCallback((initialText: string, hint: string) => {
      const term = termRef.current;
      setPasteModal({
        open: true,
        text: initialText,
        hint,
        bracketed: Boolean(term?.modes.bracketedPasteMode ?? true),
        stripTrailing: hasMultilinePaste(initialText),
      });
      window.setTimeout(() => {
        pasteAreaRef.current?.focus();
      }, 60);
    }, []);

    const handleIncomingPaste = useCallback(
      (text: string) => {
        if (!text) return;
        if (hasMultilinePaste(text)) {
          openPasteSheet(text, '检测到多行内容，确认后再发送可避免误执行换行命令。');
          return;
        }
        const term = termRef.current;
        const payload = formatTerminalPaste(text, {
          bracketed: Boolean(term?.modes.bracketedPasteMode),
        });
        sendRaw(payload);
        term?.focus();
      },
      [openPasteSheet, sendRaw]
    );

    const triggerPaste = useCallback(() => {
      const canRead =
        typeof navigator !== 'undefined' &&
        typeof navigator.clipboard?.readText === 'function' &&
        typeof window !== 'undefined' &&
        window.isSecureContext;
      if (!canRead) {
        openPasteSheet('', '请轻点下方输入框并使用系统菜单「粘贴」，再点击发送。');
        return;
      }
      navigator.clipboard
        .readText()
        .then((text) => {
          if (!mountedRef.current) return;
          if (!text) {
            openPasteSheet('', '剪贴板为空或浏览器未返回文本，可在下方手动粘贴或输入。');
            return;
          }
          if (hasMultilinePaste(text)) {
            openPasteSheet(text, '检测到多行剪贴板内容，可先编辑确认后再发送。');
            return;
          }
          handleIncomingPaste(text);
          notify.success('已粘贴到终端');
        })
        .catch(() => {
          if (!mountedRef.current) return;
          // iOS Safari 取消系统粘贴气泡或策略拦截时无缝回退至 16px 原生粘贴输入框
          openPasteSheet('', '当前浏览器未直接授予剪贴板读取权限，请轻点下方输入框调用系统「粘贴」。');
        });
    }, [handleIncomingPaste, openPasteSheet]);

    const openCopyReader = useCallback((scope: 'viewport' | 'scrollback' = 'scrollback') => {
      const term = termRef.current;
      const text = term ? extractTerminalText(term, scope, 500) : '';
      term?.blur();
      setReaderModal({
        open: true,
        scope,
        text,
        filter: '',
        copied: false,
      });
    }, []);

    const copyCurrentSelection = useCallback(async () => {
      const sel = termRef.current?.getSelection() || '';
      if (!sel) return false;
      const ok = await copyToClipboard(sel);
      if (ok) {
        notify.success('已复制选中文本');
        termRef.current?.clearSelection();
        setHasSelection(false);
      } else {
        notify.error('复制失败', '请尝试使用「选词复制」视图长按复制');
      }
      return ok;
    }, []);

    useImperativeHandle(
      ref,
      () => ({
        sendRaw,
        sendCommand: (cmd: string, withEnter = true) => {
          const payload = withEnter ? `${cmd}\r` : cmd;
          sendRaw(payload);
        },
        fit: doFit,
        focus: () => {
          if (!composerOpenRef.current) {
            termRef.current?.focus();
          }
        },
        blur: () => {
          termRef.current?.blur();
          if (document.activeElement instanceof HTMLElement) {
            document.activeElement.blur();
          }
        },
        clear: () => {
          termRef.current?.clear();
          sendRaw('\x0c');
        },
        openSearch: () => {
          setSearchOpen(true);
          window.setTimeout(() => {
            searchInputRef.current?.focus();
            searchInputRef.current?.select();
          }, 40);
        },
        openPaste: triggerPaste,
        openCopyReader: () => openCopyReader('scrollback'),
        getSize: () => ({
          cols: termRef.current?.cols || 100,
          rows: termRef.current?.rows || 32,
        }),
        switchToRelay: async () => {
          await switchToRelayFnRef.current?.();
        },
        retryWebRTC: async () => {
          await retryWebRTCFnRef.current?.();
        },
      }),
      [doFit, openCopyReader, sendRaw, triggerPaste]
    );

    // 挂载并配置 xterm.js 实例（含 iOS 防缩放属性、双指捏合调字号、单指惯性滚动与粘贴拦截）
    useEffect(() => {
      mountedRef.current = true;
      const container = hostRef.current;
      if (!container) return;

      const term = new XTerm({
        cursorBlink: true,
        cursorStyle: 'bar',
        cursorWidth: 2,
        fontSize: fontSizeRef.current,
        lineHeight: 1.24,
        letterSpacing: 0,
        fontFamily: '"SF Mono", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "PingFang SC", monospace',
        theme: theme.xterm,
        scrollback: 5000,
        allowProposedApi: true,
        allowTransparency: false,
        convertEol: false,
        macOptionIsMeta: true,
        rightClickSelectsWord: true,
        screenReaderMode: false,
        smoothScrollDuration: 0,
        scrollSensitivity: 1,
        fastScrollSensitivity: 4,
        fastScrollModifier: 'alt',
      });

      const fitAddon = new FitAddon();
      const searchAddon = new SearchAddon();
      const linksAddon = new WebLinksAddon((_ev, uri) => {
        if (/^https?:\/\//i.test(uri)) {
          window.open(uri, '_blank', 'noopener,noreferrer');
        }
      });
      const unicodeAddon = new Unicode11Addon();
      term.loadAddon(fitAddon);
      term.loadAddon(searchAddon);
      term.loadAddon(linksAddon);
      term.loadAddon(unicodeAddon);
      term.unicode.activeVersion = '11';

      term.open(container);
      try {
        const webgl = new WebglAddon();
        webgl.onContextLoss(() => {
          try {
            webgl.dispose();
          } catch {
            // 忽略 WebGL 上下文丢失后的释放异常
          }
          webglRef.current = null;
        });
        term.loadAddon(webgl);
        webglRef.current = webgl;
      } catch {
        // 自动回落 DOM 渲染器
        webglRef.current = null;
      }
      termRef.current = term;
      fitRef.current = fitAddon;
      searchRef.current = searchAddon;

      const helper = term.textarea;
      const onNativePaste = (ev: ClipboardEvent) => {
        const text = ev.clipboardData?.getData('text/plain');
        if (typeof text !== 'string' || !text) return;
        if (hasMultilinePaste(text)) {
          ev.preventDefault();
          ev.stopImmediatePropagation();
          handleIncomingPaste(text);
        }
      };
      if (helper) {
        helper.setAttribute('autocapitalize', 'off');
        helper.setAttribute('autocorrect', 'off');
        helper.setAttribute('autocomplete', 'off');
        helper.setAttribute('spellcheck', 'false');
        helper.setAttribute('data-gramm', 'false');
        helper.setAttribute('enterkeyhint', 'send');
        helper.classList.add('hm-webssh-helper-textarea');
        helper.addEventListener('paste', onNativePaste, true);
      }

      term.attachCustomKeyEventHandler((ev) => {
        if (ev.type !== 'keydown') return true;
        const mod = ev.metaKey || ev.ctrlKey;
        if (mod && ev.key.toLowerCase() === 'f') {
          ev.preventDefault();
          setSearchOpen(true);
          window.setTimeout(() => {
            searchInputRef.current?.focus();
            searchInputRef.current?.select();
          }, 30);
          return false;
        }
        if ((ev.metaKey || (ev.ctrlKey && ev.shiftKey)) && ev.key.toLowerCase() === 'c') {
          if (term.hasSelection()) {
            ev.preventDefault();
            void copyCurrentSelection();
            return false;
          }
        }
        return true;
      });

      const dataDisp = term.onData((raw) => {
        resetSubRowScroll();
        const cm = ctrlModeRef.current;
        const am = altModeRef.current;
        const mapped = applyTerminalModifiers(raw, cm !== 'off', am !== 'off');
        if (cm === 'once') setCtrlMode('off');
        if (am === 'once') setAltMode('off');
        sendRaw(mapped);
      });

      const binDisp = term.onBinary((raw) => {
        const bytes = new Uint8Array(raw.length);
        for (let i = 0; i < raw.length; i++) {
          bytes[i] = raw.charCodeAt(i) & 0xff;
        }
        const rtc = rtcRef.current;
        if (rtc && rtc.isOpen()) {
          rtc.sendInput(bytes);
          return;
        }
        const ws = wsRef.current;
        if (ws && ws.readyState === WebSocket.OPEN) {
          ws.send(encodeWSInputFrame(bytes));
        }
      });

      // 直通像素滚动与亚行（sub-row）GPU 跟手偏移：
      // 1) 关闭 smoothScrollDuration 后，高刷触摸板不再每帧重置 90ms 缓动起点；
      // 2) 绕过 xterm 默认 scrollTop -> 异步 DOM scroll 事件往返，当帧同步推进 viewportY；
      // 3) 锁定逻辑滚动坐标与 onRender 已提交行号的相位差，消除跨行瞬间的单帧抖动。
      const screenEl = container.querySelector<HTMLElement>('.xterm-screen');
      const viewportEl = container.querySelector<HTMLElement>('.xterm-viewport');
      let cachedRowH = Math.max(13, fontSizeRef.current * 1.24);
      let cachedRowFontSize = fontSizeRef.current;
      let wheelAccumPx = 0;
      let renderedViewportY = term.buffer.active.viewportY;
      let subRowActive = false;
      let applyingDirectScroll = false;
      let ignoreViewportScrollUntil = 0;
      let wheelSnapTimer: number | null = null;
      let wheelClearTimer: number | null = null;

      const refreshRowHeight = () => {
        cachedRowFontSize = fontSizeRef.current;
        if (screenEl && term.rows > 0 && screenEl.clientHeight > 0) {
          cachedRowH = Math.max(10, screenEl.clientHeight / term.rows);
          return;
        }
        cachedRowH = Math.max(13, fontSizeRef.current * 1.24);
      };
      refreshRowHeight();

      const clearSubRowTimers = () => {
        if (wheelSnapTimer !== null) {
          window.clearTimeout(wheelSnapTimer);
          wheelSnapTimer = null;
        }
        if (wheelClearTimer !== null) {
          window.clearTimeout(wheelClearTimer);
          wheelClearTimer = null;
        }
      };

      const resetSubRowScroll = () => {
        clearSubRowTimers();
        wheelAccumPx = 0;
        renderedViewportY = term.buffer.active.viewportY;
        if (!subRowActive) return;
        subRowActive = false;
        if (screenEl) {
          screenEl.style.transition = '';
          screenEl.style.transform = '';
          screenEl.style.willChange = '';
        }
      };

      const syncSubRowTransform = () => {
        if (!screenEl || !subRowActive) return;
        const buf = term.buffer.active;
        if (buf.type === 'alternate' || buf.baseY <= 0) {
          resetSubRowScroll();
          return;
        }
        const logicalY = buf.viewportY * cachedRowH + wheelAccumPx;
        const renderedY = renderedViewportY * cachedRowH;
        const maxOffset = cachedRowH * 0.85;
        const rawOffset = renderedY - logicalY;
        const clamped = Math.max(-maxOffset, Math.min(maxOffset, rawOffset));
        const tx = Math.abs(clamped) < 0.25 ? '0' : clamped.toFixed(2);
        screenEl.style.willChange = 'transform';
        screenEl.style.transition = 'none';
        screenEl.style.transform = `translate3d(0, ${tx}px, 0)`;
      };

      const scheduleSubRowSnap = () => {
        clearSubRowTimers();
        if (!subRowActive || !screenEl) return;
        wheelSnapTimer = window.setTimeout(() => {
          wheelSnapTimer = null;
          wheelAccumPx = 0;
          if (!subRowActive || !screenEl) return;
          screenEl.style.transition = 'transform 70ms ease-out';
          screenEl.style.transform = 'translate3d(0, 0, 0)';
          wheelClearTimer = window.setTimeout(() => {
            wheelClearTimer = null;
            subRowActive = false;
            screenEl.style.transition = '';
            screenEl.style.transform = '';
            screenEl.style.willChange = '';
          }, 75);
        }, 90);
      };

      const clampWheelAccum = () => {
        const buf = term.buffer.active;
        if (buf.viewportY <= 0 && wheelAccumPx < 0) wheelAccumPx = 0;
        if (buf.viewportY >= buf.baseY && wheelAccumPx > 0) wheelAccumPx = 0;
      };

      const applyPixelScroll = (pxDelta: number, allowSubRow: boolean) => {
        if (!Number.isFinite(pxDelta) || pxDelta === 0) return;
        if (cachedRowFontSize !== fontSizeRef.current) {
          refreshRowHeight();
        }
        const rowH = cachedRowH;
        wheelAccumPx += pxDelta;
        clampWheelAccum();
        const lines = allowSubRow ? Math.round(wheelAccumPx / rowH) : Math.trunc(wheelAccumPx / rowH);
        if (lines !== 0) {
          wheelAccumPx -= lines * rowH;
          applyingDirectScroll = true;
          ignoreViewportScrollUntil = performance.now() + 100;
          try {
            term.scrollLines(lines);
          } finally {
            applyingDirectScroll = false;
          }
          clampWheelAccum();
          updateScrollFlag();
        }
        if (
          allowSubRow &&
          screenEl &&
          (subRowActive || wheelAccumPx !== 0 || renderedViewportY !== term.buffer.active.viewportY)
        ) {
          clearSubRowTimers();
          subRowActive = true;
          syncSubRowTransform();
          scheduleSubRowSnap();
        } else {
          const remain = wheelAccumPx;
          resetSubRowScroll();
          wheelAccumPx = remain;
        }
      };

      term.attachCustomWheelEventHandler((ev) => {
        // 放行触摸板双指捏合缩放与横向滚动
        if (ev.ctrlKey || ev.metaKey) return true;
        if (ev.deltaY === 0 || Math.abs(ev.deltaX) > Math.abs(ev.deltaY)) return true;
        const buf = term.buffer.active;
        // 备用缓冲（vim/less/htop/tmux）及应用开启鼠标追踪协议时交回 xterm 原生处理
        if (buf.type === 'alternate' || term.modes.mouseTrackingMode !== 'none' || buf.baseY <= 0) {
          resetSubRowScroll();
          return true;
        }
        if (cachedRowFontSize !== fontSizeRef.current) {
          refreshRowHeight();
        }
        let pxDelta = ev.deltaY;
        if (ev.deltaMode === WheelEvent.DOM_DELTA_LINE) {
          pxDelta = ev.deltaY * cachedRowH;
        } else if (ev.deltaMode === WheelEvent.DOM_DELTA_PAGE) {
          pxDelta = ev.deltaY * cachedRowH * Math.max(1, term.rows);
        }
        if (ev.altKey) {
          pxDelta *= 4;
        }
        cancelMomentum();
        applyPixelScroll(pxDelta, ev.deltaMode === WheelEvent.DOM_DELTA_PIXEL);
        if (ev.cancelable) {
          ev.preventDefault();
        }
        return false;
      });

      const onContainerPointerDown = () => {
        resetSubRowScroll();
      };
      const onViewportNativeScroll = () => {
        if (performance.now() > ignoreViewportScrollUntil) {
          resetSubRowScroll();
        }
      };
      container.addEventListener('pointerdown', onContainerPointerDown, { passive: true });
      viewportEl?.addEventListener('scroll', onViewportNativeScroll, { passive: true });

      let scrollFlagRaf: number | null = null;
      const syncScrollFlag = () => {
        scrollFlagRaf = null;
        const buf = term.buffer.active;
        const next = buf.type !== 'alternate' && buf.baseY - buf.viewportY > 2;
        if (next !== scrolledUpRef.current) {
          scrolledUpRef.current = next;
          setScrolledUp(next);
        }
      };
      const updateScrollFlag = () => {
        if (scrollFlagRaf !== null) return;
        scrollFlagRaf = requestAnimationFrame(syncScrollFlag);
      };
      const scrollDisp = term.onScroll(() => {
        if (!applyingDirectScroll) {
          resetSubRowScroll();
        }
        updateScrollFlag();
      });
      const renderDisp = term.onRender(() => {
        renderedViewportY = term.buffer.active.viewportY;
        if (subRowActive) {
          syncSubRowTransform();
        }
      });
      const resizeDisp = term.onResize(() => {
        refreshRowHeight();
        resetSubRowScroll();
      });
      const bufferChangeDisp = term.buffer.onBufferChange(() => {
        resetSubRowScroll();
      });
      const writeDisp = term.onWriteParsed(updateScrollFlag);
      const selDisp = term.onSelectionChange(() => {
        const hasSel = term.hasSelection();
        if (hasSel) {
          resetSubRowScroll();
        }
        setHasSelection(hasSel);
      });

      // 触控手势：双指捏合精准缩放终端字号；单指上下滑动顺滑回看历史（带惯性）
      let pinchStartDist = 0;
      let pinchStartSize = fontSizeRef.current;
      let isPinching = false;
      let isPanning = false;
      let touchStartX = 0;
      let touchStartY = 0;
      let lastTouchY = 0;
      let lastTouchTime = 0;
      let accumPx = 0;
      let velocityPxPerMs = 0;
      let momentumRaf: number | null = null;

      const cancelMomentum = () => {
        if (momentumRaf !== null) {
          cancelAnimationFrame(momentumRaf);
          momentumRaf = null;
        }
      };

      const applyVerticalScroll = (deltaY: number) => {
        if (term.buffer.active.type === 'alternate') {
          const lineH = cachedRowH;
          accumPx += deltaY;
          const lines = Math.trunc(accumPx / lineH);
          if (lines === 0) return;
          accumPx -= lines * lineH;
          const steps = Math.min(5, Math.abs(lines));
          const seq = lines > 0 ? '\x1b[A' : '\x1b[B';
          sendRaw(seq.repeat(steps));
          return;
        }
        // 手指向上滑 (deltaY < 0) 查看更下方的新内容，复用直通亚行跟手滚动
        applyPixelScroll(-deltaY, true);
      };

      const onTouchStart = (ev: TouchEvent) => {
        cancelMomentum();
        resetSubRowScroll();
        if (ev.touches.length === 2) {
          isPinching = true;
          isPanning = false;
          pinchStartDist = getTouchDistance(ev.touches[0], ev.touches[1]);
          pinchStartSize = fontSizeRef.current;
          return;
        }
        if (ev.touches.length === 1) {
          isPinching = false;
          isPanning = false;
          touchStartX = ev.touches[0].clientX;
          touchStartY = ev.touches[0].clientY;
          lastTouchY = touchStartY;
          lastTouchTime = performance.now();
          accumPx = 0;
          velocityPxPerMs = 0;
        }
      };

      const onTouchMove = (ev: TouchEvent) => {
        if (isPinching && ev.touches.length === 2 && pinchStartDist > 12) {
          ev.preventDefault();
          const dist = getTouchDistance(ev.touches[0], ev.touches[1]);
          const next = clampTerminalFontSize(pinchStartSize * (dist / pinchStartDist));
          if (next !== fontSizeRef.current) {
            fontSizeRef.current = next;
            onFontSizeChangeRef.current(next);
          }
          showZoomHud(next);
          return;
        }
        if (ev.touches.length === 1 && !isPinching) {
          const curX = ev.touches[0].clientX;
          const curY = ev.touches[0].clientY;
          const now = performance.now();
          if (!isPanning) {
            const dx = Math.abs(curX - touchStartX);
            const dy = Math.abs(curY - touchStartY);
            if (dy > 8 && dy >= dx) {
              isPanning = true;
            }
          }
          if (isPanning) {
            ev.preventDefault();
            const dy = curY - lastTouchY;
            const dt = Math.max(4, now - lastTouchTime);
            velocityPxPerMs = velocityPxPerMs * 0.65 + (dy / dt) * 0.35;
            lastTouchY = curY;
            lastTouchTime = now;
            applyVerticalScroll(dy);
          }
        }
      };

      const onTouchEnd = (ev: TouchEvent) => {
        if (isPinching) {
          if (ev.touches.length < 2) {
            isPinching = false;
            requestAnimationFrame(() => doFit());
          }
          return;
        }
        if (isPanning && ev.touches.length === 0) {
          isPanning = false;
          if (term.buffer.active.type !== 'alternate' && Math.abs(velocityPxPerMs) > 0.18) {
            let v = Math.max(-3.2, Math.min(3.2, velocityPxPerMs));
            let prevT = performance.now();
            const step = (t: number) => {
              const dt = Math.min(32, Math.max(4, t - prevT));
              prevT = t;
              applyVerticalScroll(v * dt);
              v *= Math.pow(0.92, dt / 16);
              if (Math.abs(v) > 0.04) {
                momentumRaf = requestAnimationFrame(step);
              } else {
                momentumRaf = null;
                scheduleSubRowSnap();
              }
            };
            momentumRaf = requestAnimationFrame(step);
          } else {
            scheduleSubRowSnap();
          }
          return;
        }
      };

      const onTouchCancel = () => {
        cancelMomentum();
        resetSubRowScroll();
      };

      container.addEventListener('touchstart', onTouchStart, { passive: true });
      container.addEventListener('touchmove', onTouchMove, { passive: false });
      container.addEventListener('touchend', onTouchEnd, { passive: true });
      container.addEventListener('touchcancel', onTouchCancel, { passive: true });

      let fitRaf: number | null = null;
      const scheduleFit = () => {
        if (fitRaf !== null) cancelAnimationFrame(fitRaf);
        fitRaf = requestAnimationFrame(() => {
          fitRaf = null;
          doFit();
          refreshRowHeight();
        });
      };
      const ro = new ResizeObserver(scheduleFit);
      ro.observe(container);
      scheduleFit();

      return () => {
        mountedRef.current = false;
        cancelMomentum();
        resetSubRowScroll();
        if (fitRaf !== null) cancelAnimationFrame(fitRaf);
        if (scrollFlagRaf !== null) cancelAnimationFrame(scrollFlagRaf);
        if (zoomHudTimerRef.current !== null) {
          window.clearTimeout(zoomHudTimerRef.current);
          zoomHudTimerRef.current = null;
        }
        ro.disconnect();
        container.removeEventListener('pointerdown', onContainerPointerDown);
        viewportEl?.removeEventListener('scroll', onViewportNativeScroll);
        container.removeEventListener('touchstart', onTouchStart);
        container.removeEventListener('touchmove', onTouchMove);
        container.removeEventListener('touchend', onTouchEnd);
        container.removeEventListener('touchcancel', onTouchCancel);
        if (helper) {
          helper.removeEventListener('paste', onNativePaste, true);
        }
        dataDisp.dispose();
        binDisp.dispose();
        scrollDisp.dispose();
        renderDisp.dispose();
        resizeDisp.dispose();
        bufferChangeDisp.dispose();
        writeDisp.dispose();
        selDisp.dispose();
        if (webglRef.current) {
          try {
            webglRef.current.dispose();
          } catch {
            // 忽略 WebGL 上下文已丢失导致的释放异常
          }
          webglRef.current = null;
        }
        term.dispose();
        termRef.current = null;
        fitRef.current = null;
        searchRef.current = null;
      };
      // 仅在组件生命周期创建一次 xterm 实例，主题与字号由独立 effect 增量更新
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, []);

    useEffect(() => {
      const term = termRef.current;
      if (!term) return;
      term.options.theme = theme.xterm;
    }, [theme]);

    useEffect(() => {
      const term = termRef.current;
      if (!term) return;
      if (term.options.fontSize !== fontSize) {
        term.options.fontSize = fontSize;
        requestAnimationFrame(() => doFit());
      }
    }, [fontSize, doFit]);

    useEffect(() => {
      if (!active || !visible) return;
      const id = requestAnimationFrame(() => {
        doFit();
        if (!showMobileToolbar) {
          termRef.current?.focus();
        }
      });
      return () => cancelAnimationFrame(id);
    }, [active, visible, keyboardOpen, composerOpen, showMobileToolbar, doFit]);

    // 绑定终端传输通道：优先使用 WebRTC DataChannel 直连，失败/超时自动无缝回退至面板 WSS 中转（支持 after_seq 断线续传）
    useEffect(() => {
      if (!sessionId) {
        setConnectingHint('');
        switchToRelayFnRef.current = null;
        retryWebRTCFnRef.current = null;
        return;
      }
      let disposed = false;
      let terminalEnded = false;
      let activeMode: 'webrtc' | 'relay' = 'relay';
      let attempt = 0;
      let reconnectTimer: number | null = null;
      let pingTimer: number | null = null;
      let readyFallbackTimer: number | null = null;
      let fallbackInFlight: Promise<void> | null = null;
      let pendingChunks: Uint8Array[] = [];
      let pendingBytes = 0;
      let inFlightBytes = 0;
      let flushRaf: number | null = null;
      let flushTimer: number | null = null;
      let droppedSinceLastFlush = false;

      lastSeqRef.current = '0';
      lastPingSentRef.current = 0;
      lastPingTsRef.current = 0;
      lastWsRttRef.current = null;
      scrolledUpRef.current = false;
      setScrolledUp(false);
      setConnectingHint('');
      termRef.current?.reset();

      const cancelFlush = () => {
        if (flushRaf !== null) {
          cancelAnimationFrame(flushRaf);
          flushRaf = null;
        }
        if (flushTimer !== null) {
          window.clearTimeout(flushTimer);
          flushTimer = null;
        }
      };

      const resetWriteQueue = () => {
        cancelFlush();
        pendingChunks = [];
        pendingBytes = 0;
        inFlightBytes = 0;
        droppedSinceLastFlush = false;
      };

      const flushOutput = () => {
        cancelFlush();
        if (disposed || (pendingChunks.length === 0 && !droppedSinceLastFlush)) return;
        const term = termRef.current;
        if (!term) {
          pendingChunks = [];
          pendingBytes = 0;
          droppedSinceLastFlush = false;
          return;
        }
        const chunks = pendingChunks;
        const includeNotice = droppedSinceLastFlush;
        const totalBytes = pendingBytes + (includeNotice ? DROPPED_FRAMES_NOTICE.byteLength : 0);
        pendingChunks = [];
        pendingBytes = 0;
        droppedSinceLastFlush = false;

        let merged: Uint8Array;
        if (!includeNotice && chunks.length === 1) {
          merged = chunks[0];
        } else {
          merged = new Uint8Array(totalBytes);
          let offset = 0;
          if (includeNotice) {
            merged.set(DROPPED_FRAMES_NOTICE, 0);
            offset += DROPPED_FRAMES_NOTICE.byteLength;
          }
          for (let i = 0; i < chunks.length; i++) {
            const chunk = chunks[i];
            merged.set(chunk, offset);
            offset += chunk.byteLength;
          }
        }

        const writtenBytes = merged.byteLength;
        inFlightBytes += writtenBytes;
        term.write(merged, () => {
          inFlightBytes = Math.max(0, inFlightBytes - writtenBytes);
        });
      };

      const scheduleFlush = () => {
        if (flushRaf !== null || flushTimer !== null) return;
        if (typeof document !== 'undefined' && document.hidden) {
          flushTimer = window.setTimeout(flushOutput, 32);
        } else {
          flushRaf = requestAnimationFrame(flushOutput);
        }
      };

      const enqueueOutput = (chunk: Uint8Array) => {
        if (chunk.byteLength === 0) return;
        pendingChunks.push(chunk);
        pendingBytes += chunk.byteLength;

        if (pendingBytes + inFlightBytes > MAX_QUEUED_OUTPUT_BYTES && pendingChunks.length > 1) {
          const budget = Math.max(IMMEDIATE_FLUSH_BYTES, MAX_QUEUED_OUTPUT_BYTES - inFlightBytes);
          while (pendingChunks.length > 1 && pendingBytes > budget) {
            const removed = pendingChunks.shift()!;
            pendingBytes -= removed.byteLength;
            droppedSinceLastFlush = true;
          }
        }

        if (pendingBytes >= IMMEDIATE_FLUSH_BYTES && inFlightBytes < MAX_QUEUED_OUTPUT_BYTES) {
          flushOutput();
          return;
        }

        scheduleFlush();
      };

      const clearTimers = () => {
        if (reconnectTimer !== null) {
          window.clearTimeout(reconnectTimer);
          reconnectTimer = null;
        }
        if (pingTimer !== null) {
          window.clearInterval(pingTimer);
          pingTimer = null;
        }
        if (readyFallbackTimer !== null) {
          window.clearTimeout(readyFallbackTimer);
          readyFallbackTimer = null;
        }
      };

      const closeCurrentWS = () => {
        if (reconnectTimer !== null) {
          window.clearTimeout(reconnectTimer);
          reconnectTimer = null;
        }
        if (pingTimer !== null) {
          window.clearInterval(pingTimer);
          pingTimer = null;
        }
        const cur = wsRef.current;
        wsRef.current = null;
        if (cur && (cur.readyState === WebSocket.OPEN || cur.readyState === WebSocket.CONNECTING)) {
          cur.close(1000, 'detach');
        }
      };

      const closeCurrentRTC = () => {
        if (readyFallbackTimer !== null) {
          window.clearTimeout(readyFallbackTimer);
          readyFallbackTimer = null;
        }
        const cur = rtcRef.current;
        rtcRef.current = null;
        if (cur) {
          cur.close();
          onRTCTransportChangeRef.current?.(null);
        }
      };

      const sendWSPing = (ws: WebSocket) => {
        if (ws.readyState !== WebSocket.OPEN) return;
        const nowMs = Date.now();
        lastPingTsRef.current = nowMs;
        lastPingSentRef.current = performance.now();
        ws.send(encodeWSPingFrame(nowMs));
      };

      const connectWebSocket = () => {
        if (disposed || terminalEnded) return;
        activeMode = 'relay';
        closeCurrentRTC();
        closeCurrentWS();
        const url = buildWebSSHWebSocketURL(sessionId, lastSeqRef.current);
        onStatusChangeRef.current({
          status: attempt === 0 ? 'connecting' : 'reconnecting',
          error: undefined,
        });
        const ws = new WebSocket(url);
        ws.binaryType = 'arraybuffer';
        wsRef.current = ws;

        ws.onopen = () => {
          if (disposed || wsRef.current !== ws || activeMode !== 'relay') {
            ws.close();
            return;
          }
          attempt = 0;
          setConnectingHint('');
          onStatusChangeRef.current({ status: 'connected', error: undefined });
          onTransportStatsRef.current?.({
            transport: 'relay',
            candidateKind: 'unknown',
          });
          requestAnimationFrame(() => {
            doFit();
            sendResize();
          });
          sendWSPing(ws);
          pingTimer = window.setInterval(() => {
            sendWSPing(ws);
          }, 22000);
        };

        ws.onmessage = (ev) => {
          if (disposed || wsRef.current !== ws) return;
          if (!(ev.data instanceof ArrayBuffer)) return;
          const frame = decodeWSFrame(ev.data);
          if (frame.kind === 'data') {
            lastSeqRef.current = frame.endSeq;
            enqueueOutput(frame.data);
            return;
          }
          if (frame.kind === 'control') {
            const t = frame.payload.type;
            if (t === 'pong') {
              let wsRttMs: number | null = null;
              const echoTs = frame.payload.echo_ts;
              if (typeof echoTs === 'number' && Number.isFinite(echoTs)) {
                if (lastPingTsRef.current > 0 && echoTs === lastPingTsRef.current && lastPingSentRef.current > 0) {
                  wsRttMs = Math.max(1, Math.round(performance.now() - lastPingSentRef.current));
                } else if (echoTs > 0) {
                  wsRttMs = Math.max(1, Math.round(Date.now() - echoTs));
                }
              } else if (lastPingSentRef.current > 0) {
                wsRttMs = Math.max(1, Math.round(performance.now() - lastPingSentRef.current));
              }
              const rawUpstream = frame.payload.upstream_rtt_ms;
              const upstreamRttMs =
                typeof rawUpstream === 'number' && Number.isFinite(rawUpstream) && rawUpstream >= 0
                  ? Math.round(rawUpstream)
                  : null;
              if (wsRttMs !== null) {
                lastPingSentRef.current = 0;
                lastPingTsRef.current = 0;
                lastWsRttRef.current = wsRttMs;
                const totalRtt = upstreamRttMs !== null ? wsRttMs + upstreamRttMs : wsRttMs;
                onStatusChangeRef.current({ rttMs: totalRtt });
                onTransportStatsRef.current?.({
                  transport: 'relay',
                  candidateKind: 'unknown',
                  rttMs: totalRtt,
                  wsRttMs,
                  upstreamRttMs,
                });
              } else if (upstreamRttMs !== null && lastWsRttRef.current !== null) {
                const totalRtt = lastWsRttRef.current + upstreamRttMs;
                onStatusChangeRef.current({ rttMs: totalRtt });
                onTransportStatsRef.current?.({
                  transport: 'relay',
                  candidateKind: 'unknown',
                  rttMs: totalRtt,
                  wsRttMs: lastWsRttRef.current,
                  upstreamRttMs,
                });
              }
            } else if (t === 'ready') {
              if (frame.payload.closed) {
                terminalEnded = true;
                onStatusChangeRef.current({ status: 'closed' });
              }
            } else if (t === 'exit') {
              flushOutput();
              terminalEnded = true;
              const code = typeof frame.payload.exit_code === 'number' ? frame.payload.exit_code : null;
              const reason = typeof frame.payload.reason === 'string' ? frame.payload.reason : '';
              onStatusChangeRef.current({
                status: 'closed',
                exitCode: code,
                closeReason: reason,
              });
            } else if (t === 'superseded') {
              flushOutput();
              terminalEnded = true;
              onStatusChangeRef.current({
                status: 'closed',
                closeReason: '会话已在其他连接中接管',
              });
            } else if (t === 'error' && typeof frame.payload.message === 'string') {
              onStatusChangeRef.current({ error: frame.payload.message });
            }
          }
        };

        ws.onclose = () => {
          if (wsRef.current === ws) {
            wsRef.current = null;
          }
          if (pingTimer !== null) {
            window.clearInterval(pingTimer);
            pingTimer = null;
          }
          if (disposed || terminalEnded || activeMode !== 'relay') return;
          attempt += 1;
          const delay = Math.min(5000, [700, 1400, 2600, 4000, 5000][Math.min(attempt - 1, 4)]);
          onStatusChangeRef.current({ status: 'reconnecting' });
          if (attempt >= 2) {
            apiFetch<WebSSHSessionInfo>(`/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}`, {
              cacheTtlMs: 0,
            })
              .then((info) => {
                if (disposed || terminalEnded || activeMode !== 'relay' || activeSessionIdRef.current !== sessionId) return;
                if (info?.closed) {
                  terminalEnded = true;
                  onStatusChangeRef.current({
                    status: 'closed',
                    exitCode: typeof info.exit_code === 'number' ? info.exit_code : null,
                    closeReason: info.close_error || '会话已结束',
                  });
                }
              })
              .catch(() => {
                if (disposed || terminalEnded || activeMode !== 'relay' || activeSessionIdRef.current !== sessionId) return;
                terminalEnded = true;
                onStatusChangeRef.current({
                  status: 'closed',
                  closeReason: '连接已失效或已关闭',
                });
              });
          }
          reconnectTimer = window.setTimeout(connectWebSocket, delay);
        };
      };

      const fallbackToRelay = (
        reason: string,
        terminalNotice: string,
        hintText = '直连未通，正在切换面板中转…'
      ): Promise<void> => {
        if (disposed || terminalEnded) return Promise.resolve();
        if (fallbackInFlight) return fallbackInFlight;
        activeMode = 'relay';
        closeCurrentRTC();
        closeCurrentWS();
        setConnectingHint(hintText);
        onStatusChangeRef.current({ status: 'connecting', error: undefined, rttMs: null });

        const run = (async () => {
          if (sessionRef.current?.transport_mode !== 'relay') {
            const term = termRef.current;
            const cols = term?.cols && term.cols > 0 ? term.cols : sessionRef.current?.cols || 100;
            const rows = term?.rows && term.rows > 0 ? term.rows : sessionRef.current?.rows || 32;
            const termName = sessionRef.current?.term || 'xterm-256color';
            const nextSession = await apiFetch<WebSSHSessionInfo>(
              `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/fallback`,
              {
                method: 'POST',
                credentials: 'include',
                body: JSON.stringify({ reason, cols, rows, term: termName }),
              }
            );
            if (disposed || terminalEnded || activeSessionIdRef.current !== sessionId) return;
            sessionRef.current = nextSession;
            onSessionUpdatedRef.current?.(nextSession);
          }
          if (disposed || terminalEnded || activeSessionIdRef.current !== sessionId) return;
          lastSeqRef.current = '0';
          lastPingSentRef.current = 0;
          lastPingTsRef.current = 0;
          lastWsRttRef.current = null;
          onTransportStatsRef.current?.({
            transport: 'relay',
            candidateKind: 'unknown',
            remoteAddr: undefined,
            protocol: undefined,
            rttMs: null,
            wsRttMs: null,
            upstreamRttMs: null,
          });
          if (terminalNotice) {
            enqueueOutput(terminalTextEncoder.encode(terminalNotice));
          }
          attempt = 0;
          connectWebSocket();
        })()
          .catch((err: any) => {
            if (disposed || terminalEnded || activeSessionIdRef.current !== sessionId) return;
            setConnectingHint('');
            onStatusChangeRef.current({
              status: 'error',
              error: err?.message || '直连未通且切换面板中转失败，请确认节点与控制面网络连通后重试',
            });
          })
          .finally(() => {
            fallbackInFlight = null;
          });

        fallbackInFlight = run;
        return run;
      };

      const connectWebRTC = async (manualRetry = false): Promise<void> => {
        if (disposed || terminalEnded) return;
        const wasRelay = sessionRef.current?.transport_mode === 'relay';
        if (!isWebRTCDataChannelSupported()) {
          if (manualRetry) {
            notify.info('当前浏览器不支持 WebRTC 直连');
            return;
          }
          await fallbackToRelay(
            'webrtc_unsupported',
            '\x1b[90m[直连未通，已自动切换为面板中转]\x1b[0m\r\n'
          );
          return;
        }
        activeMode = 'webrtc';
        closeCurrentWS();
        closeCurrentRTC();
        const curSession = sessionRef.current;
        const term = termRef.current;
        const cols = term?.cols && term.cols > 0 ? term.cols : curSession?.cols || 100;
        const rows = term?.rows && term.rows > 0 ? term.rows : curSession?.rows || 32;

        setConnectingHint('正在建立 WebRTC 直连…');
        onStatusChangeRef.current({ status: 'connecting', error: undefined, rttMs: null });

        const rtc = new WebSSHRTCTransport();
        rtcRef.current = rtc;
        let markedConnected = false;

        const patchHostKeyFP = (fp?: string) => {
          if (!fp || !sessionRef.current) return;
          if (sessionRef.current.host_key_fp === fp && sessionRef.current.transport_mode === 'webrtc') return;
          const patched: WebSSHSessionInfo = {
            ...sessionRef.current,
            host_key_fp: fp,
            transport_mode: 'webrtc',
          };
          sessionRef.current = patched;
          onSessionUpdatedRef.current?.(patched);
        };

        const markConnected = (payload?: Record<string, any>) => {
          if (disposed || terminalEnded || rtcRef.current !== rtc) return;
          if (readyFallbackTimer !== null) {
            window.clearTimeout(readyFallbackTimer);
            readyFallbackTimer = null;
          }
          if (payload?.closed) {
            terminalEnded = true;
            setConnectingHint('');
            closeCurrentRTC();
            onStatusChangeRef.current({ status: 'closed' });
            return;
          }
          if (typeof payload?.host_key_fp === 'string' && payload.host_key_fp) {
            patchHostKeyFP(payload.host_key_fp);
          } else if (sessionRef.current && sessionRef.current.transport_mode !== 'webrtc') {
            const patched: WebSSHSessionInfo = { ...sessionRef.current, transport_mode: 'webrtc' };
            sessionRef.current = patched;
            onSessionUpdatedRef.current?.(patched);
          }
          if (markedConnected) return;
          markedConnected = true;
          setConnectingHint('');
          onStatusChangeRef.current({ status: 'connected', error: undefined });
          onTransportStatsRef.current?.(rtc.getStatsInfo());
          onRTCTransportChangeRef.current?.(rtc);
          if (manualRetry) {
            enqueueOutput(terminalTextEncoder.encode('\r\n\x1b[90m[已切换为 WebRTC 直连]\x1b[0m\r\n'));
          }
          requestAnimationFrame(() => {
            doFit();
            sendResize();
          });
        };

        try {
          const res = await rtc.connect({
            sessionId,
            stunServers: curSession?.stun_servers,
            cols,
            rows,
            term: curSession?.term || 'xterm-256color',
            timeoutMs: 3800,
            onData: (data, endSeq) => {
              if (disposed || rtcRef.current !== rtc) return;
              lastSeqRef.current = endSeq;
              if (!markedConnected) {
                markConnected();
              }
              enqueueOutput(data);
            },
            onReady: (payload) => {
              markConnected(payload);
            },
            onPong: (rttMs) => {
              if (disposed || rtcRef.current !== rtc) return;
              onStatusChangeRef.current({ rttMs });
            },
            onStats: (stats) => {
              if (disposed || rtcRef.current !== rtc) return;
              onTransportStatsRef.current?.(stats);
            },
            onExit: (code, reason) => {
              if (disposed || rtcRef.current !== rtc) return;
              flushOutput();
              terminalEnded = true;
              setConnectingHint('');
              closeCurrentRTC();
              onStatusChangeRef.current({
                status: 'closed',
                exitCode: code,
                closeReason: reason,
              });
            },
            onError: (message) => {
              if (disposed || rtcRef.current !== rtc) return;
              onStatusChangeRef.current({ error: message });
            },
            onDisconnected: (reason) => {
              if (disposed || terminalEnded || rtcRef.current !== rtc || activeMode !== 'webrtc') return;
              flushOutput();
              void fallbackToRelay(
                reason || 'rtc_disconnected',
                '\r\n\x1b[90m[直连已中断，已自动切换为面板中转]\x1b[0m\r\n',
                '直连已中断，正在切换面板中转…'
              );
            },
          });
          if (disposed || terminalEnded || rtcRef.current !== rtc) {
            rtc.close();
            return;
          }
          if (res.hostKeyFP) {
            patchHostKeyFP(res.hostKeyFP);
          }
          if (!markedConnected) {
            readyFallbackTimer = window.setTimeout(() => {
              readyFallbackTimer = null;
              markConnected();
            }, 500);
          }
        } catch (err: any) {
          if (disposed || terminalEnded) {
            rtc.close();
            return;
          }
          if (rtcRef.current === rtc) {
            closeCurrentRTC();
          } else {
            rtc.close();
          }
          if (manualRetry && wasRelay) {
            setConnectingHint('');
            notify.info('P2P 直连暂不可用', err?.message || '已保持面板中转连接');
            attempt = 0;
            connectWebSocket();
            return;
          }
          const reason = err instanceof Error && err.message ? err.message : 'webrtc_connect_failed';
          await fallbackToRelay(
            reason,
            '\x1b[90m[直连未通，已自动切换为面板中转]\x1b[0m\r\n'
          );
        }
      };

      switchToRelayFnRef.current = async () => {
        if (disposed || terminalEnded || activeMode === 'relay') return;
        await fallbackToRelay(
          'manual_switch',
          '\r\n\x1b[90m[已切换为面板中转]\x1b[0m\r\n',
          '正在切换为面板中转…'
        );
      };

      retryWebRTCFnRef.current = async () => {
        if (disposed || terminalEnded) return;
        if (!sessionRef.current?.webrtc_supported && sessionRef.current?.transport_mode !== 'webrtc') {
          notify.info('当前节点暂不支持 WebRTC 直连');
          return;
        }
        await connectWebRTC(true);
      };

      const triggerImmediateReconnect = () => {
        if (disposed || terminalEnded || activeMode !== 'relay') return;
        if (typeof document !== 'undefined' && document.hidden) return;
        const cur = wsRef.current;
        if (!cur || cur.readyState === WebSocket.CLOSED) {
          attempt = 0;
          connectWebSocket();
        }
      };

      const handleVisibilityChange = () => {
        if (disposed) return;
        if (typeof document !== 'undefined' && document.hidden) {
          if (flushRaf !== null) {
            cancelAnimationFrame(flushRaf);
            flushRaf = null;
            flushTimer = window.setTimeout(flushOutput, 32);
          }
          return;
        }
        if (pendingBytes > 0 || droppedSinceLastFlush) {
          scheduleFlush();
        }
        triggerImmediateReconnect();
      };

      if (sessionRef.current?.transport_mode === 'webrtc') {
        void connectWebRTC(false);
      } else {
        connectWebSocket();
      }
      document.addEventListener('visibilitychange', handleVisibilityChange);
      window.addEventListener('online', triggerImmediateReconnect);

      return () => {
        disposed = true;
        switchToRelayFnRef.current = null;
        retryWebRTCFnRef.current = null;
        clearTimers();
        resetWriteQueue();
        document.removeEventListener('visibilitychange', handleVisibilityChange);
        window.removeEventListener('online', triggerImmediateReconnect);
        closeCurrentRTC();
        closeCurrentWS();
      };
    }, [sessionId, doFit, sendResize]);

    const filteredReaderText = useMemo(() => {
      const q = readerModal.filter.trim().toLowerCase();
      if (!q) return readerModal.text;
      return readerModal.text
        .split('\n')
        .filter((line) => line.toLowerCase().includes(q))
        .join('\n');
    }, [readerModal.filter, readerModal.text]);

    const pasteLineCount = useMemo(() => {
      if (!pasteModal.text) return 0;
      return pasteModal.text.replace(/\r\n/g, '\n').replace(/\r/g, '\n').split('\n').length;
    }, [pasteModal.text]);

    const sendPasteModal = (appendEnter: boolean) => {
      if (!pasteModal.text && !appendEnter) return;
      const body = formatTerminalPaste(pasteModal.text, {
        bracketed: pasteModal.bracketed,
        stripTrailingNewline: pasteModal.stripTrailing || appendEnter,
      });
      sendRaw(appendEnter ? `${body}\r` : body);
      setPasteModal((prev) => ({ ...prev, open: false, text: '' }));
      requestAnimationFrame(() => termRef.current?.focus());
    };

    const runSearch = (dir: 'next' | 'prev') => {
      const q = searchQuery;
      if (!q || !searchRef.current) return;
      const found = dir === 'next' ? searchRef.current.findNext(q) : searchRef.current.findPrevious(q);
      if (!found) {
        notify.info('未找到匹配内容');
      }
    };

    const isInteractive = status === 'connected';

    return (
      <div
        data-no-num-anim="1"
        className="relative flex flex-col min-w-0 min-h-0 flex-1 overflow-hidden"
        style={{ backgroundColor: theme.surfaceBg }}
      >
        {/* 浮动搜索栏 */}
        {searchOpen && (
          <div
            className={`absolute top-2.5 right-2.5 left-2.5 sm:left-auto sm:w-80 z-20 flex items-center gap-1.5 px-2.5 py-1.5 rounded-2xl border shadow-lg backdrop-blur-xl ${
              theme.isLight
                ? 'bg-white/92 border-black/12 text-slate-900'
                : 'bg-[#161b26]/92 border-white/14 text-white'
            }`}
          >
            <Search className="w-3.5 h-3.5 opacity-60 shrink-0" />
            <input
              ref={searchInputRef}
              value={searchQuery}
              onChange={(e) => {
                setSearchQuery(e.target.value);
                if (e.target.value) {
                  searchRef.current?.findNext(e.target.value, { incremental: true });
                } else {
                  searchRef.current?.clearDecorations();
                }
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  runSearch(e.shiftKey ? 'prev' : 'next');
                } else if (e.key === 'Escape') {
                  setSearchOpen(false);
                  searchRef.current?.clearDecorations();
                  termRef.current?.focus();
                }
              }}
              placeholder="搜索终端输出..."
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className="min-w-0 flex-1 bg-transparent outline-none text-[16px] sm:text-xs font-mono"
            />
            <button
              type="button"
              onClick={() => runSearch('prev')}
              aria-label="上一处匹配"
              className="size-7 rounded-lg inline-flex items-center justify-center hover:bg-black/10 dark:hover:bg-white/10"
            >
              <ChevronUp className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              onClick={() => runSearch('next')}
              aria-label="下一处匹配"
              className="size-7 rounded-lg inline-flex items-center justify-center hover:bg-black/10 dark:hover:bg-white/10"
            >
              <ChevronDown className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              onClick={() => {
                setSearchOpen(false);
                searchRef.current?.clearDecorations();
                termRef.current?.focus();
              }}
              aria-label="关闭搜索"
              className="size-7 rounded-lg inline-flex items-center justify-center hover:bg-black/10 dark:hover:bg-white/10"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        )}

        {/* xterm 终端画布区域 */}
        <div
          data-no-num-anim="1"
          className={`relative flex-1 min-h-0 min-w-0 overflow-hidden ${keyboardOpen ? 'px-1.5 pt-0.5 pb-0' : 'px-2 pt-1.5 pb-1'} sm:px-3 sm:pt-2 sm:pb-1`}
          onClick={() => {
            if (!composerOpenRef.current && status === 'connected') {
              termRef.current?.focus();
            }
          }}
        >
          <div
            ref={hostRef}
            data-no-num-anim="1"
            className="hm-webssh-xterm w-full h-full touch-none"
          />

          {/* 双指捏合实时字号 HUD */}
          {zoomHud && (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center z-20">
              <div className="px-4 py-2 rounded-full bg-black/75 text-white font-mono text-sm font-semibold border border-white/15 backdrop-blur-md shadow-xl">
                {zoomHud}
              </div>
            </div>
          )}

          {/* 选中文本浮动复制胶囊 */}
          {hasSelection && (
            <button
              type="button"
              onPointerDown={(e) => e.preventDefault()}
              onClick={() => void copyCurrentSelection()}
              className="absolute top-3 right-3 z-10 h-8 px-3 rounded-full hm-primary text-xs font-semibold shadow-lg inline-flex items-center gap-1.5 active:scale-95 transition"
            >
              <Copy className="w-3.5 h-3.5" />
              <span>复制选中</span>
            </button>
          )}

          {/* 上滚回看历史时浮现「回到底部」按钮 */}
          {scrolledUp && (
            <button
              type="button"
              onPointerDown={(e) => e.preventDefault()}
              onClick={() => {
                termRef.current?.scrollToBottom();
                scrolledUpRef.current = false;
                setScrolledUp(false);
              }}
              aria-label="滚动回终端底部"
              className={`absolute bottom-3 right-3 z-10 h-9 px-3 rounded-full border shadow-lg backdrop-blur-md inline-flex items-center gap-1.5 text-xs font-medium transition active:scale-95 ${
                theme.isLight
                  ? 'bg-white/90 border-black/14 text-slate-800'
                  : 'bg-[#1a2232]/90 border-white/18 text-zinc-100'
              }`}
            >
              <ArrowDownToLine className="w-3.5 h-3.5 text-hm-accent" />
              <span>回到底部</span>
            </button>
          )}

          {/* 首次建连 / 直连协商与无缝切换中覆盖提示 */}
          {status === 'connecting' && (!sessionId || Boolean(connectingHint)) && (
            <div className="absolute inset-0 z-10 flex items-center justify-center backdrop-blur-[2px] bg-black/25">
              <div className="px-5 py-3.5 rounded-2xl bg-[#141a26]/92 border border-white/14 text-zinc-100 shadow-2xl flex items-center gap-3 text-sm">
                <RefreshCw className="w-4 h-4 animate-spin text-hm-accent shrink-0" />
                <span>{connectingHint || '正在校验 Ed25519 主机密钥并建立安全连接…'}</span>
              </div>
            </div>
          )}

          {/* 断线自动重连横幅 */}
          {status === 'reconnecting' && (
            <div className="absolute bottom-3 left-3 right-3 sm:left-1/2 sm:right-auto sm:-translate-x-1/2 z-10 px-4 py-2 rounded-full bg-hm-caution/18 border border-hm-caution/40 text-hm-warn backdrop-blur-xl text-xs font-medium inline-flex items-center justify-center gap-2 shadow-lg">
              <RefreshCw className="w-3.5 h-3.5 animate-spin shrink-0" />
              <span>网络波动，正在无损续传重连…</span>
            </div>
          )}

          {/* 连接失败或已退出横幅 */}
          {(status === 'error' || status === 'closed') && (
            <div className="absolute inset-x-3 bottom-3 sm:left-1/2 sm:right-auto sm:-translate-x-1/2 sm:min-w-[360px] sm:max-w-[520px] z-10 p-3.5 rounded-2xl bg-[#151b28]/95 border border-white/15 text-zinc-100 backdrop-blur-xl shadow-2xl flex flex-col sm:flex-row sm:items-center justify-between gap-3">
              <div className="flex items-start gap-2.5 min-w-0 text-xs">
                <AlertTriangle
                  className={`w-4 h-4 shrink-0 mt-0.5 ${
                    status === 'error' ? 'text-[#FF5C6C]' : 'text-hm-warn'
                  }`}
                />
                <div className="min-w-0 space-y-0.5">
                  <div className="font-semibold text-white">
                    {status === 'error'
                      ? 'WebSSH 连接失败'
                      : `SSH 会话已结束${typeof exitCode === 'number' ? `（退出码 ${exitCode}）` : ''}`}
                  </div>
                  {(error || closeReason) && (
                    <div className="text-[11px] text-zinc-400 break-words leading-relaxed">
                      {error || closeReason}
                    </div>
                  )}
                </div>
              </div>
              <div className="flex items-center gap-2 shrink-0 justify-end">
                <button
                  type="button"
                  onClick={onCloseTab}
                  className="h-8 px-3 rounded-full border border-white/15 bg-white/8 hover:bg-white/14 text-xs text-zinc-200 font-medium"
                >
                  关闭
                </button>
                <button
                  type="button"
                  onClick={onReconnectSession}
                  className="h-8 px-3.5 rounded-full hm-primary text-xs font-semibold inline-flex items-center gap-1.5"
                >
                  <RefreshCw className="w-3 h-3" />
                  <span>重新连接</span>
                </button>
              </div>
            </div>
          )}
        </div>

        {/* 移动端 / 触控端贴键盘快捷扩展栏 */}
        {showMobileToolbar && (
          <WebSSHMobileToolbar
            isLight={theme.isLight}
            chromeBg={theme.chromeBg}
            borderColor={theme.borderColor}
            disabled={!isInteractive}
            ctrlMode={ctrlMode}
            altMode={altMode}
            keyboardOpen={keyboardOpen}
            composerOpen={composerOpen}
            onToggleCtrl={() => setCtrlMode(cycleModifier)}
            onToggleAlt={() => setAltMode(cycleModifier)}
            onSendSequence={(seq) => sendRaw(seq)}
            onSendComposerText={(text, withEnter) => {
              if (!text && withEnter) {
                sendRaw('\r');
                return;
              }
              sendRaw(withEnter ? `${text}\r` : text);
            }}
            onPasteClick={triggerPaste}
            onOpenCopyReader={() => openCopyReader('scrollback')}
            onToggleComposer={() => setComposerOpen((v) => !v)}
            onToggleKeyboard={() => {
              if (keyboardOpen) {
                termRef.current?.blur();
                if (document.activeElement instanceof HTMLElement) {
                  document.activeElement.blur();
                }
              } else {
                setComposerOpen(false);
                requestAnimationFrame(() => termRef.current?.focus());
              }
            }}
          />
        )}

        {/* 粘贴确认 / iOS 原生降级粘贴抽屉 */}
        <Sheet
          open={pasteModal.open}
          onClose={() => setPasteModal((prev) => ({ ...prev, open: false }))}
          variant="auto"
          desktop="dialog"
          desktopMaxWidth="max-w-lg"
          title={
            <span className="inline-flex items-center gap-2">
              <span className="flex size-7 items-center justify-center rounded-[9px] bg-hm-accent/12 text-hm-accent">
                <ClipboardPaste className="w-4 h-4" />
              </span>
              <span>粘贴到终端</span>
            </span>
          }
          subtitle={pasteModal.text ? `${pasteLineCount} 行 · ${pasteModal.text.length} 字符` : undefined}
          footer={
            <div className="flex flex-wrap items-center justify-end gap-2">
              <GlassButton
                size="sm"
                onClick={() => setPasteModal((prev) => ({ ...prev, text: '' }))}
                disabled={!pasteModal.text}
              >
                清空
              </GlassButton>
              <GlassButton
                size="sm"
                iconPosition="start"
                icon={<Send />}
                disabled={!pasteModal.text || !isInteractive}
                onClick={() => sendPasteModal(false)}
              >
                仅发送
              </GlassButton>
              <GlassButton
                size="sm"
                material="tinted"
                iconPosition="start"
                icon={<CornerDownLeft />}
                disabled={!pasteModal.text || !isInteractive}
                onClick={() => sendPasteModal(true)}
                className="hm-primary"
              >
                发送并回车
              </GlassButton>
            </div>
          }
        >
          <div className="space-y-3 text-xs">
            {pasteModal.hint && (
              <p className="text-[11px] text-[var(--hm-muted)] leading-relaxed">{pasteModal.hint}</p>
            )}
            <textarea
              ref={pasteAreaRef}
              value={pasteModal.text}
              onChange={(e) => setPasteModal((prev) => ({ ...prev, text: e.target.value }))}
              rows={6}
              autoCapitalize="none"
              autoCorrect="off"
              autoComplete="off"
              spellCheck={false}
              placeholder="在此轻点并选择「粘贴」，或输入多行脚本..."
              className="hm-input w-full px-3 py-2.5 font-mono text-[16px] sm:text-xs leading-relaxed resize-y min-h-[136px]"
            />
            <div className="flex flex-wrap items-center gap-4 text-[11px] text-[var(--hm-text-secondary)]">
              <label className="inline-flex items-center gap-2 cursor-pointer select-none min-h-[32px]">
                <Checkbox
                  size="sm"
                  label=""
                  aria-label="使用括号粘贴模式防止误触发补全"
                  checked={pasteModal.bracketed}
                  onChange={(checked) => setPasteModal((prev) => ({ ...prev, bracketed: checked }))}
                />
                <span>括号粘贴模式</span>
              </label>
              <label className="inline-flex items-center gap-2 cursor-pointer select-none min-h-[32px]">
                <Checkbox
                  size="sm"
                  label=""
                  aria-label="移除末尾多余换行"
                  checked={pasteModal.stripTrailing}
                  onChange={(checked) => setPasteModal((prev) => ({ ...prev, stripTrailing: checked }))}
                />
                <span>去除末尾换行</span>
              </label>
            </div>
          </div>
        </Sheet>

        {/* 移动端专享：原生可长按拖选 / 复制终端输出阅读器 */}
        <Sheet
          open={readerModal.open}
          onClose={() => setReaderModal((prev) => ({ ...prev, open: false }))}
          variant="full"
          desktop="dialog"
          desktopMaxWidth="max-w-3xl"
          title="选词与复制终端输出"
          subtitle="已自动合并窄屏自动折行，可直接长按精准划选"
          footer={
            <div className="flex items-center justify-end gap-2">
              <GlassButton
                size="sm"
                onClick={async () => {
                  const sel = window.getSelection()?.toString() || '';
                  if (!sel) {
                    notify.info('请先在上方文本中长按选中内容');
                    return;
                  }
                  const ok = await copyToClipboard(sel);
                  if (ok) notify.success('已复制选中片段');
                  else notify.error('复制失败', '请直接使用系统弹出菜单的「拷贝」');
                }}
              >
                复制选中
              </GlassButton>
              <GlassButton
                size="sm"
                material="tinted"
                iconPosition="start"
                icon={readerModal.copied ? <Check /> : <Copy />}
                disabled={!filteredReaderText}
                onClick={async () => {
                  const ok = await copyToClipboard(filteredReaderText);
                  if (ok) {
                    setReaderModal((prev) => ({ ...prev, copied: true }));
                    notify.success('已复制全部显示内容');
                    window.setTimeout(() => {
                      setReaderModal((prev) => ({ ...prev, copied: false }));
                    }, 1500);
                  } else {
                    notify.error('复制失败', '请检查浏览器剪贴板权限');
                  }
                }}
                className="hm-primary"
              >
                {readerModal.copied ? '已复制' : '复制全部'}
              </GlassButton>
            </div>
          }
        >
          <div className="flex flex-col gap-3 h-full min-h-[55dvh]">
            <div className="flex flex-col sm:flex-row sm:items-center gap-2">
              <SegmentedControl
                value={readerModal.scope}
                onChange={(v) => {
                  const scope = v as 'viewport' | 'scrollback';
                  const text = termRef.current ? extractTerminalText(termRef.current, scope, 500) : '';
                  setReaderModal((prev) => ({ ...prev, scope, text, copied: false }));
                }}
                size="sm"
                aria-label="选择截取范围"
                options={[
                  { value: 'scrollback', label: '最近 500 行' },
                  { value: 'viewport', label: '当前屏幕' },
                ]}
              />
              <input
                value={readerModal.filter}
                onChange={(e) => setReaderModal((prev) => ({ ...prev, filter: e.target.value }))}
                placeholder="按关键字过滤行..."
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                className="hm-input flex-1 h-9 px-3 text-[16px] sm:text-xs font-mono"
              />
            </div>
            <pre
              ref={readerPreRef}
              className="flex-1 min-h-0 overflow-auto rounded-2xl border border-[var(--hm-border)] bg-[#090d14] text-zinc-100 p-3.5 font-mono text-[12.5px] leading-relaxed whitespace-pre-wrap break-all select-text"
              style={{ WebkitUserSelect: 'text', userSelect: 'text' }}
            >
              {filteredReaderText || '（暂无可显示的终端输出）'}
            </pre>
          </div>
        </Sheet>
      </div>
    );
  })
);

WebSSHTerminalPane.displayName = 'WebSSHTerminalPane';
