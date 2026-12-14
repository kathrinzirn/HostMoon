import React, { useEffect, useMemo, useState } from 'react';
import { AlertTriangle, Download, FileCode2, RefreshCw, Save, WrapText } from 'lucide-react';
import { apiFetch } from '../../api';
import { GlassButton } from '../ui/GlassPrimitives';
import { ConfirmGlassDialog, StatusPill, notify } from '../ui/GlassSurface';
import { Sheet } from '../ui/Sheet';
import { formatByteSize } from '../../utils/webSsh';
import type { WebSSHSFTPReadResponse, WebSSHSFTPWriteResponse } from './types';

interface WebSSHEditorModalProps {
  sessionId: string;
  filePath: string;
  onClose: () => void;
  onSaved: () => void;
  onDownload: (path: string) => void;
}

export const WebSSHEditorModal: React.FC<WebSSHEditorModalProps> = ({
  sessionId,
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

  const loadFile = async () => {
    setLoading(true);
    setError('');
    try {
      const url = `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/read?path=${encodeURIComponent(filePath)}&max_bytes=${2 * 1024 * 1024}&encoding=utf8`;
      const res = await apiFetch<WebSSHSFTPReadResponse>(url, { cacheTtlMs: 0 });
      setMeta(res);
      const txt = res.content ?? '';
      setContent(txt);
      setSavedContent(txt);
    } catch (ex: any) {
      setError(ex?.message || '读取远端文件失败');
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void loadFile();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, filePath]);

  const handleSave = async () => {
    if (saving || readOnly || !meta) return;
    setSaving(true);
    setError('');
    try {
      const res = await apiFetch<WebSSHSFTPWriteResponse>(
        `/api/v1/ssh/web/sessions/${encodeURIComponent(sessionId)}/sftp/write`,
        {
          method: 'POST',
          body: JSON.stringify({
            path: meta.path,
            content,
            offset: 0,
            truncate: true,
          }),
        }
      );
      setSavedContent(content);
      setMeta((prev) =>
        prev
          ? {
              ...prev,
              size: res.size,
              mode_octal: res.mode_octal,
              sha256: res.sha256,
            }
          : prev
      );
      notify.success('文件已保存', `${meta.name} · ${formatByteSize(res.size)}`);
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
              <span>正在加载文件内容…</span>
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
