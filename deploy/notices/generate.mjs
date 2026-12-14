// Run at the repository root after the release build, before npm directories are removed.
import { execFileSync } from 'node:child_process'
import { readFileSync, readdirSync, renameSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'

const dist = process.argv[2] ?? 'dist'
const here = import.meta.dirname
const read = file => readFileSync(file, 'utf8')
const json = file => JSON.parse(read(file))
const go = (...args) => JSON.parse(execFileSync('go', args, { encoding: 'utf8' }))
const artifacts = readdirSync(dist).sort()
const binaries = artifacts.filter(f => /^hostmoon-(server|agent)(-(linux|darwin)-(amd64|arm64))?$/.test(f))
if (!binaries.length) throw new Error('No HostMoon binaries found in ' + dist)

const sections = ['THIRD-PARTY NOTICES\n\nThe following notices apply to the named third-party components. ' +
  'Shared texts are printed once in the appendix. Upstream notices may also describe files outside these builds.']
const texts = new Map()
function component(name, license, upstream, source, files) {
  if (!license || !Object.keys(files).some(f => /^licen[cs]e(?:\.(md|txt))?(?: \(.+\))?$/i.test(f))) {
    throw new Error('Missing license for ' + name)
  }
  const refs = []
  for (const [file, text] of Object.entries(files)) {
    if (!text.trim()) throw new Error('Empty notice for ' + name)
    if (!texts.has(text)) texts.set(text, 'L' + (texts.size + 1))
    refs.push(file + ' [' + texts.get(text) + ']')
  }
  sections.push([name + ' • ' + license, 'Upstream  ' + upstream, 'Source    ' + source, ...refs].join('\n'))
}

function notices(dir, extra = []) {
  const files = {}
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (!/^(?:licen[cs]es?|copying|copyright(?:notice)?|notices?|patents|third[_-]party[_-]notices)\b/i.test(entry.name)) continue
    if (entry.isFile()) extra.push(entry.name)
    else if (entry.isDirectory()) {
      for (const f of readdirSync(join(dir, entry.name))) extra.push(entry.name + '/' + f)
    }
  }
  for (const f of extra.sort()) files[f] = read(join(dir, f))
  return files
}

const { GOROOT, GOMODCACHE, GOVERSION } = go('env', '-json', 'GOROOT', 'GOMODCACHE', 'GOVERSION')
const goLabels = Object.entries(json(join(here, 'go-licenses.json')))
const linked = new Map()
for (const file of binaries) {
  const info = go('version', '-m', '-json', join(dist, file))
  if (info.GoVersion !== GOVERSION || info.Main.Path !== 'hostmoon') throw new Error('Unexpected build ' + file)
  for (const dep of info.Deps) {
    const id = dep.Path + '@' + dep.Version
    if (dep.Replace || !dep.Sum) throw new Error('Review replacement or local dependency ' + id)
    if (!linked.has(id)) linked.set(id, { dep, targets: [] })
    linked.get(id).targets.push(file)
  }
}
sections.push('Go runtime and linked modules\n\n' + binaries.join('\n'))
component('Go runtime ' + GOVERSION.slice(2), 'BSD-3-Clause', 'https://go.dev/', 'https://go.dev/dl/' + GOVERSION + '.src.tar.gz', notices(GOROOT))
for (const [id, { dep, targets }] of [...linked].sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0)) {
  const { Path: path, Version: version, Sum: sum } = dep
  const mod = path.replace(/[A-Z]/g, c => '!' + c.toLowerCase())
  const zip = mod + '/@v/' + version + '.zip'
  if (read(join(GOMODCACHE, 'cache/download', zip + 'hash')).trim() !== sum) throw new Error('Module checksum mismatch ' + id)
  const label = goLabels.find(([, modules]) => modules.includes(path))?.[0]
  const extra = path === 'github.com/go-webauthn/x' ? ['crypto/secp256k1/LICENSE', 'revoke/LICENSE'] : []
  const upstream = path.startsWith('github.com/') ? 'https://' + path.replace(/\/v\d+$/, '') :
    path.startsWith('modernc.org/') ? 'https://gitlab.com/cznic/' + path.split('/')[1] : 'https://' + path
  component(id, label, upstream, 'https://proxy.golang.org/' + zip, notices(join(GOMODCACHE, mod + '@' + version), extra))
  if (id === 'github.com/google/go-tpm@v0.9.8') {
    sections.push('Copyright (c) 2018, Google LLC All rights reserved.\nCopyright (c) 2019, Google LLC All rights reserved.')
  }
  sections.push('Linked by  ' + targets.join(', '))
  if (path === 'github.com/hashicorp/yamux') {
    sections.push('The MPL-2.0 source for yamux is available from the versioned Source URL above or from\n' +
      'https://github.com/hashicorp/yamux/archive/refs/tags/' + version + '.zip')
  }
}

function npmPackages(app, paths, fallback) {
  const lock = json(join(app, 'package-lock.json')).packages
  if (!paths.size) throw new Error('Missing bundle inputs for ' + app)
  for (const path of [...paths].sort()) {
    const entry = lock[path]
    if (!entry?.resolved?.startsWith('https://registry.npmjs.org/')) throw new Error('Unknown package ' + path)
    const dir = join(app, path)
    const pkg = json(join(dir, 'package.json'))
    const id = pkg.name + '@' + pkg.version
    if (entry.version !== pkg.version || !path.endsWith('/' + pkg.name)) throw new Error('Stale package ' + id)
    const files = notices(dir)
    // Only the Vite browser helpers are embedded, not the build tool's own dependency graph.
    if (pkg.name === 'vite') files['LICENSE.md'] = files['LICENSE.md'].split('# Licenses of bundled dependencies')[0]
    const repo = (pkg.repository?.url ?? pkg.repository ?? pkg.homepage).replace(/^git\+/, '').replace(/^github:/, 'https://github.com/')
    component(id, pkg.license, repo, entry.resolved, files)
  }
}

if (binaries.some(file => file.startsWith('hostmoon-server'))) {
  sections.push('Embedded web application • JavaScript, CSS and map assets\nVite browser helpers and Tailwind CSS are included here for their emitted runtime code and styles.')
  npmPackages('web', new Set(json('web/node_modules/.hostmoon-bundle.json')))
  sections.push(read(join(here, 'web-credits.txt')))
}
sections.push('Upstream license and notice texts')
for (const [text, id] of texts) sections.push('[' + id + ']\n' + text)
const output = join(dist, 'THIRD-PARTY-NOTICES.txt')
const tmp = output + '.' + process.pid + '.tmp'
writeFileSync(tmp, sections.join('\n\n') + '\n')
renameSync(tmp, output)
