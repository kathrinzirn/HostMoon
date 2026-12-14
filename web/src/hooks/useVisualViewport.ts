import { useEffect, useState } from 'react';

export interface VisualViewportState {
  width: number;
  height: number;
  offsetTop: number;
  /** 估算软键盘占用的底部高度（px），未弹出时为 0 */
  keyboardInset: number;
  /** 是否处于软键盘弹出状态（排除双指缩放，且需当前焦点位于可编辑控件） */
  keyboardOpen: boolean;
}

const NON_TEXT_INPUT_TYPES = new Set([
  'checkbox',
  'radio',
  'range',
  'button',
  'submit',
  'reset',
  'file',
  'color',
  'image',
  'hidden',
]);

function isEditableElement(el: Element | null): boolean {
  if (!el || !(el instanceof HTMLElement)) return false;
  const tag = el.tagName;
  if (tag === 'TEXTAREA' || tag === 'SELECT') return true;
  if (tag === 'INPUT') {
    const inputType = ((el as HTMLInputElement).type || 'text').toLowerCase();
    return !NON_TEXT_INPUT_TYPES.has(inputType);
  }
  return el.isContentEditable || el.getAttribute('contenteditable') === 'true';
}

function readViewportState(): VisualViewportState {
  if (typeof window === 'undefined') {
    return {
      width: 0,
      height: 0,
      offsetTop: 0,
      keyboardInset: 0,
      keyboardOpen: false,
    };
  }
  const innerW = window.innerWidth || 0;
  const innerH = window.innerHeight || 0;
  const vv = window.visualViewport;
  if (!vv) {
    return {
      width: innerW,
      height: innerH,
      offsetTop: 0,
      keyboardInset: 0,
      keyboardOpen: false,
    };
  }
  const width = Math.round(vv.width);
  const height = Math.round(vv.height);
  const offsetTop = Math.round(vv.offsetTop);
  const rawInset = Math.max(0, Math.round(innerH - vv.height - vv.offsetTop));

  // 排除页面双指放大/缩小（scale != 1）导致的 visualViewport.height 变小，并要求焦点位于可编辑控件
  const scale = typeof vv.scale === 'number' && Number.isFinite(vv.scale) ? vv.scale : 1;
  const isUnzoomed = Math.abs(scale - 1) < 0.01;
  const hasEditableFocus =
    typeof document !== 'undefined' && isEditableElement(document.activeElement);
  const heightShrunk = innerH > 0 && (vv.height < innerH * 0.75 || rawInset >= 140);
  const keyboardOpen = isUnzoomed && hasEditableFocus && heightShrunk;
  const keyboardInset = keyboardOpen ? rawInset : 0;

  return {
    width,
    height,
    offsetTop,
    keyboardInset,
    keyboardOpen,
  };
}

/**
 * 实时追踪浏览器 visualViewport 与移动端软键盘高度变化，
 * 供 Sheet 吸底操作栏避让键盘与移动端底部 Tab 栏自动隐藏使用。
 */
export function useVisualViewport(): VisualViewportState {
  const [state, setState] = useState<VisualViewportState>(() => readViewportState());

  useEffect(() => {
    if (typeof window === 'undefined') return;
    let blurTimer: number | null = null;

    const sync = () => {
      const next = readViewportState();
      setState((prev) =>
        prev.width === next.width &&
        prev.height === next.height &&
        prev.offsetTop === next.offsetTop &&
        prev.keyboardInset === next.keyboardInset &&
        prev.keyboardOpen === next.keyboardOpen
          ? prev
          : next
      );
    };

    const onFocusIn = () => {
      if (blurTimer !== null) {
        window.clearTimeout(blurTimer);
        blurTimer = null;
      }
      sync();
    };

    const onFocusOut = () => {
      if (blurTimer !== null) {
        window.clearTimeout(blurTimer);
      }
      // 延迟 50ms，避免焦点在相邻两个输入框之间切换时误触发 keyboardOpen 闪烁
      blurTimer = window.setTimeout(() => {
        blurTimer = null;
        sync();
      }, 50);
    };

    sync();
    const vv = window.visualViewport;
    if (vv) {
      vv.addEventListener('resize', sync);
      vv.addEventListener('scroll', sync);
    }
    window.addEventListener('resize', sync);
    window.addEventListener('orientationchange', sync);
    document.addEventListener('focusin', onFocusIn);
    document.addEventListener('focusout', onFocusOut);

    return () => {
      if (blurTimer !== null) {
        window.clearTimeout(blurTimer);
      }
      if (vv) {
        vv.removeEventListener('resize', sync);
        vv.removeEventListener('scroll', sync);
      }
      window.removeEventListener('resize', sync);
      window.removeEventListener('orientationchange', sync);
      document.removeEventListener('focusin', onFocusIn);
      document.removeEventListener('focusout', onFocusOut);
    };
  }, []);

  return state;
}
