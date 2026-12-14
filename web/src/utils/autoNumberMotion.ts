/**
 * 全站克制型实时数值变动动画控制器（显式语义白名单作用域）：
 * - 仅对标注了 [data-num-anim="kpi" | "metric"] 的指标容器内部 Text 节点生效，
 *   表单/设置/终端/审计日志/故障正文/路由追踪明细/普通按钮/导航/悬停 Tooltip 100% 不受干扰。
 * - 两档视觉强度：
 *   - kpi（顶部 KPI 大卡，默认 560ms）：easeOutQuart 补间 + 柔和微亮脉冲
 *   - metric（列表/卡片/矩阵高频遥测，默认 500ms）：easeOutQuart 补间 + 极克制微亮（避免整屏闪烁）
 * - 仅监听 MutationObserver({ characterData: true, characterDataOldValue: true, subtree: true })，
 *   平时 0 回调、0 CPU；首次挂载与路由切换不误滚。
 * - 使用 takeRecords() 同步隔离自身写入，避免任何微任务竞态或吞掉 React 外部变更。
 * - 交替切换等价 CSS keyframe，零 offsetWidth 强制同步回流。
 */

import {
  DEFAULT_NUMBER_TWEEN_MS,
  MAX_CONCURRENT_NUMBER_TWEENS,
  cancelSharedTween,
  formatTweenFrame,
  getActiveTweenCount,
  isSkippedNumericContext,
  isSoftRevealTransition,
  planTextTween,
  prefersReducedMotion,
  registerSharedTweenBatchHooks,
  scheduleSharedTween,
} from './numberTween';

export type NumericBumpMode = 'kpi' | 'subtle' | false;

const KPI_TWEEN_MS = 560;
const METRIC_TWEEN_MS = 500;

const EXCLUDED_TAGS = new Set([
  'INPUT',
  'TEXTAREA',
  'SELECT',
  'OPTION',
  'SCRIPT',
  'STYLE',
  'CODE',
  'PRE',
  'SVG',
  'CANVAS',
  'TIME',
  'TITLE',
  'NOSCRIPT',
  'KBD',
]);

const SCOPE_SELECTOR = '[data-num-anim]';
const EXCLUDED_SELECTOR = [
  '[data-no-num-anim]', '.hm-terminal', '[data-slot="toast"]', '[data-slot="glass-slider"]', '[contenteditable="true"]',
  // hm:if webssh
  '.hm-webssh-root', '.hm-webssh-xterm',
  // hm:end
].join(', ');

const BUMP_CLASSES = [
  'hm-num-bump-a',
  'hm-num-bump-b',
  'hm-num-bump-subtle-a',
  'hm-num-bump-subtle-b',
] as const;
const ANIMATING_CLASS = 'hm-num-animating';

const bumpTimers = new WeakMap<HTMLElement, number>();
const bumpParity = new WeakMap<HTMLElement, boolean>();

type ScopeKind = 'kpi' | 'metric';

/**
 * 解析节点所属最近的显式动画作用域；
 * 若在命中 [data-num-anim] 之前先命中 [data-no-num-anim] 或黑名单标签/容器，则返回 null。
 */
function resolveNumericScope(el: HTMLElement | null): ScopeKind | null {
  if (!el) return null;
  if (EXCLUDED_TAGS.has(el.tagName) || el.isContentEditable) return null;

  const scopeEl = el.closest<HTMLElement>(SCOPE_SELECTOR);
  if (!scopeEl) return null;

  const exclEl = el.closest<HTMLElement>(EXCLUDED_SELECTOR);
  // 若排除容器位于 scopeEl 内部（或就是 scopeEl 本身），则禁止动画
  if (exclEl && scopeEl.contains(exclEl)) return null;
  // 若存在更外层的排除容器且该节点没有在排除容器内部显式重新开启 data-num-anim，也禁止
  if (exclEl && exclEl.contains(scopeEl) && exclEl !== scopeEl) return null;

  const mode = scopeEl.getAttribute('data-num-anim');
  if (mode === 'off' || mode === 'false' || mode === '0') return null;
  return mode === 'kpi' ? 'kpi' : 'metric';
}

/** 仅对紧凑叶级数值宿主施加微亮脉冲，避免整张卡片或长句闪烁 */
function resolveBumpHost(textNode: Text): HTMLElement | null {
  const el = textNode.parentElement;
  if (!el) return null;
  if (el.childElementCount > 3) return null;
  const len = el.textContent?.length ?? 0;
  if (len === 0 || len > 42) return null;
  return el;
}

/** 交替切换等价 keyframe 重播微亮动画，彻底避免读 offsetWidth 触发同步回流 */
export function triggerNumericBump(
  el: HTMLElement | null,
  mode: NumericBumpMode = 'subtle',
  durationMs = DEFAULT_NUMBER_TWEEN_MS
): void {
  if (!el || !mode || prefersReducedMotion()) return;
  const prevTimer = bumpTimers.get(el);
  if (prevTimer !== undefined) {
    window.clearTimeout(prevTimer);
  }
  const useB = !bumpParity.get(el);
  bumpParity.set(el, useB);
  el.classList.remove(...BUMP_CLASSES);
  const cls =
    mode === 'kpi'
      ? useB
        ? 'hm-num-bump-b'
        : 'hm-num-bump-a'
      : useB
        ? 'hm-num-bump-subtle-b'
        : 'hm-num-bump-subtle-a';
  el.classList.add(cls);
  const tid = window.setTimeout(() => {
    bumpTimers.delete(el);
    el.classList.remove(cls);
  }, durationMs + 60);
  bumpTimers.set(el, tid);
}

/** 在指定根元素上安装基于 [data-num-anim] 白名单作用域的数值变动动画监听，返回清理函数 */
export function observeNumericMutations(root: HTMLElement): () => void {
  if (typeof MutationObserver === 'undefined') {
    return () => {};
  }

  let disconnected = false;
  const activeNodes = new Set<Text>();
  const activeHosts = new WeakMap<Text, HTMLElement>();
  const taskGen = new WeakMap<Text, number>();
  let genSeq = 0;

  const releaseHostClass = (node: Text) => {
    const host = activeHosts.get(node);
    if (host) {
      host.classList.remove(ANIMATING_CLASS);
      activeHosts.delete(node);
    }
    activeNodes.delete(node);
  };

  let observer!: MutationObserver;
  let inSharedBatch = false;

  /** 同步隔离自身 Text.data 写入；批帧内复用帧首/帧尾单次 takeRecords()，避免每节点重复清空 */
  const writeSelf = (textNode: Text, nextVal: string, myGen: number): boolean => {
    if (inSharedBatch) {
      if (taskGen.get(textNode) !== myGen) {
        return false;
      }
      if (textNode.data !== nextVal) {
        textNode.data = nextVal;
      }
      return true;
    }
    const pending = observer.takeRecords();
    if (pending.length > 0) {
      processRecords(pending);
      if (taskGen.get(textNode) !== myGen) {
        return false;
      }
    }
    if (textNode.data === nextVal) return true;
    textNode.data = nextVal;
    observer.takeRecords();
    return true;
  };

  const processRecords = (records: MutationRecord[]) => {
    if (disconnected || records.length === 0) return;
    if (prefersReducedMotion() || (typeof document !== 'undefined' && document.hidden)) {
      // 模式切换和 React 写入可能在同一帧。已更新的指标不能被上一批动画的尾帧覆盖。
      if (activeNodes.size > 0) {
        for (const { target } of records) {
          const node = target as Text;
          if (!activeNodes.has(node)) continue;
          taskGen.delete(node);
          cancelSharedTween(node);
          releaseHostClass(node);
        }
      }
      return;
    }

    const firstOldByNode = new Map<Text, string>();
    for (let i = 0; i < records.length; i += 1) {
      const rec = records[i];
      if (rec.type !== 'characterData') continue;
      const target = rec.target;
      if (target.nodeType !== Node.TEXT_NODE) continue;
      const textNode = target as Text;
      if (!firstOldByNode.has(textNode)) {
        firstOldByNode.set(textNode, rec.oldValue ?? '');
      }
    }

    if (firstOldByNode.size === 0) return;

    // 先按白名单作用域过滤（极轻量 DOM 向上查找，过滤掉 95%+ 非指标变更）
    const candidates: Array<{ node: Text; prev: string; scope: ScopeKind }> = [];
    for (const [textNode, prevText] of firstOldByNode) {
      if (!textNode.isConnected) {
        cancelSharedTween(textNode);
        releaseHostClass(textNode);
        continue;
      }
      if (prevText === textNode.data) continue;
      const scope = resolveNumericScope(textNode.parentElement);
      if (!scope) {
        if (activeNodes.has(textNode)) {
          taskGen.set(textNode, ++genSeq);
          cancelSharedTween(textNode);
          releaseHostClass(textNode);
        }
        continue;
      }
      candidates.push({ node: textNode, prev: prevText, scope });
    }

    if (candidates.length === 0) return;

    // 大批量刷新（>40 节点）时批量先读视口，仅对可见区域做补间，避免长列表浪费 CPU
    const checkViewport =
      candidates.length > 40 || getActiveTweenCount() + candidates.length > MAX_CONCURRENT_NUMBER_TWEENS;
    const viewH = typeof window !== 'undefined' ? window.innerHeight || 900 : 900;
    let visibleFlags: boolean[] | null = null;
    if (checkViewport) {
      const visibility = new Map<Element, boolean>();
      visibleFlags = candidates.map(({ node }) => {
        const el = node.parentElement;
        if (!el) return false;
        // content-visibility 离屏区域只量一次卡片外框，避免逐个量子节点强制布局。
        const card = el.closest('.hm-cv-card-lg, .hm-cv-card, .hm-cv-card-sm, .hm-cv-row');
        if (card) {
          let visible = visibility.get(card);
          if (visible === undefined) {
            const rect = card.getBoundingClientRect();
            visible = rect.bottom >= -120 && rect.top <= viewH + 120 && rect.width > 0;
            visibility.set(card, visible);
          }
          if (!visible) return false;
        }
        const rect = el.getBoundingClientRect();
        return rect.bottom >= -120 && rect.top <= viewH + 120 && rect.width > 0;
      });
    }

    for (let i = 0; i < candidates.length; i += 1) {
      const { node: textNode, prev: prevText, scope } = candidates[i];
      const nextText = textNode.data;
      const myGen = ++genSeq;
      taskGen.set(textNode, myGen);

      if (visibleFlags && !visibleFlags[i]) {
        cancelSharedTween(textNode);
        releaseHostClass(textNode);
        continue;
      }

      const parentEl = textNode.parentElement;
      // 拦截 React 拆分相邻文本节点形成的相对时间/端口/IP/版本号上下文
      if (parentEl && parentEl.childNodes.length > 1 && isSkippedNumericContext(parentEl.textContent)) {
        cancelSharedTween(textNode);
        releaseHostClass(textNode);
        continue;
      }

      const durationMs = scope === 'kpi' ? KPI_TWEEN_MS : METRIC_TWEEN_MS;
      const bumpMode: NumericBumpMode = scope === 'kpi' ? 'kpi' : 'subtle';

      const plan = planTextTween(prevText, nextText);
      if (!plan) {
        cancelSharedTween(textNode);
        releaseHostClass(textNode);
        if (isSoftRevealTransition(prevText, nextText)) {
          triggerNumericBump(resolveBumpHost(textNode), bumpMode, 420);
        }
        continue;
      }

      if (!activeNodes.has(textNode) && getActiveTweenCount() >= MAX_CONCURRENT_NUMBER_TWEENS) {
        continue;
      }

      // 在绘制前同步回写首帧起始文本，避免闪现终值再跳回旧值
      const firstFrame = formatTweenFrame(plan, 0);
      if (!writeSelf(textNode, firstFrame, myGen)) {
        continue;
      }

      const bumpHost = resolveBumpHost(textNode);
      if (bumpHost) {
        bumpHost.classList.add(ANIMATING_CLASS);
        activeHosts.set(textNode, bumpHost);
        triggerNumericBump(bumpHost, bumpMode, durationMs);
      }
      activeNodes.add(textNode);

      scheduleSharedTween(
        textNode,
        durationMs,
        (progress) => {
          if (disconnected || !textNode.isConnected || taskGen.get(textNode) !== myGen) {
            releaseHostClass(textNode);
            return false;
          }
          const frameText = formatTweenFrame(plan, progress);
          return writeSelf(textNode, frameText, myGen);
        },
        () => {
          if (taskGen.get(textNode) === myGen) {
            releaseHostClass(textNode);
          }
        }
      );
    }
  };

  observer = new MutationObserver((records) => {
    processRecords(records);
  });

  observer.observe(root, {
    characterData: true,
    characterDataOldValue: true,
    subtree: true,
  });

  const unregisterBatchHooks = registerSharedTweenBatchHooks({
    onBeforeBatch: () => {
      if (disconnected) return;
      inSharedBatch = true;
      const pending = observer.takeRecords();
      if (pending.length > 0) {
        processRecords(pending);
      }
    },
    onAfterBatch: () => {
      inSharedBatch = false;
      if (!disconnected) {
        observer.takeRecords();
      }
    },
  });

  return () => {
    disconnected = true;
    inSharedBatch = false;
    unregisterBatchHooks();
    observer.disconnect();
    for (const node of Array.from(activeNodes)) {
      cancelSharedTween(node);
      releaseHostClass(node);
    }
  };
}
