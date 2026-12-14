import React, { Suspense, useCallback, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { GlassButton } from '@/components/ui/GlassPrimitives';
import {
  bumpLazyRetryEpoch,
  getLazyRetryEpoch,
  isChunkLoadError,
  loadWithChunkRecovery,
  triggerChunkReload,
} from '@/utils/chunkRecovery';

interface LazyEntryState<T extends React.ComponentType<any>> {
  status: 'idle' | 'pending' | 'resolved' | 'rejected';
  Component: T | null;
  promise: Promise<void> | null;
  error: unknown;
  failedEpoch: number;
}

/**
 * 可恢复的懒加载组件包装器（替代原生 React.lazy）：
 * - 失败时自动区分版本漂移/鉴权重定向与网络瞬断，执行单次短重试或防循环整页重载；
 * - 不像原生 React.lazy 永久锁定 rejected Promise，点击重试或切离后重返路由会重新触发加载。
 */
export function lazyWithRetry<T extends React.ComponentType<any>>(
  loader: () => Promise<{ default: T }>,
  placeholder?: React.ReactNode,
): React.FC<React.ComponentProps<T>> {
  const entry: LazyEntryState<T> = {
    status: 'idle',
    Component: null,
    promise: null,
    error: null,
    failedEpoch: -1,
  };

  function readComponent(): React.ComponentType<any> | null {
    if (entry.status === 'resolved' && entry.Component) {
      return entry.Component;
    }
    const epoch = getLazyRetryEpoch();
    if (entry.status === 'rejected' && entry.failedEpoch === epoch) {
      throw entry.error;
    }
    if (entry.status !== 'pending' || !entry.promise) {
      entry.status = 'pending';
      entry.error = null;
      entry.promise = loadWithChunkRecovery(loader).then(
        (mod) => {
          entry.status = 'resolved';
          entry.Component = mod.default;
          entry.promise = null;
          entry.error = null;
        },
        (err) => {
          entry.status = 'rejected';
          entry.error = err;
          entry.promise = null;
          entry.failedEpoch = getLazyRetryEpoch();
        },
      );
    }
    return null;
  }

  // 一级路由有自己的加载状态。模块一就绪即可换页，不必等待 Suspense 的面板揭示节流。
  // 捕获本次 promise，避免极快的缓存命中在 effect 订阅前已经完成。
  if (placeholder !== undefined) {
    return function LazyView(props) {
      const Component = readComponent();
      const pending = entry.promise;
      const [, refresh] = React.useReducer(n => n + 1, 0);
      React.useEffect(() => {
        if (!pending) return;
        let active = true;
        void pending.then(() => { if (active) refresh(); });
        return () => { active = false; };
      }, [pending]);
      return Component ? <Component {...props} /> : <>{placeholder}</>;
    };
  }

  return function LazyWrapper(props) {
    const Component = readComponent();
    if (!Component) throw entry.promise;
    return <Component {...props} />;
  };
}

interface ErrorBoundaryProps {
  children: React.ReactNode;
  label?: string;
  minHeight?: React.CSSProperties['minHeight'];
  onRetry?: () => void;
}

interface ErrorBoundaryState {
  hasError: boolean;
  isChunkError: boolean;
  reloading: boolean;
  retryKey: number;
}

export class ErrorBoundary extends React.Component<ErrorBoundaryProps, ErrorBoundaryState> {
  constructor(props: ErrorBoundaryProps) {
    super(props);
    this.state = { hasError: false, isChunkError: false, reloading: false, retryKey: 0 };
  }

  static getDerivedStateFromError(error: unknown): Partial<ErrorBoundaryState> {
    return { hasError: true, isChunkError: isChunkLoadError(error) };
  }

  componentDidCatch(error: unknown) {
    if (isChunkLoadError(error) && triggerChunkReload()) {
      this.setState({ reloading: true });
    }
  }

  componentWillUnmount() {
    if (this.state.hasError) {
      bumpLazyRetryEpoch();
    }
  }

  private handleRetry = () => {
    bumpLazyRetryEpoch();
    if (this.state.isChunkError) {
      this.setState({ reloading: true });
      triggerChunkReload({ force: true });
      return;
    }
    this.props.onRetry?.();
    this.setState((prev) => ({
      hasError: false,
      isChunkError: false,
      reloading: false,
      retryKey: prev.retryKey + 1,
    }));
  };

  render() {
    if (this.state.hasError) {
      const message = this.state.reloading
        ? '检测到页面资源更新，正在重新加载…'
        : this.state.isChunkError
          ? '页面版本已更新或网络连接中断，请刷新加载最新模块'
          : this.props.label || '模块加载失败，请检查网络连接后重试';
      const actionLabel = this.state.isChunkError ? '刷新页面' : '重试加载';
      return (
        <div
          style={this.props.minHeight ? { minHeight: this.props.minHeight } : undefined}
          className="hm-card w-full p-6 sm:p-8 flex flex-col items-center justify-center gap-4 text-center text-xs text-[var(--hm-muted)]"
        >
          <span className="max-w-md break-words text-[13px] leading-relaxed text-[var(--hm-text-secondary)]">
            {message}
          </span>
          <GlassButton
            size="md"
            material="tinted"
            disabled={this.state.reloading}
            icon={<RefreshCw className={this.state.reloading ? 'animate-spin' : undefined} />}
            iconPosition="start"
            onClick={this.handleRetry}
            className="hm-primary"
          >
            {actionLabel}
          </GlassButton>
        </div>
      );
    }
    return <React.Fragment key={this.state.retryKey}>{this.props.children}</React.Fragment>;
  }
}

interface RetryableLazyProps<P> {
  loader: () => Promise<{ default: React.ComponentType<P> }>;
  props: P;
  fallback: React.ReactNode;
  errorLabel: string;
  minHeight?: React.CSSProperties['minHeight'];
}

export function RetryableLazy<P extends object>({
  loader,
  props,
  fallback,
  errorLabel,
  minHeight,
}: RetryableLazyProps<P>) {
  const [LazyComp, setLazyComp] = useState<React.FC<P>>(() => lazyWithRetry(loader));
  const [nonce, setNonce] = useState(0);

  const handleRetry = useCallback(() => {
    bumpLazyRetryEpoch();
    setLazyComp(() => lazyWithRetry(loader));
    setNonce((n) => n + 1);
  }, [loader]);

  return (
    <ErrorBoundary label={errorLabel} minHeight={minHeight} onRetry={handleRetry}>
      <Suspense fallback={fallback}>
        <LazyComp key={nonce} {...props} />
      </Suspense>
    </ErrorBoundary>
  );
}
