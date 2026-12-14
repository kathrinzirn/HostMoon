export type RetentionDraft = { metrics: string; network: string };

export const retentionFields: {
  key: keyof RetentionDraft;
  label: string;
  short: string;
  detail: string;
  presets: number[];
}[] = [
  {
    key: 'metrics', label: '节点监控', short: '监控', presets: [90, 180, 365],
    detail: '1 分钟和 1 小时聚合数据',
  },
  // hm:if network
  {
    key: 'network', label: '网络探测', short: '网络', presets: [180, 365, 730],
    detail: '5 分钟和 1 小时聚合数据、直方图',
  },
  // hm:end
];

export function retentionDraft(item?: { metrics_keep_days: number; network_keep_days: number }): RetentionDraft {
  return {
    metrics: item && item.metrics_keep_days > 0 ? String(item.metrics_keep_days) : '',
    network: item && item.network_keep_days > 0 ? String(item.network_keep_days) : '',
  };
}

// 存储接口整体保存两项保留期。重置时只清空当前构建提供的编辑项，原样带回其余历史配置。
export function resetRetention(saved: RetentionDraft): RetentionDraft {
  const next = { ...saved };
  for (const { key } of retentionFields) next[key] = '';
  return next;
}

export function describeRetention(metrics: number, network: number) {
  const days = { metrics, network };
  return retentionFields.map(({ key, label }) => `${label} ${days[key] ? days[key] + ' 天' : '跟随全局'}`).join('，');
}
