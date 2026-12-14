// Fails the build when the production bundle contains development-only code or an inline script (the CSP forbids
// inline scripts), or loads a script from another origin. Prints the size of the eagerly loaded JavaScript.
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { gzipSync } from 'node:zlib'

const dist = new URL('../dist', import.meta.url).pathname
const bad = []
const walk = (d) => {
  for (const f of readdirSync(d)) {
    const p = join(d, f)
    if (statSync(p).isDirectory()) walk(p)
    else if (/\.(js|mjs|css|html)$/.test(f)) {
      const s = readFileSync(p, 'utf8')
      if (/ReactQueryDevtools|TanStackRouterDevtools/.test(s)) bad.push(`${p}: devtools in the production bundle`)
      if (f.endsWith('.html') && /<script(?![^>]*\bsrc=)[^>]*>/.test(s)) bad.push(`${p}: inline <script>`)
      if (/data:(text|application)\/(javascript|css)/.test(s)) bad.push(`${p}: a data: URL script or stylesheet`)
    }
  }
}
walk(dist)
const index = readFileSync(join(dist, 'index.html'), 'utf8')
const srcs = [...index.matchAll(/<script\b[^>]*\bsrc=["']([^"']+)["']/g)].map((m) => m[1])
if (srcs.some((u) => !u.startsWith('/') || u.startsWith('//'))) bad.push('dist/index.html: a cross-origin script')

const assets = join(dist, 'assets')
const eager = [...index.matchAll(/assets\/([\w.-]+\.js)/g)].map((m) => m[1])
let raw = 0
let gz = 0
for (const f of eager) {
  const b = readFileSync(join(assets, f))
  raw += b.length
  gz += gzipSync(b).length
}
console.log(`eager JS (index.html): ${(raw / 1024).toFixed(1)} kB (gzip ${(gz / 1024).toFixed(1)} kB, ${eager.length} files)`)

if (bad.length) {
  console.error(bad.join('\n'))
  process.exit(1)
}
console.log('dist ok')
