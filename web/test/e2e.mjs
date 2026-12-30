// Приймання M3: справжній браузер у режимі телефона, справжні процеси holdfastd і
// термінальний чат. Час у хостів стиснуто у 20 разів (D-29), у браузера він справжній.
//
//   npm run test:e2e            BROWSER=firefox вибирає рушій, SHOTS=тека зберігає знімки
import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { createSocket } from 'node:dgram'
import { createServer } from 'node:http'
import { createRequire } from 'node:module'
import os from 'node:os'
import path from 'node:path'

const playwright = createRequire(import.meta.url)('playwright')
const engine = process.env.BROWSER ?? 'chromium'
const root = path.join(import.meta.dirname, '../..')
const dist = path.join(root, 'web/dist')
const work = mkdtempSync(path.join(os.tmpdir(), 'holdfast-e2e-'))
const shots = process.env.SHOTS
const daemon = path.join(work, 'holdfastd.test')
const env = { ...process.env, HOLDFAST_TEST_DAEMON: '1' }
const children = new Set()
const started = Date.now()

// Хости слухають на адресі в локальній мережі, як справжні: Firefox не з'єднується через
// WebRTC з адресою самого комп'ютера.
const address = Object.values(os.networkInterfaces()).flat().find(i => i.family === 'IPv4' && !i.internal)?.address ?? '127.0.0.1'

const log = text => { console.log(`${((Date.now() - started) / 1000).toFixed(1).padStart(6)} с  ${text}`) }
const call = (...args) => execFileSync(daemon, args, { env, encoding: 'utf8' }).trim()

async function until (what, limit, check) {
  for (const end = Date.now() + limit; Date.now() < end;) {
    const got = await check()
    if (got) return got
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error(`${what}: not in ${limit} ms`)
}

function launch (...args) {
  const p = spawn(daemon, args, { env })
  p.text = ''
  for (const s of [p.stdout, p.stderr]) s.on('data', d => { p.text += d })
  p.say = line => p.stdin.write(line + '\n')
  p.gone = new Promise(resolve => p.on('exit', () => { children.delete(p); resolve() }))
  children.add(p)
  return p
}

/**
 * Пересилає UDP до хоста. leave() вдає перехід телефона з Wi-Fi на мобільну мережу: пакети
 * старих з'єднань мовчки зникають, нові з'єднання працюють.
 */
class Relay {
  async start () {
    this.socket = createSocket('udp4')
    this.flows = new Map()
    this.socket.on('message', (data, from) => {
      let flow = this.flows.get(from.port)
      if (flow === undefined) {
        const up = createSocket('udp4')
        // Хост каже браузеру, звідки той прийшов. Відповідь «127.0.0.1» Firefox відкидає.
        up.bind(0, address)
        this.flows.set(from.port, flow = { up, dead: false })
        up.on('message', back => { if (!flow.dead) this.socket.send(back, from.port, from.address) })
        up.unref()
      }
      if (!flow.dead) flow.up.send(data, this.to, '127.0.0.1')
    })
    await new Promise(resolve => this.socket.bind(0, address, resolve))
    this.socket.unref()
    this.port = this.socket.address().port
  }

  leave () { for (const f of this.flows.values()) f.dead = true }
}

// Порти, з яких система роздає тимчасові, починаються в Linux із 32768. Беремо нижчі: інакше,
// доки хост вимкнено, його порт може зайняти браузер, і хост не підніметься.
let nextPort = 20_000 + Math.floor(Math.random() * 10_000)
async function freePort (ip) {
  for (let tries = 0; tries < 100; tries++) {
    const port = nextPort++
    const socket = createSocket('udp4')
    const free = await new Promise(resolve => {
      socket.once('error', () => resolve(false))
      socket.bind(port, ip, () => resolve(true))
    })
    socket.close()
    if (free) return port
  }
  throw new Error('no free UDP port')
}

class Host {
  constructor (n, ip = address, extra = []) { this.dir = path.join(work, `host${n}`); this.ip = ip; this.extra = extra }

  async start () {
    // Порт сталий: після перезапуску адреса має лишитися тією самою.
    this.port ??= await freePort(this.ip)
    const udp = `/ip4/${this.ip}/udp/${this.port}`
    this.proc = launch('run', '--dir', this.dir, '--listen', `${udp}/quic-v1`, '--listen', `${udp}/webrtc-direct`, ...this.extra)
    this.status = await until('host started', 20_000, () => {
      if (this.proc.exitCode !== null) throw new Error(`host exited on start: ${this.proc.text}`)
      try { return this.read() } catch { return undefined }
    })
  }

  read () { return JSON.parse(execFileSync(daemon, ['status', '--json', '--dir', this.dir], { env, encoding: 'utf8', stdio: 'pipe' })) }
  async kill () { this.proc.kill('SIGKILL'); await this.proc.gone }
  allow (owner) { return call('allow', '--dir', this.dir, '--owner', owner, '--quota', '1MiB').split(/\s+/).find(w => w.startsWith('hfgrant1.')) }
}

const types = { html: 'text/html', js: 'text/javascript', css: 'text/css', svg: 'image/svg+xml', png: 'image/png', webmanifest: 'application/manifest+json' }
const server = createServer((req, res) => {
  const name = path.basename(new URL(req.url, 'http://x').pathname) || 'index.html'
  try {
    const body = readFileSync(path.join(dist, name))
    res.setHeader('content-type', types[name.split('.').at(-1)] ?? 'application/octet-stream')
    res.end(body)
  } catch { res.statusCode = 404; res.end() }
})

let failed = false
const browser = await playwright[engine].launch()
const pages = []
try {
  execFileSync('go', ['test', '-c', '-o', daemon, './cmd/holdfastd'], { cwd: root, stdio: 'inherit' })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const { port } = server.address()
  const url = `http://localhost:${port}/`
  const hosts = [1, 2, 3, 4].map(n => new Host(n))
  await Promise.all(hosts.map(h => h.start()))
  log('чотири хости працюють')

  const phone = async name => {
    const { userAgent, isMobile, ...device } = playwright.devices['Pixel 7']
    const context = await browser.newContext({ ...device, ...(engine === 'chromium' ? { userAgent, isMobile } : {}), locale: 'uk-UA' })
    // Меню «Поділитися» й буфер належать системі, тому посилання ловимо на вході до них.
    await context.addInitScript(() => {
      Object.defineProperty(navigator, 'share', { value: undefined })
      Object.defineProperty(navigator, 'clipboard', { value: { writeText: async text => { window.copied = text } } })
    })
    return await tab(context, name)
  }
  const tab = async (context, name) => {
    const page = await context.newPage()
    page.name = name
    page.errors = []
    page.on('pageerror', e => page.errors.push(e.message))
    page.on('console', m => { if (m.type() === 'error') page.errors.push(m.text()) })
    pages.push(page)
    return page
  }
  const shot = async (page, name) => {
    if (shots === undefined) return
    mkdirSync(shots, { recursive: true })
    await page.screenshot({ path: path.join(shots, `${name}.png`) })
  }
  const ready = page => page.getByRole('button', { name: 'Відкрити', exact: true }).waitFor()
  const clipboard = page => page.evaluate(() => window.copied ?? '')
  const write = async (page, text) => {
    await page.getByLabel('Повідомлення').fill(text)
    await page.getByRole('button', { name: 'Надіслати' }).tap()
  }
  const message = (page, text, state) =>
    page.locator(`.msg${state ? `[data-state=${state}]` : ''}`).filter({ hasText: text }).waitFor({ timeout: 30_000 })
  const status = (page, re, timeout = 60_000) => page.locator('.status').filter({ hasText: re }).waitFor({ timeout })
  const setName = async (page, name) => {
    await page.getByRole('button', { name: 'Налаштування' }).tap()
    await page.getByLabel('Ваше ім\'я').fill(name)
    const key = await page.locator('.key').textContent()
    await page.getByRole('button', { name: 'Назад' }).tap()
    return key
  }

  // Чат створюють у браузері.
  const olya = await phone('Оля')
  await olya.goto(url)
  await ready(olya)
  await shot(olya, '1-start')
  const owner = await setName(olya, 'Оля')
  await olya.getByRole('button', { name: 'Створити чат' }).tap()
  await olya.getByLabel('Назва, яку бачите лише ви').fill('Похід у Карпати')
  await olya.getByLabel('Коди згоди хостів').fill(hosts.map(h => h.allow(owner)).join('\n'))
  await olya.getByRole('button', { name: 'Створити', exact: true }).tap()
  await write(olya, 'Привіт! Це перше повідомлення з телефона')
  await message(olya, 'перше повідомлення', 'saved')
  log('чат створено в браузері, запис збережено')
  await status(olya, /3 копії/)
  log('повних копій 3')

  await olya.getByRole('button', { name: 'Про чат' }).tap()
  await olya.getByRole('button', { name: 'Поділитися посиланням' }).tap()
  const link = await until('invite', 5_000, async () => { const t = await clipboard(olya); return t.includes('#hfspace1.') && t })
  assert.ok(link.startsWith(url + '#'))

  // Термінал читає той самий чат, другий телефон просить права.
  const terminal = launch('chat', 'join', '--dir', path.join(work, 'terminal'), '--name', 'Тарас', link.split('#')[1])
  await until('terminal reads', 30_000, () => terminal.text.includes('перше повідомлення'))
  const ivan = await phone('Іван')
  await ivan.goto(link)
  await message(ivan, 'перше повідомлення')
  assert.equal(await ivan.evaluate(() => location.hash), '', 'посилання не лишається в адресі')
  await ivan.getByText('Ви можете лише читати').waitFor()
  await shot(ivan, '2-reader')
  await ivan.getByRole('button', { name: 'Скопіювати мій ключ' }).tap()
  await olya.getByLabel('Ключ людини').fill(await clipboard(ivan))
  await olya.getByRole('button', { name: 'Дозволити писати' }).tap()
  await olya.getByText('пише', { exact: true }).waitFor()
  await shot(olya, '3-details')
  await olya.getByRole('button', { name: 'Назад' }).tap()
  await ivan.getByLabel('Як вас підписувати?').fill('Іван')
  await write(ivan, 'Я з вами! Квитки беру на пʼятницю')
  await message(ivan, 'Квитки', 'saved')
  await message(olya, 'Квитки')
  await olya.locator('.who').filter({ hasText: 'Іван' }).waitFor()
  log('другий телефон і термінал читають, другий пише після дозволу')

  // Хост падає назавжди: kill -9 і порожній диск.
  const holding = h => h.read().spaces?.length > 0
  const victim = hosts.find(holding)
  assert.ok(victim !== undefined, 'жоден хост не показує простір')
  await victim.kill()
  rmSync(victim.dir, { recursive: true })
  const fell = Date.now()
  await write(olya, 'Один хост щойно згорів, а ми пишемо далі')
  await message(olya, 'щойно згорів', 'saved')
  log(`запис після падіння хоста збережено за ${((Date.now() - fell) / 1000).toFixed(1)} с`)
  await message(ivan, 'щойно згорів')
  await until('terminal sees it', 30_000, () => terminal.text.includes('щойно згорів'))
  const rest = hosts.filter(h => h !== victim)
  await until('three copies on hosts', 90_000, () => rest.every(holding))
  await status(olya, /3 копії/)
  log(`знову 3 копії через ${((Date.now() - fell) / 1000).toFixed(1)} с`)
  await shot(olya, '4-chat')
  await olya.emulateMedia({ colorScheme: 'dark' })
  await shot(olya, '6-dark')
  await olya.emulateMedia({ colorScheme: 'light' })

  // T-LC-3: зв'язку немає, пишемо в чергу, перезавантажуємо сторінку, зв'язок з'являється.
  await Promise.all(rest.map(h => h.kill()))
  await status(olya, /Немає зв'язку/)
  await write(olya, 'Пишу без мережі, дійде потім')
  await message(olya, 'Пишу без мережі', 'queued')
  await status(olya, /у черзі 1/)
  await shot(olya, '5-offline')
  await until('service worker', 20_000, () => olya.evaluate(async () => (await navigator.serviceWorker.getRegistration())?.active?.state === 'activated'))
  server.closeAllConnections()
  await new Promise(resolve => server.close(resolve))
  await olya.reload()
  await olya.getByRole('button', { name: /Похід у Карпати/ }).tap()
  await message(olya, 'Пишу без мережі', 'queued')
  log('без сайту й хостів чат відкривається, черга на місці')
  await Promise.all(rest.map(h => h.start()))
  const back = Date.now()
  await olya.locator('.msg[data-state=saved]').filter({ hasText: 'Пишу без мережі' }).waitFor({ timeout: 90_000 })
  log(`офлайн-запис збережено через ${((Date.now() - back) / 1000).toFixed(1)} с після повернення хостів`)
  await until('terminal gets the offline message', 60_000, () => terminal.text.includes('Пишу без мережі'))

  // LC-7: друга вкладка чекає, доки закриють першу.
  const second = await tab(olya.context(), 'Оля, друга вкладка')
  await second.goto(url)
  await second.getByText('Чат відкрито в іншій вкладці').waitFor()
  await olya.close()
  await second.getByRole('button', { name: /Похід у Карпати/ }).waitFor({ timeout: 15_000 })
  log('друга вкладка чекає й продовжує')

  // Правила однаково діють у терміналі, на хостах і в браузері.
  const boss = path.join(work, 'boss')
  const key = call('chat', 'key', '--dir', boss).match(/[0-9a-f]{64}/)[0]
  const strict = launch('chat', 'create', '--dir', boss, '--name', 'Тарас', '--open', '--rules', path.join(root, 'examples/rules/chat.wasm'),
    ...rest.flatMap(h => ['--host', h.allow(key)]))
  await until('chat with rules', 30_000, () => strict.text.includes('· Чат '))
  strict.say('у цьому чаті є правила')
  strict.say('/invite')
  const invite = (await until('invite', 30_000, () => strict.text.match(/Посилання: (hfspace1\.\S+)/)))[1]
  await second.getByLabel('Посилання на чат').fill(invite)
  await second.getByRole('button', { name: 'Відкрити', exact: true }).tap()
  await message(second, 'є правила')
  await write(second, 'довго '.repeat(200))
  await second.getByText('Правила цього чату не приймають').waitFor()
  await write(second, 'коротко')
  await message(second, 'коротко', 'saved')
  await until('terminal reads', 30_000, () => strict.text.includes('коротко'))
  log('правила: завелике повідомлення відхилено, коротке прийнято')

  // Довгий чат: скільки чекає людина, яка відкриває його вперше.
  const many = 3000
  for (let i = 1; i <= many; i++) strict.say(`повідомлення номер ${i}`)
  await until('long chat saved', 120_000, () => strict.text.includes(`збережено, хостів: 2: повідомлення номер ${many}`) || strict.text.includes(`збережено, хостів: 3: повідомлення номер ${many}`))
  log(`термінал записав ${many} повідомлень`)
  await new Promise(resolve => server.listen(port, '127.0.0.1', resolve))
  const late = await phone('Новий телефон')
  await late.goto(url)
  await ready(late)
  const opened = Date.now()
  await late.getByLabel('Посилання на чат').fill(invite)
  await late.getByRole('button', { name: 'Відкрити', exact: true }).tap()
  await late.getByText(`повідомлення номер ${many}`, { exact: true }).waitFor({ timeout: 60_000 })
  log(`новий телефон відкрив чат із ${many} повідомлень за ${((Date.now() - opened) / 1000).toFixed(1)} с`)
  const typed = Date.now()
  await write(late, 'відповідь у довгому чаті')
  await message(late, 'відповідь у довгому чаті')
  log(`новий запис видно за ${Date.now() - typed} мс`)
  await message(late, 'відповідь у довгому чаті', 'saved')
  log(`і збережено за ${Date.now() - typed} мс`)

  // Телефон переходить з однієї мережі в іншу.
  const relay = new Relay()
  await relay.start()
  const far = new Host(5, '127.0.0.1', ['--announce', `/ip4/${address}/udp/${relay.port}/quic-v1`])
  await far.start()
  relay.to = far.port
  const roamer = await phone('Мандрівник')
  await roamer.goto(url)
  await ready(roamer)
  const own = await setName(roamer, 'Мандрівник')
  await roamer.getByRole('button', { name: 'Створити чат' }).tap()
  await roamer.getByLabel('Коди згоди хостів').fill(far.allow(own))
  await roamer.getByRole('button', { name: 'Створити', exact: true }).tap()
  await write(roamer, 'через Wi-Fi')
  await message(roamer, 'через Wi-Fi', 'saved')
  for (const [hint, text, limit] of [[false, 'через мобільну мережу', 40_000], [true, 'знову через Wi-Fi', 15_000]]) {
    relay.leave()
    if (hint) await roamer.evaluate(() => { dispatchEvent(new Event('online')) })
    const left = Date.now()
    await write(roamer, text)
    await roamer.locator('.msg[data-state=saved]').filter({ hasText: text }).waitFor({ timeout: limit })
    log(`зміна мережі${hint ? ', про яку сказав браузер' : ''}: збережено через ${((Date.now() - left) / 1000).toFixed(1)} с`)
  }

  for (const p of pages) assert.deepEqual(p.errors.filter(e => !/net::ERR|Failed to load resource|ServiceWorker/.test(e)), [], p.name)
  log('усе гаразд')
} catch (err) {
  failed = true
  console.error(err)
  for (const p of pages) {
    if (p.isClosed()) continue
    console.error(`--- ${p.name}: ${p.errors.join('; ')}\n${await p.locator('body').innerText().catch(() => '')}`)
    await p.screenshot({ path: path.join(os.tmpdir(), `e2e-${pages.indexOf(p)}.png`) }).catch(() => {})
  }
  for (const c of children) console.error(`--- ${c.spawnargs.slice(1, 4).join(' ')}\n${c.text.split('\n').slice(-12).join('\n')}`)
} finally {
  await browser.close()
  for (const c of children) c.kill('SIGKILL')
  server.close()
  rmSync(work, { recursive: true, force: true })
}
process.exit(failed ? 1 : 0)
