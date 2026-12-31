// T-GUI-1…T-GUI-10 на справжній macOS. Вбудованим рушієм Playwright керувати не вміє, тому
// перевірна збірка сама виконує код зі стандартного вводу.
//
//   npm run build:app && node scripts/build-mac.mjs --test && node app/test/mac.mjs
import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { createInterface } from 'node:readline'
import { cleanup, dump, log, root, until } from '../../web/test/hosts.mjs'
import { DENIED, network } from './common.mjs'

const ID = 'com.github.kolyasotnichenko.holdfast.test'
const bundle = path.join(root, 'app/dist/Holdfast Test.app')
const data = path.join(os.homedir(), 'Library/Application Support', ID)
const shots = process.env.SHOTS
const LIMIT = 60_000

class App {
  async start () {
    this.errors = ''
    this.proc = spawn(path.join(bundle, 'Contents/MacOS/Holdfast'), [], { stdio: ['pipe', 'pipe', 'pipe'] })
    this.proc.stderr.on('data', d => { this.errors += d })
    this.gone = new Promise(resolve => this.proc.on('exit', resolve))
    this.answers = createInterface(this.proc.stdout)[Symbol.asyncIterator]()
    await until('the page', LIMIT, async () => await this.run('return location.href').catch(() => ''))
  }

  async ask (m) {
    this.proc.stdin.write(JSON.stringify(m) + '\n')
    const { value, done } = await this.answers.next()
    if (done) throw new Error(`the app is gone:\n${this.errors}`)
    const answer = JSON.parse(value)
    if ('error' in answer) throw new Error(answer.error)
    return answer.value
  }

  /** Виконує код на сторінці. У ньому є find(вибірник, текст). */
  async run (js, args = {}, frame = false) {
    const find = `const find = (css, text) => [...document.querySelectorAll(css)].find(e => e.checkVisibility() && (e.textContent.trim() === text || e.getAttribute('aria-label') === text));`
    return await this.ask({ js: `const args = ${JSON.stringify(args)}; ${find} ${js}`, frame })
  }

  async see (text, frame = false) {
    try {
      await until(`"${text}"`, LIMIT, async () => await this.run('return document.body.innerText.includes(args.text)', { text }, frame).catch(() => false))
    } catch (err) {
      err.message += `\n--- на сторінці:\n${await this.run('return location.href + "\\n" + document.body.innerText', {}, frame).catch(String)}`
      throw err
    }
  }

  async click (text, css = 'button, a') {
    await until(`button "${text}"`, LIMIT, async () => await this.run('const b = find(args.css, args.text); if (!b || b.disabled) return false; b.click(); return true', { text, css }).catch(() => false))
  }

  async fill (label, value) {
    await until(`field "${label}"`, LIMIT, async () => await this.run(`
      const l = [...document.querySelectorAll('label')].find(l => l.textContent.startsWith(args.label))
      const f = l?.querySelector('input, textarea') ?? find('input, textarea', args.label)
      if (!f) return false
      f.value = args.value; f.dispatchEvent(new Event('input')); return true`, { label, value }).catch(() => false))
  }

  async shot (name) {
    if (shots === undefined) return
    mkdirSync(shots, { recursive: true })
    await this.ask({ shot: path.join(path.resolve(shots), `mac-${name}.png`) })
  }

  async userKey () {
    await this.click('Налаштування')
    const key = await until('the key', LIMIT, async () => await this.run('return document.querySelector(".key")?.textContent ?? ""'))
    assert.match(key, /^[0-9a-f]{64}$/)
    return key
  }

  async quit () { this.proc.stdin.end(); await this.gone }
}

const forget = () => {
  try { execFileSync('security', ['delete-generic-password', '-s', ID], { stdio: 'ignore' }) } catch {}
  rmSync(data, { recursive: true, force: true })
}

let failed = false
const app = new App()
try {
  forget()
  const { code } = await network()
  await app.start()
  await app.see('Тут ще порожньо')
  assert.equal(existsSync(path.join(data, 'host')), false, 'a host before the consent')
  await app.shot('home')

  // Посилання приходить від системи, як із листа чи месенджера.
  execFileSync('open', ['-a', bundle, `holdfast-test://site#${code}`])
  await until('the site page', LIMIT, async () => (await app.run('return location.pathname').catch(() => '')) === '/site.html')
  await app.see('Чужий сайт', true)
  log('сайт відкрито за посиланням')
  for (const line of DENIED) await app.see(line, true)
  assert.match(await app.run('return location.href'), /^holdfast-app:\/\/localhost\/site\.html#/)
  await app.shot('site')
  log('чужий сайт не дістався ні до моста, ні до інтернету')

  // Звідти хости вже відомі.
  await app.click('Зробити свій')
  await app.see('Опублікувати сайт')
  await app.click('Назад')
  await app.click('Поділитися місцемВимкнено')
  await app.see('На що ви погоджуєтеся')
  await app.shot('consent')
  assert.equal(existsSync(path.join(data, 'host')), false, 'a host before the consent')
  await app.click('Погоджуюся поділитися, до 2 ГБ')
  await app.see('Увімкнено, до 2 ГБ')
  assert.ok(existsSync(path.join(data, 'host/data.db')))
  log('місцем ділимося')
  await app.click('Назад')

  await app.click('Створити чат')
  await app.fill('Назва, яку бачите лише ви', 'Родина')
  await app.click('Створити')
  await app.fill('Як вас підписувати?', 'Оля')
  await app.fill('Повідомлення', 'Привіт із застосунку')
  await app.click('Надіслати')
  await app.see('збережено')
  await app.see('3 копії')
  await app.shot('chat')
  log('повідомлення збережено, копій три')
  await app.click('До списку чатів')
  await app.click('Поділитися місцемУвімкнено, до 2 ГБ')
  await app.see('Тут 1 копія')
  await app.shot('sharing')

  // Ключі лише в Keychain, а після перезапуску все як було.
  const saved = JSON.parse(await app.ask({ secret: true }))
  await app.quit()
  execFileSync('security', ['find-generic-password', '-s', ID], { stdio: 'ignore' })
  const walk = dir => readdirSync(dir, { recursive: true, withFileTypes: true }).filter(f => f.isFile()).map(f => path.join(f.parentPath, f.name))
  assert.deepEqual(Object.keys(saved).sort(), ['host', 'node', 'user'])
  const library = path.join(os.homedir(), 'Library')
  for (const f of [data, path.join(library, 'WebKit', ID), path.join(library, 'WebKit/Holdfast')].filter(existsSync).flatMap(walk)) {
    const raw = readFileSync(f)
    for (const seed of Object.values(saved)) assert.ok(!raw.includes(seed) && !raw.includes(Buffer.from(seed, 'hex')), `${f} holds a secret key`)
  }
  await app.start()
  await app.see('Увімкнено, до 2 ГБ')
  await app.see('Привіт із застосунку')
  const key = await app.userKey()
  await app.ask({ clear: true })
  await app.quit()
  await app.start()
  await app.see('Тут ще порожньо')
  assert.equal(await app.userKey(), key)
  await app.click('Назад')
  log('роздача й ключ пережили перезапуск, а ключ і стирання даних сторінки')

  await app.click('Поділитися місцемУвімкнено, до 2 ГБ')
  await app.click('Вимкнути')
  await app.see('Комп\'ютер віддаватиме їх ще добу')
  await app.shot('ending')
  await app.click('Стерти зараз')
  await app.click('Точно стерти?')
  await app.see('На що ви погоджуєтеся')
  assert.equal(existsSync(path.join(data, 'host')), false)
  log('усе вимкнено й стерто')
  await app.quit()
  log('усе гаразд')
} catch (err) {
  failed = true
  console.error(err)
  await app.shot('failed').catch(() => {})
  console.error(`--- застосунок:\n${app.errors}`)
  dump()
} finally {
  app.proc?.kill('SIGKILL')
  forget()
  cleanup()
  process.exit(failed ? 1 : 0)
}
