// Збирає ядро Go для браузера: sdk/ts/dist/core.wasm.gz і wasm_exec.js, який дає сам Go.
import { execFileSync } from 'node:child_process'
import { copyFileSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { gzipSync } from 'node:zlib'
import path from 'node:path'

const root = path.join(import.meta.dirname, '..')
const dist = path.join(root, 'sdk/ts/dist')
mkdirSync(dist, { recursive: true })

const raw = path.join(dist, 'core.wasm')
execFileSync('go', ['build', '-trimpath', '-ldflags=-s -w', '-o', raw, './cmd/holdfast-web'], {
  cwd: root,
  env: { ...process.env, GOOS: 'js', GOARCH: 'wasm' },
  stdio: 'inherit'
})
// Стискаємо самі, щоб розмір не залежав від налаштувань вебсервера.
const packed = gzipSync(readFileSync(raw), { level: 9 })
writeFileSync(raw + '.gz', packed)
rmSync(raw)
const goroot = execFileSync('go', ['env', 'GOROOT'], { encoding: 'utf8', cwd: root }).trim()
copyFileSync(path.join(goroot, 'lib/wasm/wasm_exec.js'), path.join(dist, 'wasm_exec.js'))
console.log(`core.wasm.gz: ${(packed.length / 1e6).toFixed(2)} МБ`)
