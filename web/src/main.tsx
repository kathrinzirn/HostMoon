import React from 'react';
import ReactDOM from 'react-dom/client';
import { ErrorBoundary } from './components/ErrorBoundary';
import { App } from './App';
import { installChunkRecovery } from './utils/chunkRecovery';
import './index.css';

installChunkRecovery();

// WebGL2 Liquid Glass tempo 仅在按需动态加载官方 WebGL2 组件时由 ensureQuickGlassTempo() 初始化，
// 避免首屏静态拉入 vendor-glass-core。

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ErrorBoundary label="应用界面发生意外错误，请点击重试恢复" minHeight={480}>
      <App />
    </ErrorBoundary>
  </React.StrictMode>,
);
