// T-GUI-1…T-GUI-4 на справжньому Android: встановлює debug-збірку на під'єднаний пристрій або
// емулятор. Вебсторінка Holdfast у цій перевірці не бере участі.
//
//   npm run build:app && node scripts/build-android.mjs --debug && node app/test/android.mjs
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdirSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import { call, cleanup, dump, log, root, until, work } from '../../web/test/hosts.mjs'
import { appIntent } from '../../web/src/browser.ts'
import { DENIED, HOME, network } from './common.mjs'

const { _android: android } = createRequire(import.meta.url)('playwright')
const PKG = 'com.github.kolyasotnichenko.holdfast'
const dist = path.join(root, 'app/dist')
const apk = path.join(dist, readdirSync(dist).find(f => f.endsWith('-debug.apk')))
const shots = process.env.SHOTS
const adb = (...args) => execFileSync('adb', args, { encoding: 'utf8', maxBuffer: 64 << 20, timeout: 180_000 })
const sh = command => adb('shell', command)
const quote = s => `'${s.replaceAll("'", "'\\''")}'`

let failed = false
let device
try {
  const { hosts, url, code } = await network()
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

  // --- Копії власних чатів і сайтів (T-HELP-7…T-HELP-9) ---

  const KEEP = 'Тримати копії моїх чатів і сайтів'
  const helper = () => {
    for (let tries = 0; ; tries++) {
      try {
        return sh('pidof libholdfast.so').trim() !== ''
      } catch (err) {
        if (err.status === 1) return false // pidof нічого не знайшов
        if (tries === 5) throw err // це вже не pidof, а зв'язок із телефоном
        adb('wait-for-device')
      }
    }
  }
  const jobs = () => (sh(`dumpsys jobscheduler ${PKG}`).match(new RegExp(`JOB #\\S+: \\S+ ${PKG}/`, 'g')) ?? []).length
  const power = on => { sh(on ? 'dumpsys battery set level 100 && dumpsys battery set status 5 && dumpsys battery set ac 1' : 'dumpsys battery unplug && dumpsys battery set status 3') }
  // Не чекає чверті години між запусками. Зарядку така команда теж не перевіряє, мережу перевіряє.
  const ask = () => { try { sh(`cmd jobscheduler run ${PKG} 1`) } catch {} }
  const copies = () => { try { return JSON.parse(sh(`run-as ${PKG} cat no_backup/copies/status`)) } catch { return { spaces: [], at: 0 } } }
  const allFull = () => { const { spaces } = copies(); return spaces.length === 2 && spaces.every(s => s.state === 'full') }
  const runs = async (what, done) => { await until(what, 180_000, async () => { if (done()) return true; if (!helper()) ask(); await new Promise(resolve => setTimeout(resolve, 2_000)) }) }

  power(true)
  stop()
  await start()
  const row = page.getByRole('button', { name: KEEP })
  await row.waitFor()
  assert.deepEqual(sh(`run-as ${PKG} ls no_backup`).trim().split(/\s+/), ['keys'])
  assert.equal(jobs(), 0, 'a job is scheduled before consent')
  await row.click()
  await button('Погоджуюся тримати копії, до 100 МБ').waitFor()
  shot('copies-consent')
  await button('Погоджуюся тримати копії, до 100 МБ').click()
  await until('both copies', 180_000, allFull)
  await page.getByText('повна копія').nth(1).waitFor()
  shot('copies')
  const plan = sh(`run-as ${PKG} cat no_backup/copies/plan`)
  assert.ok(!sh(`run-as ${PKG} sh -c ${quote('strings no_backup/copies/data/data.db 2>/dev/null || cat no_backup/copies/data/data.db')}`).includes('Привіт із застосунку'), 'the chat is stored in the clear')
  assert.ok(plan.includes('proofs'), 'no proof for the private chat')
  log('після згоди телефон має повні копії чату й сайту')

  // Застосунок закрито, сайт змінюється без нього.
  sh('input keyevent KEYCODE_HOME')
  sh(`am kill ${PKG}`)
  const before = copies().bytes
  const content = path.join(work, 'site')
  writeFileSync(path.join(content, 'new.txt'), 'нове '.repeat(2_000))
  call('site', 'update', code, content, '--dir', path.join(work, 'me'), '--viewer', `${HOME}site.html`)
  await runs('the new version on the phone', () => allFull() && copies().bytes > before + 5_000)
  log('копія оновилася, коли застосунок закрито')

  // Обидва хости втратили диски, а авторів немає на зв'язку: чат автора на телефоні закрито.
  await until('the helper is idle', 60_000, () => !helper())
  const had = hosts.map(h => h.read().spaces.map(s => [s.space, s.ops]).sort())
  for (const h of hosts) { await h.kill(); rmSync(path.join(h.dir, 'host/data.db')) }

  // Хости мовчать, тож помічник чекає на них, і видно, як його зупиняє зникла умова. Тут усе
  // запускає й зупиняє сам Android: у плані бракує одного простору, застосунок його повертає
  // й просить запустити помічника одразу, щойно умови виконано.
  const short = JSON.parse(sh(`run-as ${PKG} cat no_backup/copies/plan`))
  assert.equal(short.spaces.length, 2)
  short.spaces.pop()
  stop()
  sh(`run-as ${PKG} sh -c ${quote(`echo ${quote(JSON.stringify(short))} > no_backup/copies/plan`)}`)
  power(false)
  await start()
  await until('the plan is whole again', 60_000, () => JSON.parse(sh(`run-as ${PKG} cat no_backup/copies/plan`)).spaces.length === 2)
  const idle = async what => {
    await until(`the helper stops ${what}`, 60_000, () => !helper())
    await new Promise(resolve => setTimeout(resolve, 10_000))
    assert.ok(!helper(), `the helper works ${what}`)
  }
  await idle('without the charger')
  power(true)
  await until('the helper starts with the charger', 120_000, helper)
  power(false)
  await idle('without the charger')
  power(true)
  await until('the helper is back with the charger', 120_000, helper)
  const wifi = sh('cmd netpolicy list wifi-networks').match(/^"?([^;"\n]+)"?;/m)?.[1]
  assert.ok(wifi !== undefined, 'no Wi-Fi network')
  // Телефон перепід'єднується до Wi-Fi, і зв'язок adb на мить зникає.
  const metered = async yes => {
    try { sh(`cmd netpolicy set metered-network ${quote(wifi)} ${yes}`) } catch {}
    await until('the network policy', 60_000, () => { try { return sh('cmd netpolicy list wifi-networks').includes(`;${yes}`) } catch { return false } })
  }
  await device.close()
  await metered(true)
  await idle('in a metered network')
  await metered(false)
  await until('the helper is back in the free network', 120_000, helper)
  log('без зарядки й у лімітній мережі помічник не працює')

  // Після перезавантаження згода діє далі, а застосунок ніхто не відкривав.
  const boot = () => { try { return sh('cat /proc/sys/kernel/random/boot_id').trim() } catch { return '' } }
  const old = boot()
  adb('reboot')
  await until('the phone is back', 180_000, () => { try { return !['', old].includes(boot()) && sh('getprop sys.boot_completed').trim() === '1' } catch { return false } })
  sh('input keyevent KEYCODE_WAKEUP && wm dismiss-keyguard')
  await until('the job after the reboot', 60_000, () => jobs() > 0)
  await Promise.all(hosts.map(h => h.start()))
  power(true)
  const same = () => hosts.every((h, i) => JSON.stringify((h.read().spaces ?? []).map(s => [s.space, s.ops]).sort()) === JSON.stringify(had[i]))
  await runs('the hosts have everything back', same)
  log('хости втратили диски, а телефон повернув їм чат і сайт')

  ;[device] = await android.devices()
  device.setDefaultTimeout(60_000)
  await start()
  await page.getByRole('button', { name: KEEP }).click()
  await button('Вимкнути й стерти копії').click()
  await page.getByText('Погоджуюся тримати копії').waitFor()
  assert.equal(jobs(), 0, 'a job is left after turning off')
  assert.ok(!helper())
  sh('dumpsys battery reset')
  log('вимкнено, копії стерто')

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
    console.error(lines.filter(l => /holdfast|chromium|AndroidRuntime|WebView|JobScheduler|DEBUG|lowmemory|Killing/i.test(l)).slice(-250).join('\n'))
    mkdirSync(shots ?? dist, { recursive: true })
    writeFileSync(path.join(shots ?? dist, 'android-failed.png'), execFileSync('adb', ['exec-out', 'screencap', '-p'], { maxBuffer: 64 << 20 }))
  } catch {}
  dump()
} finally {
  await device?.close().catch(() => {})
  cleanup()
  process.exit(failed ? 1 : 0)
}
