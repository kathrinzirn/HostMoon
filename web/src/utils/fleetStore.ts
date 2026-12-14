import { useSyncExternalStore } from 'react';

const listeners = new Set<() => void>();
let currentLiveFleet: any = null;

/** 发布最新实时 fleet 遥测快照，仅通知实际订阅实时数据的局部宿主组件 */
export function publishLiveFleet(fleet: any): void {
  if (Object.is(currentLiveFleet, fleet)) return;
  currentLiveFleet = fleet;
  listeners.forEach((listener) => listener());
}

/** 读取当前实时 fleet 遥测快照 */
export function getLiveFleetSnapshot(): any {
  return currentLiveFleet;
}

function subscribeLiveFleet(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** 通过 useSyncExternalStore 订阅实时 fleet 快照，组件卸载时自动退订 */
export function useLiveFleet(): any {
  return useSyncExternalStore(subscribeLiveFleet, getLiveFleetSnapshot, () => null);
}
