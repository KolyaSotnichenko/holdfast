// Збирає статичний сайт у web/dist. Його можна віддавати будь-яким вебсервером через HTTPS.
import { build } from 'esbuild'
import { createHash } from 'node:crypto'
import { cpSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'

const src = path.join(import.meta.dirname, 'src')
const dist = path.join(import.meta.dirname, 'dist')
const sdk = path.join(import.meta.dirname, '../sdk/ts')
rmSync(dist, { recursive: true, force: true })
mkdirSync(dist)

const common = { bundle: true, minify: true, format: 'esm', target: ['chrome111', 'firefox128', 'safari16.4'], legalComments: 'linked', logLevel: 'warning' }
await build({ ...common, entryPoints: [path.join(src, 'app.ts'), path.join(src, 'app.css')], outdir: dist })
await build({ ...common, format: 'iife', entryPoints: [path.join(sdk, 'src/worker.ts')], outfile: path.join(dist, 'worker.js') })
cpSync(path.join(sdk, 'dist/core.wasm.gz'), path.join(dist, 'core.wasm.gz'))
for (const f of ['index.html', 'manifest.webmanifest', 'icon.svg', 'icon-180.png', 'icon-512.png']) cpSync(path.join(src, f), path.join(dist, f))

const files = readdirSync(dist).filter(f => !f.endsWith('.txt')).sort()
const hash = createHash('sha256')
for (const f of files) hash.update(f).update(readFileSync(path.join(dist, f)))
const version = `holdfast-${hash.digest('hex').slice(0, 16)}`
writeFileSync(path.join(dist, 'sw.js'), readFileSync(path.join(src, 'sw.js'), 'utf8')
  .replace('__VERSION__', version).replace('__FILES__', JSON.stringify(['./', ...files.filter(f => f !== 'index.html')])))
const total = files.reduce((n, f) => n + readFileSync(path.join(dist, f)).length, 0)
console.log(`web/dist: ${files.length} файлів, ${(total / 1e6).toFixed(2)} МБ, ${version}`)
