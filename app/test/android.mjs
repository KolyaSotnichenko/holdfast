// T-GUI-1…T-GUI-4 на справжньому Android: встановлює debug-збірку на під'єднаний пристрій або
// емулятор. Вебсторінка Holdfast у цій перевірці не бере участі.
//
//   npm run build:app && node scripts/build-android.mjs --debug && node app/test/android.mjs
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdirSync, readdirSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import { cleanup, dump, log, root, until } from '../../web/test/hosts.mjs'
import { appIntent } from '../../web/src/browser.ts'
import { DENIED, HOME, network } from './common.mjs'

const { _android: android } = createRequire(import.meta.url)('playwright')
const PKG = 'com.github.kolyasotnichenko.holdfast'
const dist = path.join(root, 'app/dist')
const apk = path.join(dist, readdirSync(dist).find(f => f.endsWith('-debug.apk')))
const shots = process.env.SHOTS
const adb = (...args) => execFileSync('adb', args, { encoding: 'utf8', maxBuffer: 64 << 20 })
const sh = command => adb('shell', command)
const quote = s => `'${s.replaceAll("'", "'\\''")}'`

let failed = false
let device
try {
  const { url, code } = await network()
  try { adb('uninstall', PKG) } catch {}
  adb('install', '-r', apk)
  log('встановлено')
  ;[device] = await android.devices()
  device.setDefaultTimeout(60_000)

  let page
  const errors = []
  const start = async (intent = `-n ${PKG}/.MainActivity`) => {
    sh(`am start -W ${intent}`)
    const pid = Number(sh(`pidof ${PKG}`))
    // За назвою Playwright міг би віддати вікно вже зупиненого процесу.
    const view = await until('the web view', 60_000, () => device.webViews().find(v => v.pid() === pid))
    page = await view.page()
    page.setDefaultTimeout(60_000)
    page.on('console', m => { if (m.type() === 'error') errors.push(m.text()) })
  }
  const stop = () => { sh(`am force-stop ${PKG}`) }
  const shot = name => {
    if (shots === undefined) return
    mkdirSync(shots, { recursive: true })
    writeFileSync(path.join(shots, `android-${name}.png`), execFileSync('adb', ['exec-out', 'screencap', '-p'], { maxBuffer: 64 << 20 }))
  }
  const button = name => page.getByRole('button', { name, exact: true })
  const userKey = async () => {
    await button('Налаштування').click()
    const key = await page.locator('.key').textContent()
    assert.match(key, /^[0-9a-f]{64}$/)
    return key
  }

  // Щойно завантажений емулятор ще міняє теми системи й через це раз перестворює вікно.
  sh(`am start -W -n ${PKG}/.MainActivity`)
  await new Promise(resolve => setTimeout(resolve, 20_000))
  stop()

  // Посилання на сайт відкривають прямо в застосунку, а сайт пробує вилізти з рамки.
  await start(`-a android.intent.action.VIEW -d ${quote(`holdfast://site#${code}`)} ${PKG}`)
  const frame = page.frameLocator('iframe')
  // Playwright читає рамку так, ніби людина на неї натиснула, а після натискання сайту можна
  // відкрити браузер. Тому, доки він пробує вилізти, до рамки не торкаємося.
  await page.locator('iframe').waitFor()
  await new Promise(resolve => setTimeout(resolve, 15_000))
  const resumed = sh('dumpsys activity activities | grep -i resumedactivity')
  for (const line of ['Чужий сайт', ...DENIED]) await frame.getByText(line, { exact: true }).waitFor()
  assert.equal(new URL(page.url()).host, 'holdfast.invalid')
  assert.match(resumed, new RegExp(PKG), 'the site opened another app without a click')
  shot('site')
  log('сайт відкрито за посиланням, чужий сайт не дістався ні до моста, ні до інтернету')

  // Звідти хости вже відомі, тож чат створюється без кодів.
  await page.getByRole('link', { name: 'Зробити свій' }).click()
  await page.getByRole('heading', { name: 'Опублікувати сайт' }).waitFor()
  sh('input keyevent KEYCODE_BACK')
  await page.getByRole('heading', { name: 'Чати' }).waitFor()
  assert.equal(await page.getByText('Поділитися місцем').count(), 0, 'a phone must not offer to share space')
  // Рушій емулятора старий, і новий CSS колись лишив тут самі чорні літери.
  assert.equal(await page.locator('.button.main').first().evaluate(b => getComputedStyle(b).backgroundColor), 'rgb(29, 107, 87)')
  shot('home')
  await button('Створити чат').click()
  await page.getByLabel('Назва, яку бачите лише ви').fill('Родина')
  await button('Створити').click()
  await page.getByLabel('Як вас підписувати?').fill('Оля')
  await page.getByLabel('Повідомлення', { exact: true }).fill('Привіт із застосунку')
  await button('Надіслати').click()
  await page.locator('.msg[data-state=saved]').filter({ hasText: 'Привіт із застосунку' }).waitFor()
  shot('chat')
  log('повідомлення збережено')
  await button('Запросити').click()
  await page.locator('.qr').waitFor()
  await button('Назад').click()

  // Кнопка «Відкрити в застосунку» на сторінці в браузері (T-GUI-11).
  sh(`am start -W ${quote(appIntent(code, HOME).replace('//chat#', '//site#'))}`)
  await page.frameLocator('iframe').getByText('Чужий сайт').waitFor()
  await page.evaluate(() => { location.href = './index.html' })
  await page.getByRole('heading', { name: 'Чати' }).waitFor()
  log('кнопка з браузера відкриває застосунок')

  // «Поділитися» з іншої програми: звичайна адреса сторінки посеред тексту.
  sh(`am start -W -a android.intent.action.SEND -t text/plain --es android.intent.extra.TEXT ${quote(`Дивись: ${url}`)} ${PKG}`)
  await page.frameLocator('iframe').getByText('Чужий сайт').waitFor()
  log('посилання з «Поділитися» відкрито')

  // Дані сторінки стерто, а ключ той самий.
  stop()
  await start()
  const key = await userKey()
  stop()
  sh(`run-as ${PKG} rm -rf app_webview`)
  await start()
  assert.equal(await userKey(), key)
  const files = sh(`run-as ${PKG} ls no_backup`).trim().split(/\s+/)
  assert.deepEqual(files, ['keys'])
  assert.ok(!sh(`run-as ${PKG} cat no_backup/keys`).includes('user'), 'the keys are stored in the clear')
  log('ключ пережив перезапуск і стирання даних сторінки')

  // Файл із ключами зіпсовано: нового ключа немає.
  stop()
  sh(`run-as ${PKG} sh -c ${quote('echo damaged-damaged-damaged > no_backup/keys')}`)
  await start()
  await page.getByText('Нових застосунок не створює').waitFor()
  assert.equal(sh(`run-as ${PKG} cat no_backup/keys`).trim(), 'damaged-damaged-damaged')
  log('із зіпсованим сховищем застосунок не вигадує нового ключа')
  assert.deepEqual(errors.filter(e => !/example\.com|Content Security Policy|violates|Unsafe attempt|Failed to load resource/.test(e)), [])
  log(`усе гаразд, посилання ведуть на ${HOME}`)
} catch (err) {
  failed = true
  console.error(err)
  try {
    const lines = adb('logcat', '-d', '-b', 'main,system,crash').split('\n')
    console.error(lines.filter(l => /holdfast|chromium|AndroidRuntime|WebView|DEBUG|lowmemory|Killing/i.test(l)).slice(-250).join('\n'))
    mkdirSync(shots ?? dist, { recursive: true })
    writeFileSync(path.join(shots ?? dist, 'android-failed.png'), execFileSync('adb', ['exec-out', 'screencap', '-p'], { maxBuffer: 64 << 20 }))
  } catch {}
  dump()
} finally {
  await device?.close().catch(() => {})
  cleanup()
  process.exit(failed ? 1 : 0)
}
