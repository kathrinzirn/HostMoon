import React, { useCallback, useDeferredValue, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ArrowUpLeft,
  Check,
  CheckSquare,
  ChevronRight,
  Copy,
  Download,
  Ellipsis,
  Eye,
  EyeOff,
  File,
  FileArchive,
  FileCode2,
  FileImage,
  FilePlus2,
  FileText,
  Folder,
  FolderPlus,
  Home,
  Link2,
  Pencil,
  RefreshCw,
  Save,
  Search,
  Shield,
  Square,
  Terminal,
  Trash2,
  Upload,
  WrapText,
  X,
} from 'lucide-react';
import { apiFetch, copyToClipboard, fmtTime } from '../../api';
import { useMediaQuery } from '../../hooks/useMediaQuery';
import { Checkbox } from '../ui/GlassControls';
import { GlassButton } from '../ui/GlassPrimitives';
import { ConfirmGlassDialog, StatusPill, notify } from '../ui/GlassSurface';
import { Sheet } from '../ui/Sheet';
import {
  type PosixPermBits,
  formatByteSize,
  isValidOctalMode,
  joinPosixPath,
  octalToPermBits,
  permBitsToOctal,
  posixShellSingleQuote,
  splitPosixBreadcrumbs,
} from '../../utils/webSsh';
import type { WebSSHRTCTransport } from '../../utils/webSshRtc';
import { WebSSHEditorModal } from './WebSSHEditorModal';
import type {
  SFTPUploadTask,
  WebSSHSFTPEntry,
  WebSSHSFTPListResponse,
  WebSSHSFTPReadResponse,
  WebSSHSFTPWriteResponse,
} from './types';

const sftpNameCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
const VIRTUAL_ROW_HEIGHT_MOBILE = 54;
const VIRTUAL_ROW_HEIGHT_DESKTOP = 46;
const VIRTUAL_OVERSCAN = 8;
const UPLOAD_CONCURRENCY = 3;
const DELETE_CONCURRENCY = 4;
const UPLOAD_PROGRESS_THROTTLE_MS = 60;
const ARCHIVE_EXT_RE = /\.(?:zip|tar|gz|tgz|bz2|xz|zst|7z|rar)$/i;
const IMAGE_EXT_RE = /\.(?:png|jpe?g|gif|webp|svg|ico|bmp|avif)$/i;
const CODE_EXT_RE = /\.(?:sh|bash|zsh|py|go|ts|tsx|js|jsx|json|ya?ml|toml|ini|conf|cfg|env|service|socket|timer|nginx|sql|rs|c|h|cpp|java|rb|php|css|html|xml|md)$/i;
const TEXT_EXT_RE = /\.(?:txt|log|csv|out|err|list|hosts|gitignore|dockerfile)$/i;

type SortField = 'name' | 'size' | 'mod_time';

interface DecoratedSFTPEntry {
  entry: WebSSHSFTPEntry;
  nameLower: string;
  modTimeMs: number;
  formattedModTime: string;
  sizeLabel: string;
  isHidden: boolean;
}

function decorateSFTPEntries(raw: WebSSHSFTPEntry[]): DecoratedSFTPEntry[] {
  return raw.map((entry) => ({
    entry,
    nameLower: entry.name.toLowerCase(),
    modTimeMs: Date.parse(entry.mod_time) || 0,
    formattedModTime: fmtTime(entry.mod_time),
    sizeLabel: entry.is_dir ? '目录' : formatByteSize(entry.size),
    isHidden: entry.name.startsWith('.'),
  }));
}

async function runWithConcurrency<T>(
  items: readonly T[],
  concurrency: number,
  worker: (item: T, index: number) => Promise<void>
): Promise<void> {
  if (items.length === 0) return;
  const limit = Math.max(1, Math.min(concurrency, items.length));
  let cursor = 0;
  let hasError = false;
  let firstError: unknown = null;
  const runners = Array.from({ length: limit }, async () => {
    while (true) {
      if (hasError) return;
      const idx = cursor++;
      if (idx >= items.length) return;
      try {
        await worker(items[idx], idx);
      } catch (err) {
        if (!hasError) {
          hasError = true;
          firstError = err;
        }
        return;
      }
    }
  });
  await Promise.all(runners);
  if (hasError) throw firstError;
}

interface SFTPEntryRowProps {
  item: DecoratedSFTPEntry;
  rowHeight: number;
  selectMode: boolean;
  checked: boolean;
  disabled: boolean;
  isLight: boolean;
  borderColor: string;
  textMuted: string;
  rowHover: string;
  iconBtnCls: string;
  onPrimaryClick: (entry: WebSSHSFTPEntry) => void;
  onOpenChmod: (entry: WebSSHSFTPEntry) => void;
  onDownload: (remotePath: string) => void;
  onOpenRename: (entry: WebSSHSFTPEntry) => void;
  onRequestDelete: (entry: WebSSHSFTPEntry) => void;
  onOpenAction: (entry: WebSSHSFTPEntry) => void;
}

const SFTPEntryRow = React.memo<SFTPEntryRowProps>(({
  item,
  rowHeight,
  selectMode,
  checked,
  disabled,
  isLight,
  borderColor,
  textMuted,
  rowHover,
  iconBtnCls,
  onPrimaryClick,
  onOpenChmod,
  onDownload,
  onOpenRename,
  onRequestDelete,
  onOpenAction,
}) => {
  const { entry, sizeLabel, formattedModTime } = item;
  return (
    <div
      onClick={() => onPrimaryClick(entry)}
      className={`group box-border border-b px-3 flex items-center gap-2.5 cursor-pointer transition select-none overflow-hidden ${rowHover} ${
        checked ? (isLight ? 'bg-hm-accent/10' : 'bg-hm-accent/16') : ''
      }`}
      style={{ height: `${rowHeight}px`, borderColor }}
    >
      {selectMode && (
        <span className="shrink-0 text-hm-accent">
          {checked ? <CheckSquare className="w-4 h-4" /> : <Square className={`w-4 h-4 ${textMuted}`} />}
        </span>
      )}
      {renderEntryIcon(entry)}
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5 min-w-0">
          <span className="text-[13.5px] sm:text-xs font-medium truncate" title={entry.name}>
            {entry.name}
          </span>
          {entry.is_symlink && entry.link_target && (
            <span className={`text-[10.5px] font-mono truncate hidden sm:inline ${textMuted}`}>
              → {entry.link_target}
            </span>
          )}
        </div>
        <div className={`text-[11px] font-mono tabular-nums flex items-center gap-2 mt-0.5 ${textMuted}`}>
          <span className="shrink-0">{sizeLabel}</span>
          <span className="shrink-0">·</span>
          <button
            type="button"
            disabled={disabled}
            onClick={(e) => {
              e.stopPropagation();
              onOpenChmod(entry);
            }}
            title="点击修改权限"
            className="shrink-0 hover:text-hm-accent transition"
          >
            {entry.mode_octal}
          </button>
          <span className="truncate hidden xs:inline sm:inline">· {formattedModTime}</span>
        </div>
      </div>

      {/* 桌面端悬停快捷操作 */}
      {!selectMode && (
        <div
          className="hidden sm:flex items-center gap-0.5 opacity-0 group-hover:opacity-100 focus-within:opacity-100 transition shrink-0"
          onClick={(e) => e.stopPropagation()}
        >
          {!entry.is_dir && (
            <button
              type="button"
              disabled={disabled}
              onClick={() => onDownload(entry.path)}
              title="下载"
              aria-label={`下载 ${entry.name}`}
              className={`size-7 rounded-lg inline-flex items-center justify-center ${iconBtnCls}`}
            >
              <Download className="w-3.5 h-3.5" />
            </button>
          )}
          <button
            type="button"
            disabled={disabled}
            onClick={() => onOpenRename(entry)}
            title="重命名 / 移动"
            aria-label={`重命名 ${entry.name}`}
            className={`size-7 rounded-lg inline-flex items-center justify-center ${iconBtnCls}`}
          >
            <Pencil className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            disabled={disabled}
            onClick={() => onRequestDelete(entry)}
            title="删除"
            aria-label={`删除 ${entry.name}`}
            className="size-7 rounded-lg inline-flex items-center justify-center text-red-400 hover:bg-red-500/15"
          >
            <Trash2 className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      {!selectMode && (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            onOpenAction(entry);
          }}
          aria-label={`更多操作 ${entry.name}`}
          className={`size-9 sm:size-7 rounded-lg inline-flex items-center justify-center shrink-0 transition ${iconBtnCls}`}
        >
          <Ellipsis className="w-4 h-4" />
        </button>
      )}
    </div>
  );
});

SFTPEntryRow.displayName = 'SFTPEntryRow';

const RTC_INLINE_WRITE_MAX_BYTES = 24000;
const sftpTextEncoder = new TextEncoder();

interface WebSSHRtcEditorSheetProps {
  rtcTransport: WebSSHRTCTransport;
  filePath: string;
  onClose: () => void;
  onSaved: () => void;
  onDownload: (path: string) => void;
}

/** 直连模式下经 WebRTC "sftp" DataChannel 读写远端文本文件（超长文本自动走分片流式上传规避 SCTP 单帧上限） */
const WebSSHRtcEditorSheet: React.FC<WebSSHRtcEditorSheetProps> = ({
  rtcTransport,
  filePath,
  onClose,
  onSaved,
  onDownload,
}) => {
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [meta, setMeta] = useState<WebSSHSFTPReadResponse | null>(null);
  const [content, setContent] = useState('');
  const [savedContent, setSavedContent] = useState('');
  const [wordWrap, setWordWrap] = useState(true);
  const [confirmDiscard, setConfirmDiscard] = useState(false);

  const dirty = content !== savedContent;
  const readOnly = Boolean(meta?.is_binary || meta?.truncated);

  const loadFile = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const res = await rtcTransport.read(filePath, 0, 2 * 1024 * 1024, 'utf8');
      setMeta(res);
      const txt = res.content ?? '';
      setContent(txt);
      setSavedContent(txt);
    } catch (ex: any) {
      setError(ex?.message || '读取远端文件失败');
    } finally {
      setLoading(false);
    }
  }, [rtcTransport, filePath]);

  useEffect(() => {
    void loadFile();
  }, [loadFile]);

  const handleSave = async () => {
    if (saving || readOnly || !meta) return;
    setSaving(true);
    setError('');
    try {
      const encodedLen = sftpTextEncoder.encode(content).byteLength;
      let res: WebSSHSFTPWriteResponse;
      if (encodedLen <= RTC_INLINE_WRITE_MAX_BYTES) {
        res = await rtcTransport.write({
          path: meta.path,
          content,
          offset: 0,
          truncate: true,
        });
      } else {
        const blobFile = new Blob([content], { type: 'text/plain;charset=utf-8' });
        res = await rtcTransport.uploadFile(blobFile, meta.path, { mkdir: false });
      }
      setSavedContent(content);
      setMeta((prev) =>
        prev
          ? {
              ...prev,
              size: typeof res?.size === 'number' ? res.size : encodedLen,
              mode_octal: res?.mode_octal || prev.mode_octal,
              sha256: res?.sha256 || prev.sha256,
            }
          : prev
      );
      notify.success('文件已保存', `${meta.name} · ${formatByteSize(typeof res?.size === 'number' ? res.size : encodedLen)}`);
      onSaved();
    } catch (ex: any) {
      const msg = ex?.message || '保存文件失败';
      setError(msg);
      notify.error('保存失败', msg);
    } finally {
      setSaving(false);
    }
  };

  const requestClose = () => {
    if (saving) return;
    if (dirty) {
      setConfirmDiscard(true);
      return;
    }
    onClose();
  };

  const lineCount = useMemo(() => (content ? content.split('\n').length : 0), [content]);

  return (
    <>
      <Sheet
        open
        onClose={requestClose}
        dismissible={!saving && !dirty}
        variant="full"
        desktop="dialog"
        desktopMaxWidth="max-w-4xl"
        title={
          <span className="inline-flex items-center gap-2 min-w-0">
            <span className="flex size-7 items-center justify-center rounded-[9px] bg-hm-accent/12 text-hm-accent shrink-0">
              <FileCode2 className="w-4 h-4" />
            </span>
            <span className="truncate font-mono text-sm">{meta?.name || filePath.split('/').pop() || filePath}</span>
            {dirty && (
              <span className="size-2 rounded-full bg-hm-caution shrink-0" title="有未保存更改" />
            )}
          </span>
        }
        subtitle={filePath}
        footer={
          <div className="flex flex-wrap items-center justify-between gap-2 w-full">
            <div className="flex items-center gap-2 text-[11px] text-[var(--hm-muted)] font-mono tabular-nums">
              {meta && (
                <>
                  <span>{formatByteSize(meta.size)}</span>
                  <span>·</span>
                  <span>{meta.mode_octal}</span>
                  {!meta.is_binary && (
                    <>
                      <span>·</span>
                      <span>{lineCount} 行</span>
                    </>
                  )}
                </>
              )}
            </div>
            <div className="flex items-center gap-2">
              {!readOnly && !loading && (
                <GlassButton
                  size="sm"
                  material={wordWrap ? 'tinted' : 'clear'}
                  iconPosition="start"
                  icon={<WrapText />}
                  onClick={() => setWordWrap((v) => !v)}
                >
                  换行
                </GlassButton>
              )}
              <GlassButton
                size="sm"
                iconPosition="start"
                icon={<Download />}
                onClick={() => onDownload(filePath)}
              >
                下载
              </GlassButton>
              {!readOnly && (
                <GlassButton
                  size="sm"
                  material="tinted"
                  iconPosition="start"
                  icon={saving ? <RefreshCw className="animate-spin" /> : <Save />}
                  disabled={loading || saving || !dirty}
                  onClick={() => void handleSave()}
                  className="hm-primary"
                >
                  {saving ? '保存中...' : '保存'}
                </GlassButton>
              )}
            </div>
          </div>
        }
      >
        <div className="flex flex-col gap-3 h-[68dvh] sm:h-[64vh] text-xs">
          {error && (
            <div className="p-3 rounded-[14px] bg-hm-negative/12 border border-hm-negative/30 text-hm-error flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-2 min-w-0">
                <AlertTriangle className="w-4 h-4 shrink-0" />
                <span className="break-words">{error}</span>
              </span>
              <button
                type="button"
                onClick={() => void loadFile()}
                className="hm-pill-btn h-7 px-2.5 text-[11px] shrink-0"
              >
                重试
              </button>
            </div>
          )}

          {loading ? (
            <div className="flex-1 flex items-center justify-center gap-2 text-[var(--hm-muted)]">
              <RefreshCw className="w-4 h-4 animate-spin text-hm-accent" />
              <span>正在通过直连通道加载文件内容…</span>
            </div>
          ) : meta?.is_binary ? (
            <div className="flex-1 hm-card-subtle flex flex-col items-center justify-center gap-3 p-6 text-center">
              <StatusPill tone="warn">二进制文件</StatusPill>
              <p className="text-sm font-medium text-[var(--hm-text)]">该文件包含二进制内容，暂不支持在线文本编辑</p>
              <p className="text-[11px] text-[var(--hm-muted)] font-mono">
                {meta.path} · {formatByteSize(meta.size)}
              </p>
              <GlassButton
                size="md"
                material="tinted"
                iconPosition="start"
                icon={<Download />}
                onClick={() => onDownload(meta.path)}
                className="hm-primary"
              >
                下载到本地
              </GlassButton>
            </div>
          ) : (
            <>
              {meta?.truncated && (
                <div className="px-3.5 py-2.5 rounded-[12px] bg-hm-caution/12 border border-hm-caution/30 text-hm-warn text-[11px] flex items-center gap-2">
                  <AlertTriangle className="w-4 h-4 shrink-0" />
                  <span>文件超过 2 MB，当前仅预览前 2 MB 并锁定为只读，以防保存覆盖截断原文件。</span>
                </div>
              )}
              <textarea
                value={content}
                readOnly={readOnly}
                onChange={(e) => setContent(e.target.value)}
                onKeyDown={(e) => {
                  if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') {
                    e.preventDefault();
                    if (!readOnly && dirty) void handleSave();
                    return;
                  }
                  if (e.key === 'Tab' && !readOnly) {
                    e.preventDefault();
                    const el = e.currentTarget;
                    const start = el.selectionStart;
                    const end = el.selectionEnd;
                    const next = content.slice(0, start) + '  ' + content.slice(end);
                    setContent(next);
                    requestAnimationFrame(() => {
                      el.selectionStart = el.selectionEnd = start + 2;
                    });
                  }
                }}
                autoCapitalize="none"
                autoCorrect="off"
                autoComplete="off"
                spellCheck={false}
                className={`flex-1 min-h-0 w-full rounded-[14px] border border-[var(--hm-border)] bg-[#090d14] text-zinc-100 p-3.5 font-mono text-[16px] md:text-[13px] leading-relaxed outline-none focus:border-hm-focus resize-none ${
                  wordWrap ? 'whitespace-pre-wrap break-words' : 'whitespace-pre overflow-x-auto'
                }`}
              />
            </>
          )}
        </div>
      </Sheet>

      <ConfirmGlassDialog
        open={confirmDiscard}
        onOpenChange={setConfirmDiscard}
        title="放弃未保存的更改？"
        description="关闭后当前编辑内容将会丢失，确定要离开编辑器吗？"
        confirmVariant="solid"
        confirmLabel="放弃并关闭"
        cancelLabel="继续编辑"
        onConfirm={() => {
          setConfirmDiscard(false);
          onClose();
        }}
      />
    </>
  );
};

interface WebSSHSFTPPanelProps {
  sessionId: string | null;
  sessionClosed: boolean;
  rtcTransport?: WebSSHRTCTransport | null;
  isLight: boolean;
  chromeBg: string;
  surfaceBg: string;
  borderColor: string;
  onSyncTerminalCd: (cdCommand: string) => void;
}

function renderEntryIcon(entry: WebSSHSFTPEntry) {
  if (entry.is_symlink) {
    return (
      <span className="size-8 rounded-xl bg-purple-500/15 text-purple-400 inline-flex items-center justify-center shrink-0">
        {entry.is_dir ? <Folder className="w-4 h-4" /> : <Link2 className="w-4 h-4" />}
      </span>
    );
  }
  if (entry.is_dir) {
    return (
      <span className="size-8 rounded-xl bg-hm-accent/15 text-hm-accent inline-flex items-center justify-center shrink-0">
        <Folder className="w-4 h-4" />
      </span>
    );
  }
  if (ARCHIVE_EXT_RE.test(entry.name)) {
    return (
      <span className="size-8 rounded-xl bg-amber-500/15 text-amber-400 inline-flex items-center justify-center shrink-0">
        <FileArchive className="w-4 h-4" />
      </span>
    );
  }
  if (IMAGE_EXT_RE.test(entry.name)) {
    return (
      <span className="size-8 rounded-xl bg-pink-500/15 text-pink-400 inline-flex items-center justify-center shrink-0">
        <FileImage className="w-4 h-4" />
      </span>
    );
  }
  if (CODE_EXT_RE.test(entry.name)) {
    return (
      <span className="size-8 rounded-xl bg-emerald-500/15 text-emerald-400 inline-flex items-center justify-center shrink-0">
        <FileCode2 className="w-4 h-4" />
      </span>
    );
  }
  if (TEXT_EXT_RE.test(entry.name)) {
    return (
      <span className="size-8 rounded-xl bg-sky-500/15 text-sky-400 inline-flex items-center justify-center shrink-0">
        <FileText className="w-4 h-4" />
      </span>
    );
  }
  return (
    <span className="size-8 rounded-xl bg-zinc-500/15 text-zinc-400 inline-flex items-center justify-center shrink-0">
      <File className="w-4 h-4" />
    </span>
  );
}

export const WebSSHSFTPPanel = React.memo<WebSSHSFTPPanelProps>(({
  sessionId,
  sessionClosed,
  rtcTransport,
  isLight,
  chromeBg,
  surfaceBg,
  borderColor,
  onSyncTerminalCd,
}) => {
  const isNarrowViewport = useMediaQuery('(max-width: 639px)');
  const rowHeight = isNarrowViewport ? VIRTUAL_ROW_HEIGHT_MOBILE : VIRTUAL_ROW_HEIGHT_DESKTOP;

  const [cwd, setCwd] = useState('');
  const [homeDir, setHomeDir] = useState('');
  const [parentDir, setParentDir] = useState('');
  const [entries, setEntries] = useState<DecoratedSFTPEntry[]>([]);
  const [truncated, setTruncated] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  const [editingPath, setEditingPath] = useState(false);
  const [pathDraft, setPathDraft] = useState('');
  const [filter, setFilter] = useState('');
  const deferredFilter = useDeferredValue(filter);
  const [showFilter, setShowFilter] = useState(false);
  const [showHidden, setShowHidden] = useState(false);
  const [sortField, setSortField] = useState<SortField>('name');
  const [sortAsc, setSortAsc] = useState(true);

  const [selectMode, setSelectMode] = useState(false);
  const [selectedPaths, setSelectedPaths] = useState<Set<string>>(() => new Set());
  const [draggingOver, setDraggingOver] = useState(false);

  const [scrollTop, setScrollTop] = useState(0);
  const [viewportHeight, setViewportHeight] = useState(0);

  const [actionTarget, setActionTarget] = useState<WebSSHSFTPEntry | null>(null);
  const [editorPath, setEditorPath] = useState<string | null>(null);
  const [createDialog, setCreateDialog] = useState<{ kind: 'dir' | 'file'; name: string; busy: boolean; error: string } | null>(null);
  const [renameDialog, setRenameDialog] = useState<{ entry: WebSSHSFTPEntry; target: string; busy: boolean; error: string } | null>(null);
  const [chmodDialog, setChmodDialog] = useState<{ entry: WebSSHSFTPEntry; octal: string; bits: PosixPermBits; busy: boolean; error: string } | null>(null);
  const [deleteTargets, setDeleteTargets] = useState<WebSSHSFTPEntry[]>([]);
  const [deleting, setDeleting] = useState(false);

  const [uploads, setUploads] = useState<SFTPUploadTask[]>([]);
  const uploadAbortsRef = useRef<Map<string, () => void>>(new Map());
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const listScrollRef = useRef<HTMLDivElement | null>(null);
  const scrollRafRef = useRef<number | null>(null);
  const mountedRef = useRef(true);
  const reqSeqRef = useRef(0);
  const dragDepthRef = useRef(0);
  const loadedSessionRef = useRef<string | null>(null);
  const rtcRef = useRef<WebSSHRTCTransport | null>(rtcTransport ?? null);
  rtcRef.current = rtcTransport ?? null;
  const cwdRef = useRef(cwd);
  cwdRef.current = cwd;
  const errorRef = useRef(error);
  errorRef.current = error;
  const prevRtcRef = useRef<WebSSHRTCTransport | null>(rtcTransport ?? null);

  const getActiveRTC = useCallback((): WebSSHRTCTransport | null => {
    const rtc = rtcRef.current;
    return rtc && rtc.isOpen() ? rtc : null;
  }, []);

  const loadDir = useCallback(
    async (targetPath = '') => {
      if (!sessionId) return;
      const seq = ++reqSeqRef.current;
      setLoading(true);
      setError('');
      try {
        const rtc = getActiveRTC();
        const res = rtc
          ? await rtc.list(targetPath, true)
          : await apiFetch<WebSSHSFTPListResponse>(
              `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/list${
                targetPath ? `?path=${encodeURIComponent(targetPath)}` : ''
              }`,
              { cacheTtlMs: 0 }
            );
        if (seq !== reqSeqRef.current || !mountedRef.current) return;
        setCwd(res.cwd || '/');
        setHomeDir(res.home_dir || '/');
        setParentDir(res.parent || '');
        setEntries(Array.isArray(res.entries) ? decorateSFTPEntries(res.entries) : []);
        setTruncated(Boolean(res.truncated));
        setSelectedPaths((prev) => (prev.size === 0 ? prev : new Set()));
        setEditingPath(false);
      } catch (ex: any) {
        if (seq !== reqSeqRef.current || !mountedRef.current) return;
        setError(ex?.message || '加载 SFTP 目录失败');
      } finally {
        if (seq === reqSeqRef.current && mountedRef.current) {
          setLoading(false);
        }
      }
    },
    [sessionId, getActiveRTC]
  );

  // WebRTC 直连刚就绪时，若此前在协商期目录未加载或报错则自动刷新
  useEffect(() => {
    const prev = prevRtcRef.current;
    prevRtcRef.current = rtcTransport ?? null;
    if (sessionId && rtcTransport && rtcTransport !== prev && rtcTransport.isOpen()) {
      if (!cwdRef.current || errorRef.current) {
        void loadDir(cwdRef.current || '');
      }
    }
  }, [sessionId, rtcTransport, loadDir]);

  useEffect(() => {
    if (!sessionId) {
      setEntries([]);
      setSelectedPaths((prev) => (prev.size === 0 ? prev : new Set()));
      setCwd('');
      setError('');
      loadedSessionRef.current = null;
      return;
    }
    if (loadedSessionRef.current === sessionId) return;
    loadedSessionRef.current = sessionId;
    void loadDir('');
  }, [sessionId, loadDir]);

  useEffect(() => {
    mountedRef.current = true;
    const aborts = uploadAbortsRef.current;
    return () => {
      mountedRef.current = false;
      if (scrollRafRef.current !== null) {
        cancelAnimationFrame(scrollRafRef.current);
        scrollRafRef.current = null;
      }
      for (const cancel of aborts.values()) cancel();
      aborts.clear();
    };
  }, []);

  useEffect(() => {
    const el = listScrollRef.current;
    if (!el) return;
    const syncHeight = () => {
      const h = el.clientHeight;
      setViewportHeight((prev) => (prev === h ? prev : h));
    };
    syncHeight();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(syncHeight);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  useEffect(() => {
    const el = listScrollRef.current;
    if (el && el.scrollTop !== 0) {
      el.scrollTop = 0;
    }
    setScrollTop((prev) => (prev === 0 ? prev : 0));
  }, [cwd, deferredFilter, showHidden, sortField, sortAsc]);

  const handleListScroll = useCallback((e: React.UIEvent<HTMLDivElement>) => {
    const fallbackTop = e.currentTarget.scrollTop;
    if (scrollRafRef.current !== null) return;
    scrollRafRef.current = requestAnimationFrame(() => {
      scrollRafRef.current = null;
      const el = listScrollRef.current;
      const nextTop = el ? el.scrollTop : fallbackTop;
      setScrollTop((prev) => (prev === nextTop ? prev : nextTop));
    });
  }, []);

  const visibleEntries = useMemo(() => {
    const q = deferredFilter.trim().toLowerCase();
    const filtered = entries.filter((item) => {
      if (!showHidden && item.isHidden) return false;
      if (q && !item.nameLower.includes(q)) return false;
      return true;
    });
    const dir = sortAsc ? 1 : -1;
    return filtered.sort((a, b) => {
      if (a.entry.is_dir !== b.entry.is_dir) return a.entry.is_dir ? -1 : 1;
      if (sortField === 'size') {
        if (a.entry.size !== b.entry.size) return (a.entry.size - b.entry.size) * dir;
      } else if (sortField === 'mod_time') {
        if (a.modTimeMs !== b.modTimeMs) return (a.modTimeMs - b.modTimeMs) * dir;
      }
      return sftpNameCollator.compare(a.entry.name, b.entry.name) * dir;
    });
  }, [entries, deferredFilter, showHidden, sortField, sortAsc]);

  const totalListHeight = visibleEntries.length * rowHeight;
  const effectiveViewportHeight = viewportHeight > 0 ? viewportHeight : 600;
  const startIdx = Math.max(0, Math.floor(scrollTop / rowHeight) - VIRTUAL_OVERSCAN);
  const endIdx = Math.min(
    visibleEntries.length,
    Math.ceil((scrollTop + effectiveViewportHeight) / rowHeight) + VIRTUAL_OVERSCAN
  );
  const sliceOffsetY = startIdx * rowHeight;
  const renderedSlice = useMemo(
    () => visibleEntries.slice(startIdx, endIdx),
    [visibleEntries, startIdx, endIdx]
  );

  const breadcrumbs = useMemo(() => splitPosixBreadcrumbs(cwd || '/'), [cwd]);

  const toggleSort = (field: SortField) => {
    if (sortField === field) {
      setSortAsc((v) => !v);
    } else {
      setSortField(field);
      setSortAsc(field === 'name');
    }
  };

  const triggerDownload = useCallback(
    (remotePath: string) => {
      if (!sessionId) return;
      const fallbackName = remotePath.split('/').pop() || 'download';
      const rtc = getActiveRTC();
      if (rtc) {
        notify.info('正在通过直连下载', fallbackName);
        void rtc
          .downloadFile(remotePath)
          .then(({ blob, name }) => {
            const objectUrl = URL.createObjectURL(blob);
            const a = document.createElement('a');
            a.href = objectUrl;
            a.download = name || fallbackName;
            a.style.display = 'none';
            document.body.appendChild(a);
            a.click();
            window.setTimeout(() => {
              if (a.parentNode) a.parentNode.removeChild(a);
              URL.revokeObjectURL(objectUrl);
            }, 10000);
          })
          .catch((ex: any) => {
            if (!mountedRef.current) return;
            notify.error('直连下载失败', ex?.message || '请稍后重试');
          });
        return;
      }
      const url = `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/download?path=${encodeURIComponent(remotePath)}`;
      const a = document.createElement('a');
      a.href = url;
      a.download = fallbackName;
      a.style.display = 'none';
      document.body.appendChild(a);
      a.click();
      window.setTimeout(() => {
        if (a.parentNode) a.parentNode.removeChild(a);
      }, 1000);
    },
    [sessionId, getActiveRTC]
  );

  const uploadSingleFile = (file: File, baseDir: string): Promise<boolean> => {
    if (!sessionId) return Promise.resolve(false);
    const taskId = `up_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`;
    const remotePath = joinPosixPath(baseDir || '/', file.name);
    const activeRtc = getActiveRTC();

    setUploads((prev) => [
      {
        id: taskId,
        fileName: file.name,
        remotePath,
        totalBytes: file.size,
        uploadedBytes: 0,
        status: 'uploading',
      },
      ...prev.slice(0, 14),
    ]);

    if (activeRtc) {
      return new Promise<boolean>((resolve) => {
        const controller = new AbortController();
        let settled = false;
        let lastProgressAt = 0;
        let latestLoaded = 0;
        let progressTimer: number | null = null;

        const clearProgressTimer = () => {
          if (progressTimer !== null) {
            window.clearTimeout(progressTimer);
            progressTimer = null;
          }
        };

        const commitProgress = (loaded: number) => {
          if (!mountedRef.current || settled) return;
          lastProgressAt = performance.now();
          setUploads((prev) =>
            prev.map((u) => (u.id === taskId && u.status === 'uploading' ? { ...u, uploadedBytes: loaded } : u))
          );
        };

        const finish = (ok: boolean, patch: Partial<SFTPUploadTask>) => {
          if (settled) return;
          settled = true;
          clearProgressTimer();
          uploadAbortsRef.current.delete(taskId);
          if (mountedRef.current) {
            setUploads((prev) => prev.map((u) => (u.id === taskId ? { ...u, ...patch } : u)));
          }
          resolve(ok);
        };

        uploadAbortsRef.current.set(taskId, () => {
          controller.abort();
        });

        activeRtc
          .uploadFile(file, remotePath, {
            mkdir: false,
            signal: controller.signal,
            onProgress: (uploaded) => {
              if (settled) return;
              const loaded = file.size > 0 ? Math.min(file.size, uploaded) : uploaded;
              latestLoaded = loaded;
              if (file.size > 0 && loaded >= file.size) {
                clearProgressTimer();
                commitProgress(loaded);
                return;
              }
              const elapsed = performance.now() - lastProgressAt;
              if (elapsed >= UPLOAD_PROGRESS_THROTTLE_MS) {
                clearProgressTimer();
                commitProgress(loaded);
              } else if (progressTimer === null) {
                progressTimer = window.setTimeout(() => {
                  progressTimer = null;
                  commitProgress(latestLoaded);
                }, UPLOAD_PROGRESS_THROTTLE_MS - elapsed);
              }
            },
          })
          .then(() => {
            finish(true, { uploadedBytes: file.size, status: 'done' });
          })
          .catch((ex: any) => {
            if (ex?.name === 'AbortError' || controller.signal.aborted) {
              finish(false, { status: 'canceled', error: '已取消' });
              return;
            }
            finish(false, { status: 'error', error: ex?.message || '上传失败' });
          });
      });
    }

    const uploadUrl = `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/upload?path=${encodeURIComponent(remotePath)}&mkdir=0`;

    return new Promise<boolean>((resolve) => {
      const xhr = new XMLHttpRequest();
      let settled = false;
      let lastProgressAt = 0;
      let latestLoaded = 0;
      let progressTimer: number | null = null;

      const clearProgressTimer = () => {
        if (progressTimer !== null) {
          window.clearTimeout(progressTimer);
          progressTimer = null;
        }
      };

      const commitProgress = (loaded: number) => {
        if (!mountedRef.current || settled) return;
        lastProgressAt = performance.now();
        setUploads((prev) =>
          prev.map((u) => (u.id === taskId && u.status === 'uploading' ? { ...u, uploadedBytes: loaded } : u))
        );
      };

      const finish = (ok: boolean, patch: Partial<SFTPUploadTask>) => {
        if (settled) return;
        settled = true;
        clearProgressTimer();
        uploadAbortsRef.current.delete(taskId);
        if (mountedRef.current) {
          setUploads((prev) => prev.map((u) => (u.id === taskId ? { ...u, ...patch } : u)));
        }
        resolve(ok);
      };

      uploadAbortsRef.current.set(taskId, () => {
        xhr.abort();
      });

      xhr.open('POST', uploadUrl, true);
      xhr.withCredentials = true;
      xhr.setRequestHeader('Content-Type', 'application/octet-stream');

      xhr.upload.onprogress = (ev) => {
        if (settled) return;
        const loaded = file.size > 0 ? Math.min(file.size, ev.loaded) : ev.loaded;
        latestLoaded = loaded;
        if (file.size > 0 && loaded >= file.size) {
          clearProgressTimer();
          commitProgress(loaded);
          return;
        }
        const elapsed = performance.now() - lastProgressAt;
        if (elapsed >= UPLOAD_PROGRESS_THROTTLE_MS) {
          clearProgressTimer();
          commitProgress(loaded);
        } else if (progressTimer === null) {
          progressTimer = window.setTimeout(() => {
            progressTimer = null;
            commitProgress(latestLoaded);
          }, UPLOAD_PROGRESS_THROTTLE_MS - elapsed);
        }
      };

      xhr.onload = () => {
        if (xhr.status >= 200 && xhr.status < 300) {
          finish(true, { uploadedBytes: file.size, status: 'done' });
          return;
        }
        let msg = `上传失败 (HTTP ${xhr.status})`;
        if (xhr.responseText) {
          try {
            const parsed = JSON.parse(xhr.responseText);
            if (parsed && typeof parsed.error === 'string' && parsed.error.trim()) {
              msg = parsed.error.trim();
            }
          } catch {
            // 非 JSON 错误体保留状态码说明
          }
        }
        finish(false, { status: 'error', error: msg });
      };

      xhr.onerror = () => {
        finish(false, { status: 'error', error: '网络错误，上传失败' });
      };

      xhr.onabort = () => {
        finish(false, { status: 'canceled', error: '已取消' });
      };

      try {
        xhr.send(file);
      } catch (ex: any) {
        finish(false, { status: 'error', error: ex?.message || '上传失败' });
      }
    });
  };

  const handleUploadFiles = async (fileList: FileList | File[]) => {
    const files = Array.from(fileList || []);
    if (files.length === 0 || !sessionId || sessionClosed) return;
    const targetDir = cwd || homeDir || '/';
    let okCount = 0;
    await runWithConcurrency(files, UPLOAD_CONCURRENCY, async (f) => {
      const ok = await uploadSingleFile(f, targetDir);
      if (ok) okCount++;
    });
    if (okCount > 0 && mountedRef.current) {
      await loadDir(targetDir);
    }
  };

  const handleCreateSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!createDialog || createDialog.busy || !sessionId) return;
    const rawName = createDialog.name.trim();
    if (!rawName || rawName === '.' || rawName === '..') {
      setCreateDialog((prev) => (prev ? { ...prev, error: '请输入有效的名称' } : null));
      return;
    }
    const fullPath = joinPosixPath(cwd || '/', rawName);
    setCreateDialog((prev) => (prev ? { ...prev, busy: true, error: '' } : null));
    try {
      const rtc = getActiveRTC();
      if (createDialog.kind === 'dir') {
        if (rtc) {
          await rtc.mkdir(fullPath, true);
        } else {
          await apiFetch(`/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/mkdir`, {
            method: 'POST',
            body: JSON.stringify({ path: fullPath, recursive: true }),
          });
        }
        notify.success('文件夹已创建', rawName);
        setCreateDialog(null);
        await loadDir(cwd || '/');
      } else {
        const payload = {
          path: fullPath,
          content: '',
          offset: 0,
          truncate: true,
          create_parents: true,
        };
        if (rtc) {
          await rtc.write(payload);
        } else {
          await apiFetch(`/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/write`, {
            method: 'POST',
            body: JSON.stringify(payload),
          });
        }
        notify.success('文件已创建', rawName);
        setCreateDialog(null);
        await loadDir(cwd || '/');
        setEditorPath(fullPath);
      }
    } catch (ex: any) {
      setCreateDialog((prev) => (prev ? { ...prev, busy: false, error: ex?.message || '创建失败' } : null));
    }
  };

  const handleRenameSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!renameDialog || renameDialog.busy || !sessionId) return;
    const rawTarget = renameDialog.target.trim();
    if (!rawTarget) {
      setRenameDialog((prev) => (prev ? { ...prev, error: '请输入目标名称或路径' } : null));
      return;
    }
    const nextPath = joinPosixPath(cwd || '/', rawTarget);
    setRenameDialog((prev) => (prev ? { ...prev, busy: true, error: '' } : null));
    try {
      const rtc = getActiveRTC();
      if (rtc) {
        await rtc.rename(renameDialog.entry.path, nextPath);
      } else {
        await apiFetch(`/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/rename`, {
          method: 'POST',
          body: JSON.stringify({ from: renameDialog.entry.path, to: nextPath }),
        });
      }
      notify.success('已重命名 / 移动');
      setRenameDialog(null);
      await loadDir(cwd || '/');
    } catch (ex: any) {
      setRenameDialog((prev) => (prev ? { ...prev, busy: false, error: ex?.message || '重命名失败' } : null));
    }
  };

  const handleChmodSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!chmodDialog || chmodDialog.busy || !sessionId) return;
    if (!isValidOctalMode(chmodDialog.octal)) {
      setChmodDialog((prev) => (prev ? { ...prev, error: '请输入 3~4 位八进制权限（如 0644、0755）' } : null));
      return;
    }
    setChmodDialog((prev) => (prev ? { ...prev, busy: true, error: '' } : null));
    try {
      const mode = chmodDialog.octal.trim().padStart(4, '0');
      const rtc = getActiveRTC();
      if (rtc) {
        await rtc.chmod(chmodDialog.entry.path, mode);
      } else {
        await apiFetch(`/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/chmod`, {
          method: 'POST',
          body: JSON.stringify({ path: chmodDialog.entry.path, mode }),
        });
      }
      notify.success('权限已更新', `${chmodDialog.entry.name} → ${mode}`);
      setChmodDialog(null);
      await loadDir(cwd || '/');
    } catch (ex: any) {
      setChmodDialog((prev) => (prev ? { ...prev, busy: false, error: ex?.message || '修改权限失败' } : null));
    }
  };

  const executeDelete = async () => {
    if (!sessionId || deleting || deleteTargets.length === 0) return;
    setDeleting(true);
    try {
      const deleteUrl = `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/delete`;
      await runWithConcurrency(deleteTargets, DELETE_CONCURRENCY, async (item) => {
        const recursive = item.is_dir && !item.is_symlink;
        const rtc = getActiveRTC();
        if (rtc) {
          await rtc.delete(item.path, recursive);
        } else {
          await apiFetch(deleteUrl, {
            method: 'POST',
            body: JSON.stringify({ path: item.path, recursive }),
          });
        }
      });
      notify.success(
        deleteTargets.length === 1 ? `已删除 ${deleteTargets[0].name}` : `已删除 ${deleteTargets.length} 个项目`
      );
      setDeleteTargets([]);
      setSelectMode(false);
      setSelectedPaths(new Set());
      await loadDir(cwd || '/');
    } catch (ex: any) {
      notify.error('删除失败', ex?.message || '请检查权限后重试');
      throw ex;
    } finally {
      setDeleting(false);
    }
  };

  const openChmod = useCallback((entry: WebSSHSFTPEntry) => {
    const oct = (entry.mode_octal || '0644').padStart(4, '0');
    setChmodDialog({
      entry,
      octal: oct,
      bits: octalToPermBits(oct),
      busy: false,
      error: '',
    });
  }, []);

  const handleOpenRename = useCallback((entry: WebSSHSFTPEntry) => {
    setRenameDialog({ entry, target: entry.name, busy: false, error: '' });
  }, []);

  const handleRequestDeleteSingle = useCallback((entry: WebSSHSFTPEntry) => {
    setDeleteTargets([entry]);
  }, []);

  const handleOpenAction = useCallback((entry: WebSSHSFTPEntry) => {
    setActionTarget(entry);
  }, []);

  const handleRowPrimaryClick = useCallback(
    (entry: WebSSHSFTPEntry) => {
      if (selectMode) {
        setSelectedPaths((prev) => {
          const next = new Set(prev);
          if (next.has(entry.path)) next.delete(entry.path);
          else next.add(entry.path);
          return next;
        });
        return;
      }
      if (entry.is_dir) {
        void loadDir(entry.path);
        return;
      }
      if (ARCHIVE_EXT_RE.test(entry.name) || IMAGE_EXT_RE.test(entry.name)) {
        setActionTarget(entry);
        return;
      }
      setEditorPath(entry.path);
    },
    [selectMode, loadDir]
  );

  const togglePermBit = (role: 'owner' | 'group' | 'other', perm: 'r' | 'w' | 'x', checked: boolean) => {
    setChmodDialog((prev) => {
      if (!prev) return null;
      const nextBits: PosixPermBits = {
        ...prev.bits,
        [role]: { ...prev.bits[role], [perm]: checked },
      };
      return { ...prev, bits: nextBits, octal: permBitsToOctal(nextBits), error: '' };
    });
  };

  const textPrimary = isLight ? 'text-slate-900' : 'text-zinc-100';
  const textMuted = isLight ? 'text-slate-500' : 'text-zinc-400';
  const rowHover = isLight ? 'hover:bg-black/[0.04] active:bg-black/[0.08]' : 'hover:bg-white/[0.045] active:bg-white/[0.09]';
  const iconBtnCls = isLight
    ? 'text-slate-600 hover:text-slate-900 hover:bg-black/[0.06] active:bg-black/[0.12]'
    : 'text-zinc-300 hover:text-white hover:bg-white/[0.09] active:bg-white/[0.16]';
  const chipBtnCls = isLight
    ? 'border-black/10 bg-black/[0.04] text-slate-700 hover:bg-black/[0.08]'
    : 'border-white/12 bg-white/[0.06] text-zinc-200 hover:bg-white/[0.12]';

  const disabled = !sessionId || sessionClosed;
  const allVisibleSelected =
    selectMode &&
    visibleEntries.length > 0 &&
    selectedPaths.size >= visibleEntries.length &&
    visibleEntries.every((item) => selectedPaths.has(item.entry.path));

  return (
    <div
      className={`relative flex flex-col min-w-0 min-h-0 flex-1 overflow-hidden ${textPrimary}`}
      style={{ backgroundColor: surfaceBg }}
      onDragEnter={(e) => {
        if (disabled) return;
        e.preventDefault();
        dragDepthRef.current += 1;
        setDraggingOver(true);
      }}
      onDragOver={(e) => {
        if (disabled) return;
        e.preventDefault();
      }}
      onDragLeave={(e) => {
        e.preventDefault();
        dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
        if (dragDepthRef.current === 0) setDraggingOver(false);
      }}
      onDrop={(e) => {
        e.preventDefault();
        dragDepthRef.current = 0;
        setDraggingOver(false);
        if (!disabled && e.dataTransfer?.files?.length) {
          void handleUploadFiles(e.dataTransfer.files);
        }
      }}
    >
      <input
        ref={fileInputRef}
        type="file"
        multiple
        className="hidden"
        onChange={(e) => {
          if (e.target.files?.length) {
            void handleUploadFiles(e.target.files);
          }
          e.target.value = '';
        }}
      />

      {/* 顶部路径栏 */}
      <div
        className="shrink-0 px-2.5 py-2 border-b flex items-center gap-1"
        style={{ backgroundColor: chromeBg, borderColor }}
      >
        <button
          type="button"
          disabled={disabled || !parentDir}
          onClick={() => parentDir && void loadDir(parentDir)}
          title="上一级目录"
          aria-label="上一级目录"
          className={`size-8 rounded-lg inline-flex items-center justify-center shrink-0 disabled:opacity-35 transition ${iconBtnCls}`}
        >
          <ArrowUpLeft className="w-4 h-4" />
        </button>
        <button
          type="button"
          disabled={disabled}
          onClick={() => void loadDir(homeDir || '~')}
          title="主目录"
          aria-label="返回主目录"
          className={`size-8 rounded-lg inline-flex items-center justify-center shrink-0 disabled:opacity-35 transition ${iconBtnCls}`}
        >
          <Home className="w-4 h-4" />
        </button>

        {editingPath ? (
          <form
            className="flex-1 min-w-0 flex items-center gap-1"
            onSubmit={(e) => {
              e.preventDefault();
              void loadDir(pathDraft.trim() || '/');
            }}
          >
            <input
              autoFocus
              value={pathDraft}
              onChange={(e) => setPathDraft(e.target.value)}
              onBlur={() => setEditingPath(false)}
              onKeyDown={(e) => {
                if (e.key === 'Escape') setEditingPath(false);
              }}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className={`min-w-0 flex-1 h-8 px-2.5 rounded-lg border font-mono text-[16px] sm:text-xs outline-none focus:border-hm-focus ${
                isLight ? 'bg-white border-black/14 text-slate-900' : 'bg-black/45 border-white/16 text-white'
              }`}
            />
          </form>
        ) : (
          <div
            onClick={() => {
              if (disabled) return;
              setPathDraft(cwd || '/');
              setEditingPath(true);
            }}
            title="点击输入路径跳转"
            className={`hm-no-scrollbar flex-1 min-w-0 h-8 px-2 rounded-lg border flex items-center gap-0.5 overflow-x-auto touch-pan-x cursor-text font-mono text-xs ${
              isLight ? 'bg-black/[0.035] border-black/10' : 'bg-black/30 border-white/10'
            }`}
          >
            {breadcrumbs.map((bc, idx) => (
              <React.Fragment key={bc.path}>
                {idx > 0 && <ChevronRight className={`w-3 h-3 shrink-0 ${textMuted}`} />}
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    void loadDir(bc.path);
                  }}
                  className={`px-1 py-0.5 rounded whitespace-nowrap transition ${
                    idx === breadcrumbs.length - 1
                      ? 'font-semibold text-hm-accent'
                      : `${textMuted} hover:text-current`
                  }`}
                >
                  {bc.label}
                </button>
              </React.Fragment>
            ))}
          </div>
        )}

        <button
          type="button"
          disabled={disabled || loading}
          onClick={() => void loadDir(cwd || '')}
          title="刷新目录"
          aria-label="刷新目录"
          className={`size-8 rounded-lg inline-flex items-center justify-center shrink-0 disabled:opacity-40 transition ${iconBtnCls}`}
        >
          <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin text-hm-accent' : ''}`} />
        </button>
      </div>

      {/* 操作工具栏 */}
      <div
        className="shrink-0 px-2.5 py-1.5 border-b flex items-center gap-1.5 overflow-x-auto hm-no-scrollbar touch-pan-x"
        style={{ borderColor }}
      >
        <button
          type="button"
          disabled={disabled}
          onClick={() => fileInputRef.current?.click()}
          className="h-8 px-3 rounded-full hm-primary text-xs font-semibold inline-flex items-center gap-1.5 shrink-0 disabled:opacity-40 transition"
        >
          <Upload className="w-3.5 h-3.5" />
          <span>上传</span>
        </button>
        <button
          type="button"
          disabled={disabled}
          onClick={() => setCreateDialog({ kind: 'dir', name: '', busy: false, error: '' })}
          className={`h-8 px-2.5 rounded-full border text-xs inline-flex items-center gap-1 shrink-0 disabled:opacity-40 transition ${chipBtnCls}`}
        >
          <FolderPlus className="w-3.5 h-3.5" />
          <span>目录</span>
        </button>
        <button
          type="button"
          disabled={disabled}
          onClick={() => setCreateDialog({ kind: 'file', name: '', busy: false, error: '' })}
          className={`h-8 px-2.5 rounded-full border text-xs inline-flex items-center gap-1 shrink-0 disabled:opacity-40 transition ${chipBtnCls}`}
        >
          <FilePlus2 className="w-3.5 h-3.5" />
          <span>文件</span>
        </button>
        <button
          type="button"
          disabled={disabled || !cwd}
          onClick={() => {
            onSyncTerminalCd(`cd ${posixShellSingleQuote(cwd || '/')}`);
            notify.success('终端已同步进入目录', cwd || '/');
          }}
          title="在终端中 cd 到当前目录"
          className={`h-8 px-2.5 rounded-full border text-xs inline-flex items-center gap-1 shrink-0 disabled:opacity-40 transition ${chipBtnCls}`}
        >
          <Terminal className="w-3.5 h-3.5" />
          <span>终端进入</span>
        </button>

        <div className="ml-auto flex items-center gap-1 shrink-0">
          <button
            type="button"
            onClick={() => setShowFilter((v) => !v)}
            title="筛选当前目录"
            aria-label="筛选当前目录"
            className={`size-8 rounded-lg inline-flex items-center justify-center transition ${
              showFilter || filter ? 'bg-hm-accent/18 text-hm-accent' : iconBtnCls
            }`}
          >
            <Search className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            onClick={() => setShowHidden((v) => !v)}
            title={showHidden ? '隐藏点文件' : '显示隐藏文件'}
            aria-label={showHidden ? '隐藏点文件' : '显示隐藏文件'}
            className={`size-8 rounded-lg inline-flex items-center justify-center transition ${
              showHidden ? 'bg-hm-accent/18 text-hm-accent' : iconBtnCls
            }`}
          >
            {showHidden ? <Eye className="w-3.5 h-3.5" /> : <EyeOff className="w-3.5 h-3.5" />}
          </button>
          <button
            type="button"
            disabled={disabled || visibleEntries.length === 0}
            onClick={() => {
              setSelectMode((v) => !v);
              setSelectedPaths((prev) => (prev.size === 0 ? prev : new Set()));
            }}
            title="批量选择"
            aria-label="切换批量选择模式"
            className={`size-8 rounded-lg inline-flex items-center justify-center disabled:opacity-35 transition ${
              selectMode ? 'bg-hm-accent/18 text-hm-accent' : iconBtnCls
            }`}
          >
            <CheckSquare className="w-3.5 h-3.5" />
          </button>
        </div>
      </div>

      {/* 可选过滤栏与批量操作条 */}
      {showFilter && (
        <div className="shrink-0 px-2.5 py-1.5 border-b flex items-center gap-2" style={{ borderColor }}>
          <Search className={`w-3.5 h-3.5 shrink-0 ${textMuted}`} />
          <input
            autoFocus
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="过滤当前目录文件名..."
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            className="min-w-0 flex-1 bg-transparent outline-none text-[16px] sm:text-xs font-mono"
          />
          {filter && (
            <button
              type="button"
              onClick={() => setFilter('')}
              aria-label="清除过滤"
              className={`size-6 rounded-md inline-flex items-center justify-center ${iconBtnCls}`}
            >
              <X className="w-3.5 h-3.5" />
            </button>
          )}
        </div>
      )}

      {selectMode && (
        <div
          className="shrink-0 px-3 py-1.5 border-b flex items-center justify-between gap-2 text-xs"
          style={{ borderColor, backgroundColor: isLight ? 'rgba(0,122,255,0.08)' : 'rgba(10,132,255,0.14)' }}
        >
          <span className="font-medium tabular-nums">已选 {selectedPaths.size} 项</span>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() =>
                setSelectedPaths(
                  allVisibleSelected ? new Set() : new Set(visibleEntries.map((item) => item.entry.path))
                )
              }
              className={`h-7 px-2.5 rounded-full border text-[11px] font-medium ${chipBtnCls}`}
            >
              {allVisibleSelected ? '取消全选' : '全选'}
            </button>
            <button
              type="button"
              disabled={selectedPaths.size === 0}
              onClick={() =>
                setDeleteTargets(
                  visibleEntries.filter((item) => selectedPaths.has(item.entry.path)).map((item) => item.entry)
                )
              }
              className="h-7 px-2.5 rounded-full bg-hm-danger text-white text-[11px] font-semibold inline-flex items-center gap-1 disabled:opacity-40"
            >
              <Trash2 className="w-3 h-3" />
              <span>删除</span>
            </button>
          </div>
        </div>
      )}

      {/* 排序小栏 */}
      <div
        className={`shrink-0 px-3 py-1.5 border-b flex items-center justify-between text-[11px] ${textMuted}`}
        style={{ borderColor }}
      >
        <div className="flex items-center gap-3">
          {(
            [
              ['name', '名称'],
              ['size', '大小'],
              ['mod_time', '修改时间'],
            ] as const
          ).map(([field, label]) => {
            const active = sortField === field;
            return (
              <button
                key={field}
                type="button"
                onClick={() => toggleSort(field)}
                className={`inline-flex items-center gap-0.5 transition ${
                  active ? 'text-hm-accent font-semibold' : 'hover:text-current'
                }`}
              >
                <span>{label}</span>
                {active && (sortAsc ? <ArrowUp className="w-3 h-3" /> : <ArrowDown className="w-3 h-3" />)}
              </button>
            );
          })}
        </div>
        <span className="font-mono tabular-nums">
          {visibleEntries.length} 项{truncated ? '（已截断）' : ''}
        </span>
      </div>

      {/* 主目录列表区（定高虚拟滚动） */}
      <div
        ref={listScrollRef}
        onScroll={handleListScroll}
        className="flex-1 min-h-0 overflow-y-auto overscroll-contain"
        style={{
          paddingBottom: uploads.length > 0 ? '8px' : 'env(safe-area-inset-bottom, 8px)',
        }}
      >
        {!sessionId ? (
          <div className={`py-14 px-4 text-center text-xs ${textMuted}`}>
            正在等待 SSH 主会话建立，连接就绪后自动启用 SFTP…
          </div>
        ) : error ? (
          <div className="p-4">
            <div className="p-3.5 rounded-2xl bg-hm-negative/12 border border-hm-negative/30 text-[#FF5C6C] text-xs space-y-2.5">
              <div className="flex items-start gap-2">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span className="break-words">{error}</span>
              </div>
              {!sessionClosed && (
                <button
                  type="button"
                  onClick={() => void loadDir(cwd || '')}
                  className="h-8 px-3 rounded-full bg-hm-negative/20 hover:bg-hm-negative/30 text-xs font-semibold inline-flex items-center gap-1.5"
                >
                  <RefreshCw className="w-3 h-3" />
                  <span>重试连接 SFTP</span>
                </button>
              )}
            </div>
          </div>
        ) : loading && entries.length === 0 ? (
          <div className={`py-14 px-4 flex flex-col items-center justify-center gap-2.5 text-xs ${textMuted}`}>
            <RefreshCw className="w-5 h-5 animate-spin text-hm-accent" />
            <span>正在建立伴随 SFTP 通道并读取目录…</span>
          </div>
        ) : visibleEntries.length === 0 ? (
          <div className={`py-14 px-4 text-center text-xs space-y-2 ${textMuted}`}>
            <div>{filter ? '未匹配到符合条件的文件' : '当前目录为空'}</div>
            {!filter && !disabled && (
              <div className="text-[11px] opacity-75">点击上方「上传」或直接拖拽文件到此区域即可传输</div>
            )}
          </div>
        ) : (
          <div className="relative w-full" style={{ height: `${totalListHeight}px` }}>
            <div
              className="absolute inset-x-0 top-0 will-change-transform"
              style={{ transform: `translate3d(0, ${sliceOffsetY}px, 0)` }}
            >
              {renderedSlice.map((item) => (
                <SFTPEntryRow
                  key={item.entry.path}
                  item={item}
                  rowHeight={rowHeight}
                  selectMode={selectMode}
                  checked={selectedPaths.has(item.entry.path)}
                  disabled={disabled}
                  isLight={isLight}
                  borderColor={borderColor}
                  textMuted={textMuted}
                  rowHover={rowHover}
                  iconBtnCls={iconBtnCls}
                  onPrimaryClick={handleRowPrimaryClick}
                  onOpenChmod={openChmod}
                  onDownload={triggerDownload}
                  onOpenRename={handleOpenRename}
                  onRequestDelete={handleRequestDeleteSingle}
                  onOpenAction={handleOpenAction}
                />
              ))}
            </div>
          </div>
        )}
      </div>

      {/* 上传进度队列条 */}
      {uploads.length > 0 && (
        <div
          className="shrink-0 border-t px-3 py-2 space-y-1.5 max-h-36 overflow-y-auto"
          style={{
            backgroundColor: chromeBg,
            borderColor,
            paddingBottom: 'calc(8px + env(safe-area-inset-bottom, 0px))',
          }}
        >
          <div className="flex items-center justify-between text-[11px]">
            <span className={`font-medium ${textMuted}`}>文件传输队列（{uploads.length}）</span>
            {uploads.every((u) => u.status !== 'uploading') && (
              <button
                type="button"
                onClick={() => setUploads([])}
                className="text-hm-accent hover:underline"
              >
                清空记录
              </button>
            )}
          </div>
          {uploads.map((u) => {
            const pct = u.totalBytes > 0 ? Math.min(100, Math.round((u.uploadedBytes / u.totalBytes) * 100)) : u.status === 'done' ? 100 : 0;
            return (
              <div key={u.id} className="space-y-1 text-[11px]">
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate font-mono">{u.fileName}</span>
                  <div className="flex items-center gap-1.5 shrink-0 font-mono tabular-nums">
                    {u.status === 'uploading' && (
                      <>
                        <span className="text-hm-accent">{pct}%</span>
                        <button
                          type="button"
                          onClick={() => uploadAbortsRef.current.get(u.id)?.()}
                          aria-label={`取消上传 ${u.fileName}`}
                          className="text-red-400 hover:text-red-300"
                        >
                          <X className="w-3.5 h-3.5" />
                        </button>
                      </>
                    )}
                    {u.status === 'done' && (
                      <span className="text-hm-ok inline-flex items-center gap-0.5">
                        <Check className="w-3 h-3" /> 完成
                      </span>
                    )}
                    {(u.status === 'error' || u.status === 'canceled') && (
                      <span className="text-[#FF5C6C]">{u.error || '失败'}</span>
                    )}
                  </div>
                </div>
                <div className={`h-1 rounded-full overflow-hidden ${isLight ? 'bg-black/10' : 'bg-white/10'}`}>
                  <div
                    className={`h-full transition-all duration-200 ${
                      u.status === 'done'
                        ? 'bg-hm-positive'
                        : u.status === 'error' || u.status === 'canceled'
                          ? 'bg-[#FF5C6C]'
                          : 'bg-hm-accent'
                    }`}
                    style={{ width: `${pct}%` }}
                  />
                </div>
              </div>
            );
          })}
        </div>
      )}

      {/* 桌面拖拽上传高亮覆盖层 */}
      {draggingOver && (
        <div className="pointer-events-none absolute inset-2 z-20 rounded-2xl border-2 border-dashed border-hm-accent bg-hm-accent/14 backdrop-blur-sm flex flex-col items-center justify-center gap-2 text-hm-accent">
          <Upload className="w-8 h-8" />
          <div className="text-sm font-semibold">松开即可上传到 {cwd || '/'}</div>
        </div>
      )}

      {/* 单条目操作底部菜单 Sheet */}
      <Sheet
        open={Boolean(actionTarget)}
        onClose={() => setActionTarget(null)}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-sm"
        title={actionTarget?.name || '文件操作'}
        subtitle={
          actionTarget
            ? `${actionTarget.is_dir ? '目录' : formatByteSize(actionTarget.size)} · ${actionTarget.mode_octal} · ${fmtTime(actionTarget.mod_time)}`
            : undefined
        }
      >
        {actionTarget && (
          <div className="space-y-1.5 text-sm">
            {actionTarget.is_dir ? (
              <>
                <button
                  type="button"
                  onClick={() => {
                    const p = actionTarget.path;
                    setActionTarget(null);
                    void loadDir(p);
                  }}
                  className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center gap-3 text-left text-[var(--hm-text)]"
                >
                  <Folder className="w-4 h-4 text-hm-accent" />
                  <span>打开目录</span>
                </button>
                <button
                  type="button"
                  disabled={disabled}
                  onClick={() => {
                    const p = actionTarget.path;
                    setActionTarget(null);
                    onSyncTerminalCd(`cd ${posixShellSingleQuote(p)}`);
                    notify.success('终端已同步进入目录', p);
                  }}
                  className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center gap-3 text-left text-[var(--hm-text)] disabled:opacity-40"
                >
                  <Terminal className="w-4 h-4 text-hm-accent" />
                  <span>在终端中进入此目录</span>
                </button>
              </>
            ) : (
              <>
                <button
                  type="button"
                  disabled={disabled}
                  onClick={() => {
                    const p = actionTarget.path;
                    setActionTarget(null);
                    setEditorPath(p);
                  }}
                  className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center gap-3 text-left text-[var(--hm-text)] disabled:opacity-40"
                >
                  <FileCode2 className="w-4 h-4 text-hm-accent" />
                  <span>预览 / 在线编辑</span>
                </button>
                <button
                  type="button"
                  disabled={disabled}
                  onClick={() => {
                    const p = actionTarget.path;
                    setActionTarget(null);
                    triggerDownload(p);
                  }}
                  className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center gap-3 text-left text-[var(--hm-text)] disabled:opacity-40"
                >
                  <Download className="w-4 h-4 text-hm-ok" />
                  <span>下载到本地</span>
                </button>
              </>
            )}
            <button
              type="button"
              onClick={async () => {
                const p = actionTarget.path;
                setActionTarget(null);
                const ok = await copyToClipboard(p);
                if (ok) notify.success('已复制路径', p);
              }}
              className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center gap-3 text-left text-[var(--hm-text)]"
            >
              <Copy className="w-4 h-4 text-[var(--hm-muted)]" />
              <span>复制完整路径</span>
            </button>
            <button
              type="button"
              disabled={disabled}
              onClick={() => {
                const target = actionTarget;
                setActionTarget(null);
                setRenameDialog({ entry: target, target: target.name, busy: false, error: '' });
              }}
              className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center gap-3 text-left text-[var(--hm-text)] disabled:opacity-40"
            >
              <Pencil className="w-4 h-4 text-[var(--hm-muted)]" />
              <span>重命名 / 移动</span>
            </button>
            <button
              type="button"
              disabled={disabled}
              onClick={() => {
                const target = actionTarget;
                setActionTarget(null);
                openChmod(target);
              }}
              className="w-full min-h-[44px] px-3.5 rounded-xl hm-card-subtle flex items-center gap-3 text-left text-[var(--hm-text)] disabled:opacity-40"
            >
              <Shield className="w-4 h-4 text-[var(--hm-muted)]" />
              <span>修改权限（{actionTarget.mode_octal}）</span>
            </button>
            <button
              type="button"
              disabled={disabled}
              onClick={() => {
                const target = actionTarget;
                setActionTarget(null);
                setDeleteTargets([target]);
              }}
              className="w-full min-h-[44px] px-3.5 rounded-xl border border-hm-negative/30 bg-hm-negative/10 text-hm-error flex items-center gap-3 text-left font-medium disabled:opacity-40"
            >
              <Trash2 className="w-4 h-4" />
              <span>删除{actionTarget.is_dir && !actionTarget.is_symlink ? '（含子目录）' : ''}</span>
            </button>
          </div>
        )}
      </Sheet>

      {/* 新建文件 / 文件夹弹窗 */}
      <Sheet
        open={Boolean(createDialog)}
        onClose={() => !createDialog?.busy && setCreateDialog(null)}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-sm"
        title={createDialog?.kind === 'dir' ? '新建文件夹' : '新建文件'}
        subtitle={`当前位置：${cwd || '/'}`}
        footer={
          <div className="flex justify-end gap-2">
            <GlassButton size="sm" disabled={createDialog?.busy} onClick={() => setCreateDialog(null)}>
              取消
            </GlassButton>
            <GlassButton
              type="submit"
              form="hm-sftp-create-form"
              size="sm"
              material="tinted"
              disabled={createDialog?.busy || !createDialog?.name.trim()}
              className="hm-primary"
            >
              {createDialog?.busy ? '创建中...' : '创建'}
            </GlassButton>
          </div>
        }
      >
        {createDialog && (
          <form id="hm-sftp-create-form" onSubmit={(e) => void handleCreateSubmit(e)} className="space-y-3 text-xs">
            <input
              autoFocus
              value={createDialog.name}
              onChange={(e) => setCreateDialog((prev) => (prev ? { ...prev, name: e.target.value, error: '' } : null))}
              placeholder={createDialog.kind === 'dir' ? '例如 backups 或 app/config' : '例如 config.yaml'}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className="hm-input w-full h-10 px-3 font-mono text-[16px] sm:text-xs"
            />
            {createDialog.error && (
              <div className="text-hm-error text-[11px]">{createDialog.error}</div>
            )}
          </form>
        )}
      </Sheet>

      {/* 重命名 / 移动弹窗 */}
      <Sheet
        open={Boolean(renameDialog)}
        onClose={() => !renameDialog?.busy && setRenameDialog(null)}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-sm"
        title="重命名 / 移动"
        subtitle={renameDialog?.entry.path}
        footer={
          <div className="flex justify-end gap-2">
            <GlassButton size="sm" disabled={renameDialog?.busy} onClick={() => setRenameDialog(null)}>
              取消
            </GlassButton>
            <GlassButton
              type="submit"
              form="hm-sftp-rename-form"
              size="sm"
              material="tinted"
              disabled={renameDialog?.busy || !renameDialog?.target.trim()}
              className="hm-primary"
            >
              {renameDialog?.busy ? '保存中...' : '确认'}
            </GlassButton>
          </div>
        }
      >
        {renameDialog && (
          <form id="hm-sftp-rename-form" onSubmit={(e) => void handleRenameSubmit(e)} className="space-y-2.5 text-xs">
            <input
              autoFocus
              value={renameDialog.target}
              onChange={(e) => setRenameDialog((prev) => (prev ? { ...prev, target: e.target.value, error: '' } : null))}
              placeholder="输入新名称或以 / 开头的目标路径"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              className="hm-input w-full h-10 px-3 font-mono text-[16px] sm:text-xs"
            />
            <p className="text-[11px] text-[var(--hm-muted)]">填写以 <code className="font-mono">/</code> 开头的绝对路径可直接移动文件。</p>
            {renameDialog.error && <div className="text-hm-error text-[11px]">{renameDialog.error}</div>}
          </form>
        )}
      </Sheet>

      {/* 可视化 POSIX 权限编辑弹窗 */}
      <Sheet
        open={Boolean(chmodDialog)}
        onClose={() => !chmodDialog?.busy && setChmodDialog(null)}
        variant="auto"
        desktop="dialog"
        desktopMaxWidth="max-w-sm"
        title="修改文件权限"
        subtitle={chmodDialog?.entry.path}
        footer={
          <div className="flex justify-end gap-2">
            <GlassButton size="sm" disabled={chmodDialog?.busy} onClick={() => setChmodDialog(null)}>
              取消
            </GlassButton>
            <GlassButton
              type="submit"
              form="hm-sftp-chmod-form"
              size="sm"
              material="tinted"
              disabled={chmodDialog?.busy || !chmodDialog || !isValidOctalMode(chmodDialog.octal)}
              className="hm-primary"
            >
              {chmodDialog?.busy ? '应用中...' : '应用权限'}
            </GlassButton>
          </div>
        }
      >
        {chmodDialog && (
          <form id="hm-sftp-chmod-form" onSubmit={(e) => void handleChmodSubmit(e)} className="space-y-3.5 text-xs">
            <div className="flex items-center gap-2">
              <input
                value={chmodDialog.octal}
                inputMode="numeric"
                maxLength={4}
                onChange={(e) => {
                  const val = e.target.value.replace(/[^0-7]/g, '').slice(0, 4);
                  setChmodDialog((prev) =>
                    prev
                      ? {
                          ...prev,
                          octal: val,
                          bits: isValidOctalMode(val) ? octalToPermBits(val) : prev.bits,
                          error: '',
                        }
                      : null
                  );
                }}
                className="hm-input w-24 h-9 px-3 font-mono text-center text-[16px] sm:text-sm font-semibold"
              />
              <div className="flex flex-wrap gap-1.5">
                {['0600', '0644', '0755', '0775'].map((preset) => (
                  <button
                    key={preset}
                    type="button"
                    onClick={() =>
                      setChmodDialog((prev) =>
                        prev ? { ...prev, octal: preset, bits: octalToPermBits(preset), error: '' } : null
                      )
                    }
                    className={`hm-pill-btn h-7 px-2.5 font-mono text-[11px] ${
                      chmodDialog.octal.padStart(4, '0') === preset ? 'hm-pill-btn-active' : ''
                    }`}
                  >
                    {preset}
                  </button>
                ))}
              </div>
            </div>

            <div className="hm-card-subtle p-3 space-y-2.5">
              {(
                [
                  ['owner', '所有者'],
                  ['group', '用户组'],
                  ['other', '其他'],
                ] as const
              ).map(([role, label]) => (
                <div key={role} className="flex items-center justify-between gap-2">
                  <span className="font-medium text-[var(--hm-text)] w-14">{label}</span>
                  <div className="flex items-center gap-4">
                    {(
                      [
                        ['r', '读'],
                        ['w', '写'],
                        ['x', '执行'],
                      ] as const
                    ).map(([bit, bitLabel]) => (
                      <label key={bit} className="inline-flex items-center gap-1.5 cursor-pointer select-none min-h-[30px]">
                        <Checkbox
                          size="sm"
                          label=""
                          aria-label={`${label}${bitLabel}`}
                          checked={chmodDialog.bits[role][bit]}
                          onChange={(checked) => togglePermBit(role, bit, checked)}
                        />
                        <span className="text-[var(--hm-text-secondary)]">{bitLabel}</span>
                      </label>
                    ))}
                  </div>
                </div>
              ))}
            </div>
            {chmodDialog.error && <div className="text-hm-error text-[11px]">{chmodDialog.error}</div>}
          </form>
        )}
      </Sheet>

      {/* 删除确认弹窗 */}
      <ConfirmGlassDialog
        open={deleteTargets.length > 0}
        onOpenChange={(open) => {
          if (!open && !deleting) setDeleteTargets([]);
        }}
        icon={<Trash2 className="text-hm-error" />}
        title={deleteTargets.length === 1 ? '确认删除项目' : `确认批量删除 ${deleteTargets.length} 项`}
        description={
          deleteTargets.length === 1
            ? `确定永久删除「${deleteTargets[0].name}」？${
                deleteTargets[0].is_dir && !deleteTargets[0].is_symlink ? '该目录及其全部子内容将被递归删除且不可恢复。' : '删除后不可恢复。'
              }`
            : '所选文件与目录（含子目录内容）将被永久删除且不可恢复。'
        }
        confirmVariant="solid"
        confirmLabel={deleting ? '删除中...' : '确认删除'}
        cancelLabel="取消"
        onConfirm={executeDelete}
      />

      {/* 在线文本 / 配置编辑器 */}
      {editorPath && sessionId && (
        rtcTransport?.isOpen() ? (
          <WebSSHRtcEditorSheet
            rtcTransport={rtcTransport}
            filePath={editorPath}
            onClose={() => setEditorPath(null)}
            onSaved={() => void loadDir(cwd || '/')}
            onDownload={triggerDownload}
          />
        ) : (
          <WebSSHEditorModal
            sessionId={sessionId}
            filePath={editorPath}
            onClose={() => setEditorPath(null)}
            onSaved={() => void loadDir(cwd || '/')}
            onDownload={triggerDownload}
          />
        )
      )}
    </div>
  );
});

WebSSHSFTPPanel.displayName = 'WebSSHSFTPPanel';
