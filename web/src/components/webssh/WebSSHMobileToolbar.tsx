import React, { useRef, useState } from 'react';
import {
  ClipboardPaste,
  CornerDownLeft,
  FileText,
  Keyboard,
  KeyboardOff,
  MessageSquareText,
  Send,
  ChevronUp,
  ChevronDown,
  ArrowUp,
  ArrowDown,
  ArrowLeft,
  ArrowRight,
} from 'lucide-react';

export type ModifierMode = 'off' | 'once' | 'locked';

interface KeyDef {
  id: string;
  label: React.ReactNode;
  ariaLabel: string;
  seq: string;
  wide?: boolean;
  danger?: boolean;
}

const PRIMARY_KEYS: readonly KeyDef[] = [
  { id: 'esc', label: 'Esc', ariaLabel: 'Escape', seq: '\x1b' },
  { id: 'tab', label: 'Tab', ariaLabel: 'Tab 补全', seq: '\t' },
  { id: 'ctrl_c', label: '^C', ariaLabel: 'Ctrl+C 中断', seq: '\x03', danger: true },
  { id: 'up', label: <ArrowUp className="w-3.5 h-3.5" />, ariaLabel: '方向上', seq: '\x1b[A' },
  { id: 'down', label: <ArrowDown className="w-3.5 h-3.5" />, ariaLabel: '方向下', seq: '\x1b[B' },
  { id: 'left', label: <ArrowLeft className="w-3.5 h-3.5" />, ariaLabel: '方向左', seq: '\x1b[D' },
  { id: 'right', label: <ArrowRight className="w-3.5 h-3.5" />, ariaLabel: '方向右', seq: '\x1b[C' },
  { id: 'slash', label: '/', ariaLabel: '斜杠 /', seq: '/' },
  { id: 'dash', label: '-', ariaLabel: '连字符 -', seq: '-' },
  { id: 'pipe', label: '|', ariaLabel: '管道 |', seq: '|' },
  { id: 'tilde', label: '~', ariaLabel: '主目录 ~', seq: '~' },
  { id: 'ctrl_d', label: '^D', ariaLabel: 'Ctrl+D EOF', seq: '\x04' },
  { id: 'ctrl_z', label: '^Z', ariaLabel: 'Ctrl+Z 挂起', seq: '\x1a' },
  { id: 'ctrl_l', label: '^L', ariaLabel: 'Ctrl+L 清屏', seq: '\x0c' },
  { id: 'ctrl_r', label: '^R', ariaLabel: 'Ctrl+R 搜索历史', seq: '\x12' },
];

const SYMBOL_KEYS: readonly KeyDef[] = [
  { id: 's_slash', label: '/', ariaLabel: '/', seq: '/' },
  { id: 's_bslash', label: '\\', ariaLabel: '反斜杠', seq: '\\' },
  { id: 's_tilde', label: '~', ariaLabel: '~', seq: '~' },
  { id: 's_dash', label: '-', ariaLabel: '-', seq: '-' },
  { id: 's_under', label: '_', ariaLabel: '_', seq: '_' },
  { id: 's_pipe', label: '|', ariaLabel: '|', seq: '|' },
  { id: 's_gt', label: '>', ariaLabel: '>', seq: '>' },
  { id: 's_lt', label: '<', ariaLabel: '<', seq: '<' },
  { id: 's_amp', label: '&', ariaLabel: '&', seq: '&' },
  { id: 's_dollar', label: '$', ariaLabel: '$', seq: '$' },
  { id: 's_eq', label: '=', ariaLabel: '=', seq: '=' },
  { id: 's_colon', label: ':', ariaLabel: ':', seq: ':' },
  { id: 's_semi', label: ';', ariaLabel: ';', seq: ';' },
  { id: 's_dquot', label: '"', ariaLabel: '双引号', seq: '"' },
  { id: 's_squot', label: "'", ariaLabel: '单引号', seq: "'" },
  { id: 's_tick', label: '`', ariaLabel: '反引号', seq: '`' },
  { id: 's_star', label: '*', ariaLabel: '*', seq: '*' },
  { id: 's_lbr', label: '[', ariaLabel: '[', seq: '[' },
  { id: 's_rbr', label: ']', ariaLabel: ']', seq: ']' },
  { id: 's_lcur', label: '{', ariaLabel: '{', seq: '{' },
  { id: 's_rcur', label: '}', ariaLabel: '}', seq: '}' },
];

const NAV_FN_KEYS: readonly KeyDef[] = [
  { id: 'home', label: 'Home', ariaLabel: 'Home', seq: '\x1b[H', wide: true },
  { id: 'end', label: 'End', ariaLabel: 'End', seq: '\x1b[F', wide: true },
  { id: 'pgup', label: 'PgUp', ariaLabel: 'Page Up', seq: '\x1b[5~', wide: true },
  { id: 'pgdn', label: 'PgDn', ariaLabel: 'Page Down', seq: '\x1b[6~', wide: true },
  { id: 'del', label: 'Del', ariaLabel: 'Delete', seq: '\x1b[3~', wide: true },
  { id: 'ctrl_a', label: '^A', ariaLabel: 'Ctrl+A 行首', seq: '\x01' },
  { id: 'ctrl_e', label: '^E', ariaLabel: 'Ctrl+E 行尾', seq: '\x05' },
  { id: 'ctrl_u', label: '^U', ariaLabel: 'Ctrl+U 清至行首', seq: '\x15' },
  { id: 'ctrl_w', label: '^W', ariaLabel: 'Ctrl+W 删前词', seq: '\x17' },
  { id: 'ctrl_b', label: '^B', ariaLabel: 'Ctrl+B tmux 前缀', seq: '\x02' },
  { id: 'f1', label: 'F1', ariaLabel: 'F1', seq: '\x1bOP' },
  { id: 'f2', label: 'F2', ariaLabel: 'F2', seq: '\x1bOQ' },
  { id: 'f3', label: 'F3', ariaLabel: 'F3', seq: '\x1bOR' },
  { id: 'f4', label: 'F4', ariaLabel: 'F4', seq: '\x1bOS' },
  { id: 'f5', label: 'F5', ariaLabel: 'F5', seq: '\x1b[15~' },
  { id: 'f10', label: 'F10', ariaLabel: 'F10', seq: '\x1b[21~' },
  { id: 'f12', label: 'F12', ariaLabel: 'F12', seq: '\x1b[24~' },
];

interface WebSSHMobileToolbarProps {
  isLight: boolean;
  chromeBg: string;
  borderColor: string;
  disabled: boolean;
  ctrlMode: ModifierMode;
  altMode: ModifierMode;
  keyboardOpen: boolean;
  composerOpen: boolean;
  onToggleCtrl: () => void;
  onToggleAlt: () => void;
  onSendSequence: (seq: string) => void;
  onSendComposerText: (text: string, withEnter: boolean) => void;
  onPasteClick: () => void;
  onOpenCopyReader: () => void;
  onToggleComposer: () => void;
  onToggleKeyboard: () => void;
}

type KeyGroup = 'primary' | 'symbols' | 'nav';

export const WebSSHMobileToolbar: React.FC<WebSSHMobileToolbarProps> = ({
  isLight,
  chromeBg,
  borderColor,
  disabled,
  ctrlMode,
  altMode,
  keyboardOpen,
  composerOpen,
  onToggleCtrl,
  onToggleAlt,
  onSendSequence,
  onSendComposerText,
  onPasteClick,
  onOpenCopyReader,
  onToggleComposer,
  onToggleKeyboard,
}) => {
  const [group, setGroup] = useState<KeyGroup>('primary');
  const [draft, setDraft] = useState('');
  const [history, setHistory] = useState<string[]>([]);
  const [histIdx, setHistIdx] = useState(-1);
  const composerRef = useRef<HTMLInputElement | null>(null);

  const keepFocus = (e: React.PointerEvent | React.MouseEvent) => {
    // 阻断按钮默认抢焦点行为，防止 iOS 软键盘收起再弹出导致剧烈抖动
    e.preventDefault();
  };

  const commitDraft = (withEnter: boolean) => {
    if (disabled) return;
    const val = draft;
    if (val) {
      setHistory((prev) => (prev[0] === val ? prev : [val, ...prev].slice(0, 40)));
    }
    setHistIdx(-1);
    setDraft('');
    onSendComposerText(val, withEnter);
    if (withEnter && !val) {
      return;
    }
  };

  const stepHistory = (dir: 1 | -1) => {
    if (history.length === 0) return;
    const next = Math.min(history.length - 1, Math.max(-1, histIdx + dir));
    setHistIdx(next);
    setDraft(next === -1 ? '' : history[next]);
  };

  const cycleGroup = () => {
    setGroup((prev) => (prev === 'primary' ? 'symbols' : prev === 'symbols' ? 'nav' : 'primary'));
  };

  const keys = group === 'primary' ? PRIMARY_KEYS : group === 'symbols' ? SYMBOL_KEYS : NAV_FN_KEYS;
  const groupLabel = group === 'primary' ? '#+=' : group === 'symbols' ? 'Fn' : '常用';

  const baseKeyCls = isLight
    ? 'bg-black/[0.06] text-slate-800 active:bg-black/[0.15] border-black/[0.08]'
    : 'bg-white/[0.09] text-zinc-100 active:bg-white/[0.22] border-white/[0.1]';
  const dangerKeyCls = isLight
    ? 'bg-red-500/12 text-red-700 active:bg-red-500/24 border-red-500/25'
    : 'bg-red-500/18 text-red-300 active:bg-red-500/32 border-red-400/28';
  const modCls = (mode: ModifierMode) =>
    mode === 'locked'
      ? 'hm-primary border-transparent ring-1'
      : mode === 'once'
        ? 'bg-hm-accent/85 text-white border-hm-accent'
        : baseKeyCls;
  const actionBtnCls = (active = false) =>
    active
      ? 'hm-primary border-transparent'
      : isLight
        ? 'bg-black/[0.05] text-slate-700 active:bg-black/[0.14] border-black/[0.08]'
        : 'bg-white/[0.08] text-zinc-200 active:bg-white/[0.2] border-white/[0.1]';

  return (
    <div
      className="shrink-0 select-none border-t"
      style={{
        backgroundColor: chromeBg,
        borderColor,
        paddingBottom: keyboardOpen ? '0px' : 'env(safe-area-inset-bottom, 0px)',
      }}
    >
      {/* 可选缓冲输入草稿栏：16px 字体彻底规避 iOS 自动放大，专为中文拼音/语音/长命令编辑优化 */}
      {composerOpen && (
        <div
          className="px-2 py-1.5 border-b flex items-center gap-1.5"
          style={{ borderColor }}
        >
          <div className="flex items-center gap-0.5 shrink-0">
            <button
              type="button"
              onClick={() => stepHistory(1)}
              disabled={history.length === 0}
              aria-label="上一条输入历史"
              className={`size-8 rounded-lg border inline-flex items-center justify-center disabled:opacity-35 ${baseKeyCls}`}
            >
              <ChevronUp className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              onClick={() => stepHistory(-1)}
              disabled={histIdx < 0}
              aria-label="下一条输入历史"
              className={`size-8 rounded-lg border inline-flex items-center justify-center disabled:opacity-35 ${baseKeyCls}`}
            >
              <ChevronDown className="w-3.5 h-3.5" />
            </button>
          </div>
          <input
            ref={composerRef}
            type="text"
            value={draft}
            onChange={(e) => {
              setDraft(e.target.value);
              setHistIdx(-1);
            }}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
                e.preventDefault();
                commitDraft(true);
              }
            }}
            disabled={disabled}
            autoCapitalize="none"
            autoCorrect="off"
            autoComplete="off"
            spellCheck={false}
            enterKeyHint="send"
            placeholder="输入中文、语音或长命令..."
            className={`min-w-0 flex-1 h-9 px-2.5 rounded-lg border font-mono text-[16px] leading-tight outline-none focus:border-hm-focus ${
              isLight
                ? 'bg-white text-slate-900 placeholder:text-slate-400 border-black/12'
                : 'bg-black/45 text-white placeholder:text-zinc-500 border-white/14'
            }`}
          />
          <button
            type="button"
            disabled={disabled || !draft}
            onClick={() => commitDraft(false)}
            aria-label="仅发送文本不回车"
            title="仅发送（不回车）"
            className={`size-9 rounded-lg border inline-flex items-center justify-center shrink-0 disabled:opacity-35 ${baseKeyCls}`}
          >
            <Send className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            disabled={disabled}
            onClick={() => commitDraft(true)}
            aria-label="发送并回车执行"
            title="发送并回车"
            className="h-9 px-3 rounded-lg hm-primary inline-flex items-center justify-center gap-1 text-xs font-semibold shrink-0 disabled:opacity-40"
          >
            <CornerDownLeft className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      {/* 主扩展按键条：左侧粘滞修饰键 + 中间可横滑按键 + 右侧固定实用操作；键盘展开时收紧纵高与内边距以首屏直出 ^C */}
      <div className={`flex items-center ${keyboardOpen ? 'gap-0.5 px-1.5 py-1' : 'gap-1 px-1.5 py-1.5'}`}>
        <button
          type="button"
          onPointerDown={keepFocus}
          onClick={onToggleCtrl}
          disabled={disabled}
          aria-pressed={ctrlMode !== 'off'}
          aria-label={ctrlMode === 'locked' ? 'Ctrl 已锁定，点按取消' : ctrlMode === 'once' ? 'Ctrl 单次生效，再点锁定' : '开启 Ctrl 修饰键'}
          className={`${keyboardOpen ? 'h-8 px-1.5 text-[11.5px]' : 'h-9 px-2.5 text-[12px]'} sm:px-2.5 rounded-lg border font-mono font-semibold shrink-0 inline-flex items-center justify-center transition ${modCls(ctrlMode)}`}
        >
          {ctrlMode === 'locked' ? 'CTRL' : 'Ctrl'}
        </button>
        <button
          type="button"
          onPointerDown={keepFocus}
          onClick={onToggleAlt}
          disabled={disabled}
          aria-pressed={altMode !== 'off'}
          aria-label={altMode === 'locked' ? 'Alt 已锁定，点按取消' : altMode === 'once' ? 'Alt 单次生效，再点锁定' : '开启 Alt 修饰键'}
          className={`${keyboardOpen ? 'h-8 px-1.5 text-[11.5px]' : 'h-9 px-2 text-[12px]'} sm:px-2 rounded-lg border font-mono font-semibold shrink-0 inline-flex items-center justify-center transition ${modCls(altMode)}`}
        >
          {altMode === 'locked' ? 'ALT' : 'Alt'}
        </button>

        <div className={`hm-no-scrollbar flex-1 min-w-0 flex items-center ${keyboardOpen ? 'gap-0.5' : 'gap-1'} overflow-x-auto touch-pan-x px-0.5`}>
          <button
            type="button"
            onPointerDown={keepFocus}
            onClick={cycleGroup}
            aria-label="切换扩展按键分组"
            className={`${keyboardOpen ? 'h-8 px-1.5' : 'h-9 px-2'} sm:px-2 rounded-lg border text-[11px] font-semibold shrink-0 inline-flex items-center justify-center ${
              isLight
                ? 'bg-hm-accent/10 text-hm-accent border-hm-accent/25'
                : 'bg-hm-accent/18 text-hm-accent border-hm-accent/30'
            }`}
          >
            {groupLabel}
          </button>
          {keys.map((k) => (
            <button
              key={k.id}
              type="button"
              disabled={disabled}
              onPointerDown={keepFocus}
              onClick={() => onSendSequence(k.seq)}
              aria-label={k.ariaLabel}
              className={`${keyboardOpen ? 'h-8 text-[12px]' : 'h-9 text-[12.5px]'} ${
                k.wide
                  ? 'px-2 sm:px-2.5'
                  : keyboardOpen
                    ? 'min-w-[30px] px-1.5 sm:px-2'
                    : 'min-w-[34px] px-2'
              } rounded-lg border font-mono font-medium shrink-0 inline-flex items-center justify-center disabled:opacity-40 transition ${
                k.danger ? dangerKeyCls : baseKeyCls
              }`}
            >
              {k.label}
            </button>
          ))}
        </div>

        {/* 固定右侧快捷区：粘贴、选词复制、草稿输入栏、软键盘显隐 */}
        <div className={`flex items-center ${keyboardOpen ? 'gap-0.5 pl-0.5' : 'gap-1 pl-1'} shrink-0 border-l`} style={{ borderColor }}>
          <button
            type="button"
            disabled={disabled}
            onPointerDown={keepFocus}
            onClick={onPasteClick}
            title="粘贴"
            aria-label="粘贴到终端"
            className={`${keyboardOpen ? 'size-8' : 'size-9'} rounded-lg border inline-flex items-center justify-center disabled:opacity-40 ${actionBtnCls()}`}
          >
            <ClipboardPaste className="w-3.5 h-3.5 sm:w-4 sm:h-4" />
          </button>
          <button
            type="button"
            onPointerDown={keepFocus}
            onClick={onOpenCopyReader}
            title="选词与复制输出"
            aria-label="打开终端选词复制视图"
            className={`${keyboardOpen ? 'size-8' : 'size-9'} rounded-lg border inline-flex items-center justify-center ${actionBtnCls()}`}
          >
            <FileText className="w-3.5 h-3.5 sm:w-4 sm:h-4" />
          </button>
          <button
            type="button"
            onPointerDown={keepFocus}
            onClick={() => {
              onToggleComposer();
              if (!composerOpen) {
                requestAnimationFrame(() => composerRef.current?.focus());
              }
            }}
            title="缓冲输入栏（适合中文与长命令）"
            aria-label="切换缓冲输入栏"
            aria-pressed={composerOpen}
            className={`${keyboardOpen ? 'size-8' : 'size-9'} rounded-lg border inline-flex items-center justify-center ${actionBtnCls(composerOpen)}`}
          >
            <MessageSquareText className="w-3.5 h-3.5 sm:w-4 sm:h-4" />
          </button>
          <button
            type="button"
            onPointerDown={keepFocus}
            onClick={onToggleKeyboard}
            title={keyboardOpen ? '收起键盘' : '呼出键盘'}
            aria-label={keyboardOpen ? '收起软键盘' : '呼出软键盘'}
            className={`${keyboardOpen ? 'size-8' : 'size-9'} rounded-lg border inline-flex items-center justify-center ${actionBtnCls()}`}
          >
            {keyboardOpen ? <KeyboardOff className="w-3.5 h-3.5 sm:w-4 sm:h-4" /> : <Keyboard className="w-3.5 h-3.5 sm:w-4 sm:h-4" />}
          </button>
        </div>
      </div>
    </div>
  );
};
