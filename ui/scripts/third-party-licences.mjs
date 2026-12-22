// Writes the licence texts of what the web UI build embeds into the wisp binary, for the release archives:
//   node scripts/third-party-licences.mjs <output file>
// It takes every production dependency (a superset of what Vite bundles), the build tools whose runtime
// helpers end up in the bundle, and Ghostty, which ghostty-web ships compiled to WebAssembly. It fails on a
// package with no licence text: add the text as licences/<name>.txt ('/' in a scoped name becomes '__').
import { execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, readdirSync, readFileSync, realpathSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const ui = fileURLToPath(new URL('..', import.meta.url))
const out = process.argv[2]
if (!out) throw new Error('usage: third-party-licences.mjs <output file>')

const read = (path) => readFileSync(path, 'utf8').replace(/\r\n/g, '\n').trim()
const licenceFiles = (dir) =>
  readdirSync(dir)
    .filter((f) => /^(licen[cs]e|copying|notice)/i.test(f))
    .sort()
    .map((f) => read(join(dir, f)))
const vendored = (name) => join(ui, 'licences', `${name.replace('/', '__')}.txt`)
const manifest = (dir) => JSON.parse(read(join(dir, 'package.json')))
const entry = (name, version, licence, texts) => ({ name, version, licence, texts })

const listed = JSON.parse(execFileSync('pnpm', ['licenses', 'list', '--prod', '--json'], { cwd: ui, encoding: 'utf8' }))
const entries = []
const missing = []
for (const pkg of Object.values(listed).flat()) {
  for (const dir of pkg.paths) {
    let texts = licenceFiles(dir)
    if (!texts.length && existsSync(vendored(pkg.name))) texts = [read(vendored(pkg.name))]
    const { version } = manifest(dir)
    if (!texts.length) missing.push(`${pkg.name}@${version}`)
    entries.push(entry(pkg.name, version, pkg.license, texts))
  }
}
if (missing.length) throw new Error(`no licence text for ${missing.join(', ')}: add it in ui/licences/`)

// Vite's preload helpers and its bundler's runtime are copied into the output. Vite's licence file also lists
// what Vite itself bundles, which the output doesn't contain.
const vite = realpathSync(join(ui, 'node_modules', 'vite'))
const viteLicence = read(join(vite, 'LICENSE.md')).split('\n# Licenses of bundled dependencies')[0].trim()
entries.push(entry('vite', manifest(vite).version, 'MIT', [viteLicence]))
const rolldown = realpathSync(join(dirname(vite), 'rolldown'))
entries.push(entry('rolldown', manifest(rolldown).version, 'MIT', [read(join(rolldown, 'LICENSE'))]))
if (entries.some((e) => e.name === 'ghostty-web')) {
  entries.push(entry('ghostty (compiled into ghostty-web)', '', 'MIT and Unicode-3.0', [read(vendored('ghostty'))]))
}

entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
const rule = '='.repeat(100)
const sections = entries.map(
  (e) => `${rule}\n${[e.name, e.version].filter(Boolean).join(' ')} (${e.licence})\n${rule}\n\n${e.texts.join('\n\n')}\n`,
)
const header = 'Third-party software and fonts embedded in the wisp web UI, with their licences.\n'
mkdirSync(dirname(resolve(out)), { recursive: true })
writeFileSync(out, [header, ...sections].join('\n'))
console.log(`${out}: ${entries.length} components`)
