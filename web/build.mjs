// Збирає статичний сайт у web/dist. Його можна віддавати будь-яким вебсервером через HTTPS.
// З --app збирає ті самі сторінки для застосунку, у web/dist-app (GUI-1).
import { build } from 'esbuild'
import { createHash } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { cpSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import { inviteOf, shortPage } from './short.ts'

const src = path.join(import.meta.dirname, 'src')
const app = process.argv.includes('--app')
// Сюди ведуть посилання, які створює застосунок, і звідси він дізнається перший хост (HOST-7e).
const home = 'https://kolyasotnichenko.github.io/holdfast/'
const dist = path.join(import.meta.dirname, app ? 'dist-app' : 'dist')
const sdk = path.join(import.meta.dirname, '../sdk/ts')
rmSync(dist, { recursive: true, force: true })
mkdirSync(dist)

const common = { bundle: true, minify: true, format: 'esm', target: ['chrome111', 'firefox128', 'safari16.4'], legalComments: 'none', metafile: true, logLevel: 'warning' }
// Код рамки з чужим сайтом. Політика сторінки пускає в неї лише його, за хешем.
const frame = (await build({ ...common, format: 'iife', entryPoints: [path.join(src, 'frame.ts')], write: false })).outputFiles[0].text.trim()
// У назвах є хеш вмісту: кеш старої збірки не підсуне сторінці чуже ядро (SITE-9a).
const named = (name, data) => name.replace('.', `-${createHash('sha256').update(data).digest('hex').slice(0, 8)}.`)
const worker = (await build({ ...common, format: 'iife', entryPoints: [path.join(sdk, 'src/worker.ts')], write: false })).outputFiles[0].contents
const core = readFileSync(path.join(sdk, 'dist/core.wasm.gz'))
const workerName = named('worker.js', worker)
// Пакувальники Android по-своєму розуміють .gz, тому в застосунку інша назва.
const coreName = named(app ? 'core.wasmz' : 'core.wasm.gz', core)
writeFileSync(path.join(dist, workerName), worker)
writeFileSync(path.join(dist, coreName), core)
const page = await build({ ...common, splitting: true, chunkNames: 'chunk-[hash]', entryNames: '[name]-[hash]',
  define: { FRAME_CODE: JSON.stringify(frame), WORKER: JSON.stringify(`./${workerName}`), CORE: JSON.stringify(`./${coreName}`), APP: String(app), HOME: JSON.stringify(home) },
  entryPoints: [path.join(src, 'app.ts'), path.join(src, 'site.ts'), path.join(src, 'app.css')], outdir: dist })
const built = name => readdirSync(dist).find(f => f.startsWith(`${name.split('.')[0]}-`) && f.endsWith(name.slice(name.indexOf('.'))))
const html = name => (app ? forApp : s => s)(readFileSync(path.join(src, name), 'utf8')).replace(/(?<=")\.\/((?:app|site)\.(?:js|css))(?=")/g, (_, f) => `./${built(f)}`)
// Застосунок бере з інтернету лише один файл. Значок і маніфест показує ОС.
function forApp (s) { return s.replace("connect-src 'self'", `connect-src 'self' ${home}start.txt`).replace(/<link rel="(manifest|apple-touch-icon)".*\n/g, '') }
writeFileSync(path.join(dist, 'index.html'), html('index.html'))
for (const f of app ? ['icon.svg'] : ['manifest.webmanifest', 'icon.svg', 'icon-180.png', 'icon-512.png']) cpSync(path.join(src, f), path.join(dist, f))
writeFileSync(path.join(dist, 'site.html'), html('site.html')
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
if (!app) writeFileSync(path.join(dist, 'sw.js'), readFileSync(path.join(src, 'sw.js'), 'utf8')
  .replace('__VERSION__', version).replace('__FILES__', JSON.stringify(['./', ...files.filter(f => f !== 'index.html')])))
const total = files.reduce((n, f) => n + readFileSync(path.join(dist, f)).length, 0)
console.log(`Бібліотек на сторінці: ${roots.size}`)
console.log(`${path.relative(process.cwd(), dist)}: ${files.length} файлів, ${(total / 1e6).toFixed(2)} МБ, ${version}`)
// GitHub Pages відкриває first.html і за адресою без розширення.
if (!app && process.env.FIRST_SITE_LINK) {
  writeFileSync(path.join(dist, 'first.html'), shortPage(process.env.FIRST_SITE_LINK))
  // Звідси нова людина дізнається перший хост (HOST-7e). У кеш файл не потрапляє.
  writeFileSync(path.join(dist, 'start.txt'), inviteOf(process.env.FIRST_SITE_LINK))
  console.log('Коротка адреса: ./first')
}
