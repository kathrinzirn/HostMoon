// 探测目标列表多选与批量删除辅助纯函数

export interface TargetSelectionSummary {
  totalSelected: number;
  selectedVisibleCount: number;
  allVisibleSelected: boolean;
  someVisibleSelected: boolean;
}

export interface BatchDeleteTargetBrief {
  id: string;
  name?: string;
  protocol?: string;
  address_family?: string;
  category?: string;
  region?: string;
}

export interface BatchDeletePreviewStats {
  total: number;
  byProtocol: Array<{ protocol: string; count: number }>;
  chinaCount: number;
  previewItems: BatchDeleteTargetBrief[];
  overflowCount: number;
}

/** 剔除已经不在最新列表中的选中 ID，避免跨刷新残留无效选择 */
export function pruneSelectedIds(selected: ReadonlySet<string>, validIds: Iterable<string>): Set<string> {
  if (selected.size === 0) return new Set();
  const validSet = new Set(validIds);
  const next = new Set<string>();
  for (const id of selected) {
    if (validSet.has(id)) next.add(id);
  }
  return next;
}

/** 切换单条目标的选中状态 */
export function toggleIdSelection(selected: ReadonlySet<string>, id: string): Set<string> {
  const next = new Set(selected);
  if (next.has(id)) {
    next.delete(id);
  } else {
    next.add(id);
  }
  return next;
}

/** 对当前筛选可见列表执行全选 / 取消全选（保留筛选外已勾选项，仅切换当前可见集） */
export function toggleVisibleSelection(
  selected: ReadonlySet<string>,
  visibleIds: readonly string[],
): Set<string> {
  if (visibleIds.length === 0) return new Set(selected);
  const allSelected = visibleIds.every((id) => selected.has(id));
  const next = new Set(selected);
  if (allSelected) {
    for (const id of visibleIds) {
      next.delete(id);
    }
  } else {
    for (const id of visibleIds) {
      next.add(id);
    }
  }
  return next;
}

/** 计算当前可见列表的多选勾选态（供表头全选框 checked / indeterminate 使用） */
export function computeSelectionSummary(
  selected: ReadonlySet<string>,
  visibleIds: readonly string[],
): TargetSelectionSummary {
  let selectedVisibleCount = 0;
  for (const id of visibleIds) {
    if (selected.has(id)) selectedVisibleCount++;
  }
  return {
    totalSelected: selected.size,
    selectedVisibleCount,
    allVisibleSelected: visibleIds.length > 0 && selectedVisibleCount === visibleIds.length,
    someVisibleSelected: selectedVisibleCount > 0 && selectedVisibleCount < visibleIds.length,
  };
}

/** 汇总待批量删除目标的协议分布、中国四网提示计数与前 N 条预览 */
export function buildBatchDeletePreview(
  targets: readonly BatchDeleteTargetBrief[],
  selected: ReadonlySet<string>,
  maxPreview = 6,
): BatchDeletePreviewStats {
  const matched = targets.filter((t) => selected.has(t.id));
  const protoCounts = new Map<string, number>();
  let chinaCount = 0;
  for (const t of matched) {
    const p = (t.protocol || 'tcp').toUpperCase();
    protoCounts.set(p, (protoCounts.get(p) || 0) + 1);
    if (t.category === 'china_isp' || t.region === 'CN') {
      chinaCount++;
    }
  }
  const byProtocol = Array.from(protoCounts.entries())
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([protocol, count]) => ({ protocol, count }));
  const previewItems = matched.slice(0, Math.max(0, maxPreview));
  return {
    total: matched.length,
    byProtocol,
    chinaCount,
    previewItems,
    overflowCount: Math.max(0, matched.length - previewItems.length),
  };
}
