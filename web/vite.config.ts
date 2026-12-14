import { createHash } from 'node:crypto'
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { fileURLToPath, URL } from 'node:url'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import { noticeInputs } from '../deploy/notices/vite.mjs'
import tailwindcss from '@tailwindcss/vite'

/** 构建清空 outDir 后保留 .gitkeep，确保干净检出时 Go `//go:embed all:dist` 仍可编译 */
function keepDistGitkeep(outDir: string): Plugin {
  return {
    name: 'hostmoon-keep-dist-gitkeep',
    closeBundle() {
      const dir = resolve(fileURLToPath(new URL('.', import.meta.url)), outDir)
      mkdirSync(dir, { recursive: true })
      writeFileSync(resolve(dir, '.gitkeep'), '')
    },
  }
}

/** 标签页按系统主题着色，页面里的同一只猫按所在区域着色。首帧与 React 共用这份图形。 */
function inlineBrand(): Plugin {
  const source = new URL('./public/favicon.svg', import.meta.url)
  return {
    name: 'hostmoon-inline-brand',
    transformIndexHtml(html) {
      const svg = readFileSync(source, 'utf8')
      const shapes = svg.match(/<g id="symbol">([\s\S]*?)<\/g>/)?.[1]
      if (!shapes || !shapes.includes('id="cat"') || !shapes.includes('id="moon"')) {
        throw new Error('favicon.svg 缺少守夜猫图形')
      }
      const mark = shapes.replace('id="cat"', 'class="hm-logo-cat"')
        .replace('id="moon"', 'class="hm-logo-moon"')
      return html.replace('<!-- hm-brand-art -->', mark)
    },
  }
}

/** 标签栏和桌面图标使用同一内容版本的目录。保留根路径，兼容旧书签和浏览器的自动探测。 */
function versionedIcons(): Plugin {
  const root = new URL('./public/', import.meta.url)
  const names = readdirSync(root).filter(name =>
    /^(favicon(-\d+)?\.png|favicon\.svg|icon-(maskable-)?\d+\.png|safari-pinned-tab\.svg|manifest\.webmanifest)$/.test(name),
  ).sort()
  const icons = names.map(name => ({ name, source: readFileSync(new URL(name, root)) }))
  const hash = createHash('sha256')
  for (const { name, source } of icons) hash.update(name).update(source)
  const version = hash.digest('hex').slice(0, 12)
  const directory = `assets/icons-${version}`
  return {
    name: 'hostmoon-versioned-icons',
    apply: 'build',
    buildStart() {
      for (const { name, source } of icons) {
        this.emitFile({ type: 'asset', fileName: `${directory}/${name}`, source })
      }
      const touch = readFileSync(new URL('icon-180.png', root))
      for (const fileName of ['apple-touch-icon.png', 'apple-touch-icon-precomposed.png']) {
        this.emitFile({ type: 'asset', fileName, source: touch })
      }
    },
    transformIndexHtml(html) {
      for (const name of names) {
        html = html.replaceAll(`href="/${name}"`, `href="/${directory}/${name}"`)
      }
      // Go 用此路径为分享预览补全站点域名。
      return html.replace('content="/icon-512.png"', `content="/icon-512.png?v=${version}"`)
    },
  }
}

const OUT_DIR = '../internal/server/webembed/dist'

export default defineConfig({
  plugins: [react(), tailwindcss(), noticeInputs(), inlineBrand(), versionedIcons(), keepDistGitkeep(OUT_DIR)],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  build: {
    outDir: OUT_DIR,
    emptyOutDir: true,
    sourcemap: false,
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (id.includes('node_modules/react/') || id.includes('node_modules/react-dom/') || id.includes('node_modules/scheduler/')) {
            return 'vendor-react';
          }
          if (id.includes('node_modules/lucide-react/')) {
            return 'vendor-icons';
          }
          if (
            id.includes('/src/components/liquid-glass/engine.ts') ||
            id.includes('/src/components/liquid-glass/dom-snapshot.ts') ||
            id.includes('/src/components/liquid-glass/glass-layer.tsx')
          ) {
            return 'vendor-glass-core';
          }
          // hm:if webssh
          if (id.includes('node_modules/@xterm/')) {
            return 'vendor-xterm';
          }
          // hm:end
          if (id.includes('node_modules/echarts/') || id.includes('node_modules/zrender/')) {
            return 'vendor-echarts';
          }
          // hm:if network
          if (id.includes('world-atlas/countries-110m')) {
            return 'vendor-worldmap-110m';
          }
          if (id.includes('world-atlas/countries-50m')) {
            return 'vendor-worldmap-50m';
          }
          if (id.includes('world-atlas') || id.includes('topojson-client')) {
            return 'vendor-worldmap';
          }
          // hm:end
          return undefined;
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:18930',
        ws: true,
      },
      '/bootstrap': 'http://127.0.0.1:18930',
    },
  },
})
