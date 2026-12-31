// Збирає застосунок для Android без Gradle: потрібні лише Android SDK і Java. Сторонніх бібліотек
// у ньому немає.
//
//   node scripts/build-android.mjs --debug     збірка для тестів, підписана тимчасовим ключем
//   node scripts/build-android.mjs             випуск. Ключ підпису: HOLDFAST_KEYSTORE і HOLDFAST_KEYSTORE_PASS
//   node scripts/build-android.mjs --unsigned  випуск без підпису
import { execFileSync } from 'node:child_process'
import { cpSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'

const root = path.join(import.meta.dirname, '..')
const src = path.join(root, 'app/android')
const out = path.join(root, 'app/dist')
const work = path.join(out, 'android')
const debug = process.argv.includes('--debug')
const unsigned = process.argv.includes('--unsigned')
const sdk = process.env.ANDROID_HOME ?? process.env.ANDROID_SDK_ROOT ?? path.join(os.homedir(), 'Library/Android/sdk')
const newest = (dir, ok = () => true) => {
  const all = readdirSync(path.join(sdk, dir)).filter(f => /^(android-)?[\d.]+$/.test(f) && ok(f))
  if (all.length === 0) throw new Error(`nothing suitable in ${sdk}/${dir}`)
  return path.join(sdk, dir, all.sort((a, b) => a.localeCompare(b, 'en', { numeric: true })).at(-1))
}
const tools = newest('build-tools')
const jar = path.join(newest('platforms', f => existsSync(path.join(sdk, 'platforms', f, 'android.jar'))), 'android.jar')
const run = (cmd, ...args) => { execFileSync(cmd, args, { stdio: 'inherit', cwd: work }) }
const tool = name => path.join(tools, name)

const { version } = JSON.parse(readFileSync(path.join(root, 'package.json'), 'utf8'))
const [major, minor, patch] = version.split('.').map(Number)

rmSync(work, { recursive: true, force: true })
mkdirSync(path.join(work, 'assets'), { recursive: true })
cpSync(path.join(root, 'web/dist-app'), path.join(work, 'assets/web'), { recursive: true })

run(tool('aapt2'), 'compile', '--dir', path.join(src, 'res'), '-o', 'res.zip')
run(tool('aapt2'), 'link', '-o', 'app.zip', '-I', jar, '--manifest', path.join(src, 'AndroidManifest.xml'), '-A', 'assets',
  '--min-sdk-version', '26', '--target-sdk-version', '34', '--version-code', String(major * 10_000 + minor * 100 + patch),
  '--version-name', version, ...(debug ? ['--debug-mode'] : []), 'res.zip')
const sources = readdirSync(path.join(src, 'src'), { recursive: true }).filter(f => f.endsWith('.java')).map(f => path.join(src, 'src', f))
run('javac', '-nowarn', '-encoding', 'utf8', '-source', '11', '-target', '11', '-classpath', jar, '-d', 'classes', ...sources)
const classes = readdirSync(path.join(work, 'classes'), { recursive: true }).filter(f => f.endsWith('.class')).map(f => path.join('classes', f))
run(tool('d8'), ...(debug ? ['--debug'] : ['--release']), '--lib', jar, '--min-api', '26', '--output', '.', ...classes)
run('zip', '-q', 'app.zip', 'classes.dex')
const apk = path.join(out, `holdfast-${version}${debug ? '-debug' : unsigned ? '-unsigned' : ''}.apk`)
run(tool('zipalign'), '-f', '-p', '4', 'app.zip', apk)
if (!unsigned) {
  let keystore = process.env.HOLDFAST_KEYSTORE
  const pass = debug ? 'android' : process.env.HOLDFAST_KEYSTORE_PASS
  if (debug) {
    keystore = path.join(work, 'debug.keystore')
    run('keytool', '-genkeypair', '-keystore', keystore, '-storepass', pass, '-alias', 'holdfast', '-keyalg', 'EC', '-groupname', 'secp256r1',
      '-validity', '10000', '-dname', 'CN=Holdfast debug')
  }
  if (!keystore || !pass) throw new Error('set HOLDFAST_KEYSTORE and HOLDFAST_KEYSTORE_PASS, or use --debug or --unsigned')
  execFileSync(tool('apksigner'), ['sign', '--ks', keystore, '--ks-key-alias', 'holdfast', '--ks-pass', 'env:PASS', apk],
    { stdio: 'inherit', env: { ...process.env, PASS: pass } })
}
rmSync(work, { recursive: true, force: true })
console.log(path.relative(process.cwd(), apk))
