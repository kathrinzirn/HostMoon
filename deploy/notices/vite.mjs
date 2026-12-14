import { writeFileSync } from 'node:fs'
import { join } from 'node:path'

// Keep the inputs outside the embedded web root. Retain only modules that emitted code.
export function noticeInputs() {
  let root
  return {
    name: 'hostmoon-notice-inputs',
    apply: 'build',
    configResolved(config) { root = config.root },
    writeBundle(_options, bundle) {
      const packages = new Set()
      for (const item of Object.values(bundle)) {
        if (item.type === 'asset' && item.fileName.endsWith('.css') && item.source.includes('tailwindcss v')) {
          packages.add('node_modules/tailwindcss')
        }
        for (const [id, info] of Object.entries(item.modules ?? {})) {
          if (!info.renderedLength) continue
          const dir = id.replaceAll('\\', '/').match(/(?:^|\/)(node_modules\/(?:@[^/]+\/)?[^/?]+(?:\/node_modules\/(?:@[^/]+\/)?[^/?]+)*)/)
          if (dir) packages.add(dir[1])
          if (id.startsWith('\0vite/')) packages.add('node_modules/vite')
        }
      }
      writeFileSync(join(root, 'node_modules/.hostmoon-bundle.json'), JSON.stringify([...packages].sort()))
    },
  }
}
