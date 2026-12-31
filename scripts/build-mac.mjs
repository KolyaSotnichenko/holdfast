// Збирає Holdfast.app для macOS. Потрібні macOS, Go та інструменти командного рядка Xcode.
//
//   node scripts/build-mac.mjs          випуск для Intel і Apple Silicon, app/dist/Holdfast-ВЕРСІЯ-mac.zip
//   node scripts/build-mac.mjs --test   окремий застосунок для app/test/mac.mjs, лише для цього процесора
//
// HOLDFAST_SIGN це сертифікат Developer ID. Без нього підпис локальний, і macOS про це попереджає.
import { execFileSync } from 'node:child_process'
import { cpSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'

const root = path.join(import.meta.dirname, '..')
const test = process.argv.includes('--test')
const out = path.join(root, 'app/dist')
const bundle = path.join(out, test ? 'Holdfast Test.app' : 'Holdfast.app')
const contents = path.join(bundle, 'Contents')
const run = (cmd, args, env = {}) => { execFileSync(cmd, args, { stdio: 'inherit', cwd: root, env: { ...process.env, ...env } }) }
const { version } = JSON.parse(readFileSync(path.join(root, 'package.json'), 'utf8'))

rmSync(bundle, { recursive: true, force: true })
mkdirSync(path.join(contents, 'MacOS'), { recursive: true })
cpSync(path.join(root, 'web/dist-app'), path.join(contents, 'Resources/web'), { recursive: true })

const program = path.join(contents, 'MacOS/Holdfast')
const parts = (test ? [process.arch === 'arm64' ? 'arm64' : 'amd64'] : ['arm64', 'amd64']).map(arch => {
  const file = path.join(out, `holdfast-app-${arch}`)
  run('go', ['build', '-trimpath', '-ldflags=-s -w', ...(test ? ['-tags', 'apptest'] : []), '-o', file, './cmd/holdfast-app'],
    { CGO_ENABLED: '1', GOOS: 'darwin', GOARCH: arch, MACOSX_DEPLOYMENT_TARGET: '13.0' })
  return file
})
run('lipo', ['-create', '-output', program, ...parts])
for (const p of parts) rmSync(p)

const icons = path.join(out, 'icon.iconset')
mkdirSync(icons, { recursive: true })
for (const size of [16, 32, 128, 256]) {
  for (const scale of [1, 2]) {
    run('sips', ['-z', String(size * scale), String(size * scale), path.join(root, 'web/src/icon-512.png'), '--out', path.join(icons, `icon_${size}x${size}${scale === 2 ? '@2x' : ''}.png`)])
  }
}
run('iconutil', ['-c', 'icns', '-o', path.join(contents, 'Resources/icon.icns'), icons])
rmSync(icons, { recursive: true })

const id = `com.github.kolyasotnichenko.holdfast.${test ? 'test' : 'app'}`
writeFileSync(path.join(contents, 'Info.plist'), `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleIdentifier</key><string>${id}</string>
  <key>CFBundleName</key><string>${test ? 'Holdfast Test' : 'Holdfast'}</string>
  <key>CFBundleExecutable</key><string>Holdfast</string>
  <key>CFBundleIconFile</key><string>icon</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>${version}</string>
  <key>CFBundleVersion</key><string>${version}</string>
  <key>CFBundleDevelopmentRegion</key><string>uk</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.social-networking</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSLocalNetworkUsageDescription</key><string>Хост вашого чату або сайту може стояти у вашій домашній мережі.</string>
  <key>CFBundleURLTypes</key>
  <array><dict>
    <key>CFBundleURLName</key><string>${id}</string>
    <key>CFBundleURLSchemes</key><array><string>${test ? 'holdfast-test' : 'holdfast'}</string></array>
  </dict></array>
</dict>
</plist>
`)
const identity = process.env.HOLDFAST_SIGN
run('codesign', ['--force', '--sign', identity ?? '-', ...(identity ? ['--options', 'runtime', '--timestamp'] : []), bundle])
run('codesign', ['--verify', '--strict', bundle])
if (!test) run('ditto', ['-c', '-k', '--keepParent', bundle, path.join(out, `Holdfast-${version}-mac.zip`)])
