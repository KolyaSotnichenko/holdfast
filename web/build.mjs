// Збирає статичний сайт у web/dist. Його можна віддавати будь-яким вебсервером через HTTPS.
import { build } from 'esbuild'
import { createHash } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { cpSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'

const src = path.join(import.meta.dirname, 'src')
const dist = path.join(import.meta.dirname, 'dist')
const sdk = path.join(import.meta.dirname, '../sdk/ts')
rmSync(dist, { recursive: true, force: true })
mkdirSync(dist)

const common = { bundle: true, minify: true, format: 'esm', target: ['chrome111', 'firefox128', 'safari16.4'], legalComments: 'none', metafile: true, logLevel: 'warning' }
// Код рамки з чужим сайтом. Політика сторінки пускає в неї лише його, за хешем.
const frame = (await build({ ...common, format: 'iife', entryPoints: [path.join(src, 'frame.ts')], write: false })).outputFiles[0].text.trim()
const page = await build({ ...common, splitting: true, chunkNames: 'chunk-[hash]', define: { FRAME_CODE: JSON.stringify(frame) },
  entryPoints: [path.join(src, 'app.ts'), path.join(src, 'site.ts'), path.join(src, 'app.css')], outdir: dist })
await build({ ...common, format: 'iife', entryPoints: [path.join(sdk, 'src/worker.ts')], outfile: path.join(dist, 'worker.js') })
cpSync(path.join(sdk, 'dist/core.wasm.gz'), path.join(dist, 'core.wasm.gz'))
for (const f of ['index.html', 'manifest.webmanifest', 'icon.svg', 'icon-180.png', 'icon-512.png']) cpSync(path.join(src, f), path.join(dist, f))
writeFileSync(path.join(dist, 'site.html'), readFileSync(path.join(src, 'site.html'), 'utf8')
  .replace('__FRAME_HASH__', `sha256-${createHash('sha256').update(frame).digest('base64')}`))

// Ліцензії бібліотек, які потрапили на сторінку. Невідому або копілефтну не пропускаємо.
const roots = new Set(Object.keys(page.metafile.inputs).map(f => f.match(/^.*node_modules\/(@[^/]+\/)?[^/]+/)?.[0]).filter(f => f !== undefined))
const goroot = execFileSync('go', ['env', 'GOROOT'], { encoding: 'utf8' }).trim()
let licenses = `Go (BSD-3-Clause)\n\n${readFileSync(path.join(goroot, 'LICENSE'), 'utf8')}\n`
for (const dir of [...roots].sort()) {
  const { name, version, license } = JSON.parse(readFileSync(path.join(dir, 'package.json'), 'utf8'))
  if (!/\b(MIT|Apache-2\.0|BSD-[23]-Clause|ISC|0BSD)\b/.test(license)) throw new Error(`${name}: license ${license}`)
  licenses += `${name} ${version} (${license})\n\n`
  for (const f of readdirSync(dir).filter(f => /^licen[sc]e/i.test(f) && existsSync(path.join(dir, f)))) licenses += readFileSync(path.join(dir, f), 'utf8') + '\n'
}
writeFileSync(path.join(dist, 'licenses.txt'), licenses)

const files = readdirSync(dist).filter(f => !f.endsWith('.txt')).sort()
const hash = createHash('sha256')
for (const f of files) hash.update(f).update(readFileSync(path.join(dist, f)))
const version = `holdfast-${hash.digest('hex').slice(0, 16)}`
writeFileSync(path.join(dist, 'sw.js'), readFileSync(path.join(src, 'sw.js'), 'utf8')
  .replace('__VERSION__', version).replace('__FILES__', JSON.stringify(['./', ...files.filter(f => f !== 'index.html')])))
const total = files.reduce((n, f) => n + readFileSync(path.join(dist, f)).length, 0)
console.log(`Бібліотек на сторінці: ${roots.size}`)
console.log(`web/dist: ${files.length} файлів, ${(total / 1e6).toFixed(2)} МБ, ${version}`)
