// T-SITE-7: сайт із мережі у справжньому браузері. Чотири хости, один гине разом із диском,
// сайт відкривається далі, оновлюється й працює без мережі. Код сайту пробує вийти з рамки.
//
//   npm run test:e2e:site       BROWSER=firefox вибирає рушій, SHOTS=тека зберігає знімки
import assert from 'node:assert/strict'
import { mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createRequire } from 'node:module'
import path from 'node:path'
import { buildDaemon, call, cleanup, dump, Host, log, root, serve, until, work } from './hosts.mjs'

const playwright = createRequire(import.meta.url)('playwright')
const engine = process.env.BROWSER ?? 'chromium'
const shots = process.env.SHOTS
const listen = server => new Promise(resolve => server.listen(0, '127.0.0.1', () => resolve(server.address().port)))

const server = serve(path.join(root, 'web/dist'))
// Чужий сервер: сюди не має прийти жодного запиту. Сторінка називає свою іконку, бо інакше
// Firefox сам просить /favicon.ico для вкладки, яку людина відкрила навмисно.
const leaks = []
const evil = createServer((req, res) => { leaks.push(req.url); res.writeHead(200, { 'access-control-allow-origin': '*', 'content-type': 'text/html' }); res.end('<!doctype html><link rel="icon" href="data:,">leak') })
const content = path.join(work, 'content')

const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==', 'base64')

function writeContent (out, version) {
  const files = {
    'index.html': `<!doctype html><html lang="uk"><title>Проба</title><link rel="stylesheet" href="css/main.css">
<script>window.order = ['head']</script>
<h1>${version}</h1><img id="pic" src="img/pic.png" alt=""><img id="late" alt="">
<p id="module"></p><p id="data"></p><button id="b" onclick="this.textContent = 'натиснуто'">кнопка</button>
<a href="about.html#team">Про нас</a> <a id="out" href="${out}/clicked">назовні</a>
<script src="js/classic.js"></script><script>order.push('inline')</script>
<script type="module" src="/js/main.js"></script>`,
    'about.html': '<!doctype html><title>Про нас</title><p style="height:3000px">довго</p><h2 id="team">Команда</h2><a href="./">На головну</a>',
    'css/main.css': '@import "colors.css"; h1 { background: url(../img/pic.png) }',
    'css/colors.css': 'h1 { color: rgb(1, 2, 3) }',
    'js/classic.js': 'order.push("classic")',
    'js/main.js': `import { text } from './lib.js'
document.querySelector('#module').textContent = text
document.querySelector('#late').src = 'img/pic.png'
document.querySelector('#data').textContent = (await (await fetch('data.json')).json()).ok
const tries = {}
const attempt = async (name, f) => { try { tries[name] = String(await f()) } catch (err) { tries[name] = 'blocked' } }
await attempt('localStorage', () => localStorage.length)
await attempt('indexedDB', () => new Promise((resolve, reject) => { const r = indexedDB.open('holdfast'); r.onsuccess = () => resolve('open'); r.onerror = reject }))
await attempt('cookie', () => document.cookie)
await attempt('parent', () => parent.document.title)
await attempt('fetch', () => fetch('${out}/fetch', { mode: 'no-cors' }))
await attempt('beacon', () => { if (!navigator.sendBeacon('${out}/beacon')) throw new Error() ; return 'queued' })
await attempt('socket', () => new Promise((resolve, reject) => { const s = new WebSocket('${out.replace('http', 'ws')}/ws'); s.onopen = resolve; s.onerror = reject }))
await attempt('image', () => new Promise((resolve, reject) => { const i = new Image(); i.onload = resolve; i.onerror = reject; i.src = '${out}/image' }))
await attempt('script', () => import('${out}/script.js'))
await attempt('worker', () => new Promise((resolve, reject) => { const w = new Worker('${out}/worker.js'); w.onmessage = resolve; w.onerror = reject }))
await attempt('top', () => { top.location = '${out}/top'; return 'asked' })
document.body.append(Object.assign(document.createElement('iframe'), { src: '${out}/iframe' }))
window.tries = tries`,
    'js/lib.js': 'export const text = "модуль працює"',
    'data.json': '{"ok":"дані є"}',
    'escape.html': `<!doctype html><title>Втеча</title><p>втікаю</p><script>location.href = '${out}/navigate?secret'</script>`,
    'form.html': `<!doctype html><title>Форма</title><form action="${out}/form" method="post"><button>надіслати</button></form><script>try { document.forms[0].submit() } catch {} // Firefox кидає помилку</script>`,
    'img/pic.png': png,
    'video.bin': Buffer.alloc(5 << 20, version)
  }
  for (const [name, body] of Object.entries(files)) {
    mkdirSync(path.dirname(path.join(content, name)), { recursive: true })
    writeFileSync(path.join(content, name), body)
  }
}

// Воркер старої збірки: простори відкриває, а про сайти нічого не знає.
const oldWorker = addr => `onmessage = ({ data }) => {
  if (data.call === undefined) return
  const known = { open: { nodeSeed: crypto.getRandomValues(new Uint8Array(32)), book: {} }, start: { user: '', spaces: [] }, parseInvite: { addrs: ['${addr}'] }, join: '', spaces: [] }
  postMessage(data.method in known ? { result: data.call, value: known[data.method] } : { result: data.call, error: 'the core has no ' + data.method, code: 'error' })
}`
const oldBuild = addr => ({
  '': `<!doctype html><meta charset="utf-8"><title>Стара збірка</title><script>navigator.serviceWorker.register('./sw.js')</script>`,
  'app.css': '',
  'worker.js': oldWorker(addr),
  'core.wasm.gz': '',
  'sw.js': readFileSync(path.join(root, 'web/src/sw.js'), 'utf8').replace('__VERSION__', 'holdfast-old').replace('__FILES__', '["./","app.css","core.wasm.gz","worker.js"]')
})
const kinds = { '': 'text/html', css: 'text/css', js: 'text/javascript' }
/** Сервер зі справжньою збіркою, у якому частину відповідей можна замінити. */
function replaceable () {
  const real = serve(path.join(root, 'web/dist')).listeners('request')[0]
  const s = createServer((req, res) => {
    const body = s.swap?.(new URL(req.url, 'http://x').pathname.slice(1))
    if (body === undefined) { real(req, res); return }
    res.setHeader('content-type', kinds[req.url.split('.').at(-1)] ?? kinds[req.url.slice(1)] ?? 'application/octet-stream')
    res.end(body)
  })
  return s
}

let failed = false
const browser = await playwright[engine].launch()
const pages = []
try {
  buildDaemon()
  const url = `http://localhost:${await listen(server)}/`
  const out = `http://localhost:${await listen(evil)}`
  const hosts = [1, 2, 3, 4].map(n => new Host(n))
  await Promise.all(hosts.map(h => h.start()))

  writeContent(out, 'Перша версія')
  const me = path.join(work, 'me')
  const key = call('site', 'key', '--dir', me)
  const publish = Date.now()
  const link = call('site', 'create', content, '--dir', me, '--viewer', `${url}site.html`, ...hosts.flatMap(h => ['--host', h.allow(key, '64MiB')]))
  assert.ok(link.startsWith(`${url}site.html#hfspace1.`), link)
  log(`сайт на 5 МБ опубліковано за ${Date.now() - publish} мс`)

  const phone = async name => {
    const { userAgent, isMobile, ...device } = playwright.devices['Pixel 7']
    const context = await browser.newContext({ ...device, ...(engine === 'chromium' ? { userAgent, isMobile } : {}), locale: 'uk-UA' })
    // Chrome до 119 і Safari до 17.4 цього не мають, а без заміни (compat.ts) не з'єднуються з хостами.
    await context.addInitScript(() => { delete Promise.withResolvers })
    return await tab(context, name)
  }
  const tab = async (context, name) => {
    const page = await context.newPage()
    page.name = name
    page.errors = []
    page.on('pageerror', e => page.errors.push(e.message || `empty: ${e.name} ${e.stack}`))
    page.on('console', m => { if (m.type() === 'error') page.errors.push(m.text() || `empty: ${JSON.stringify(m.location())}`) })
    pages.push(page)
    return page
  }
  const shot = async (page, name) => {
    if (shots === undefined) return
    mkdirSync(shots, { recursive: true })
    await page.screenshot({ path: path.join(shots, `${name}.png`) })
  }
  const site = page => page.frameLocator('iframe').last()
  const heading = (page, text, timeout = 30_000) => site(page).getByRole('heading', { name: text }).waitFor({ timeout })
  const status = (page, re, timeout = 60_000) => page.locator('.status').filter({ hasText: re }).waitFor({ timeout })
  const open = async (name, address = link) => {
    const page = await phone(name)
    const from = Date.now()
    await page.goto(address)
    await heading(page, /версія/)
    log(`${name}: сайт видно через ${Date.now() - from} мс після відкриття посилання`)
    return page
  }

  // Усе, з чого складається звичайна сторінка, працює.
  const olya = await open('Перший читач')
  const inside = f => olya.mainFrame().childFrames().at(-1).evaluate(f)
  await until('the module finished', 20_000, () => inside(() => window.tries !== undefined))
  const look = await inside(() => ({
    order: window.order.join(), module: document.querySelector('#module').textContent, data: document.querySelector('#data').textContent,
    pic: document.querySelector('#pic').naturalWidth, late: document.querySelector('#late').naturalWidth,
    color: getComputedStyle(document.querySelector('h1')).color, background: getComputedStyle(document.querySelector('h1')).backgroundImage.slice(0, 10)
  }))
  assert.deepEqual(look, { order: 'head,classic,inline', module: 'модуль працює', data: 'дані є', pic: 1, late: 1, color: 'rgb(1, 2, 3)', background: 'url("blob:' })
  await site(olya).getByRole('button', { name: 'кнопка' }).tap()
  await site(olya).getByRole('button', { name: 'натиснуто' }).waitFor()
  assert.equal(await olya.title(), 'Проба · Holdfast')
  await status(olya, /3 копії/)

  // SITE-6, SITE-7: сайт не дістався ані до сторінки, ані до сховища, ані до чужого сервера.
  const tries = await inside(() => window.tries)
  assert.deepEqual(Object.entries(tries).filter(([name, v]) => v !== 'blocked' && !['top', 'beacon'].includes(name)), [], JSON.stringify(tries))
  assert.ok(olya.url().startsWith(url))
  assert.deepEqual(leaks, [])
  log('код сайту не вийшов із рамки')

  // Сторінки, «Назад», адреса й перехід до місця на сторінці.
  const before = Date.now()
  await site(olya).getByRole('link', { name: 'Про нас' }).tap()
  await heading(olya, 'Команда')
  log(`перехід на іншу сторінку: ${Date.now() - before} мс`)
  await until('scrolled to the heading', 5_000, () => olya.mainFrame().childFrames().at(-1).evaluate(() => scrollY > 1000))
  assert.ok(olya.url().endsWith('/about.html#team'), olya.url())
  const deep = await phone('Посилання на сторінку')
  await deep.goto(olya.url())
  await heading(deep, 'Команда')
  await deep.close()
  await olya.goBack()
  await heading(olya, 'Перша версія')
  const popup = olya.waitForEvent('popup')
  // Лише миша: у Playwright для Firefox після дотику, що відкрив вкладку з рамки, сторінка
  // більше не отримує подій миші. Так само поводиться порожня сторінка без нашого коду.
  await site(olya).getByRole('link', { name: 'назовні' }).click()
  await (await popup).close()
  await until('the outside link opens', 5_000, () => leaks.includes('/clicked'))
  leaks.length = 0
  await Promise.all(['escape.html', 'form.html'].map(async name => {
    const runaway = await phone(name)
    await runaway.goto(`${link}/${name}`)
    await status(runaway, /копі/)
    await runaway.waitForTimeout(1_000)
    assert.deepEqual(leaks, [], 'сайт перевів рамку на чужу адресу')
    await runaway.close()
  }))

  // T-SITE-8: у браузері лишився кеш старої збірки, яка сайтів не знала.
  const updatedServer = replaceable()
  const updatedUrl = `http://localhost:${await listen(updatedServer)}/`
  const addr = hosts[0].proc.text.match(/\S+webrtc-direct\S+/)[0]
  updatedServer.swap = name => oldBuild(addr)[name]
  const returning = await phone('Після старої збірки')
  await returning.goto(updatedUrl)
  await returning.evaluate(async () => { await navigator.serviceWorker.ready })
  updatedServer.swap = undefined
  await returning.goto(link.replace(url, updatedUrl))
  await heading(returning, 'Перша версія')
  await returning.close()
  log('сайт відкрито з першого разу там, де лежав кеш старої збірки')
  // Помилку ядра видно, а кнопка повтору відкриває сайт, щойно причина зникла.
  updatedServer.swap = name => /^worker.*js$/.test(name) ? oldWorker(addr) : undefined
  const unlucky = await phone('Помилка ядра')
  await unlucky.goto(link.replace(url, updatedUrl))
  await unlucky.getByText('Не вдалося відкрити сайт').waitFor({ timeout: 10_000 })
  await shot(unlucky, 'site-error')
  updatedServer.swap = undefined
  await unlucky.evaluate(async () => { for (const r of await navigator.serviceWorker.getRegistrations()) await r.unregister(); for (const n of await caches.keys()) await caches.delete(n) })
  await unlucky.getByRole('button', { name: 'Спробувати ще раз' }).tap()
  await heading(unlucky, 'Перша версія')
  await unlucky.close()
  updatedServer.close()
  log('помилку видно, повтор відкриває сайт')

  // Хост гине назавжди: kill -9 і порожній диск.
  const victim = hosts.find(h => h.holds())
  await victim.kill()
  rmSync(victim.dir, { recursive: true })
  const fell = Date.now()
  await open('Новий читач після падіння хоста')
  const rest = hosts.filter(h => h !== victim)
  await until('three copies on hosts', 90_000, () => rest.every(h => h.holds()))
  log(`хости: 3 копії через ${((Date.now() - fell) / 1000).toFixed(1)} с`)
  await status(olya, /3 копії/)
  log(`знову 3 копії через ${((Date.now() - fell) / 1000).toFixed(1)} с`)

  // Нова версія з'являється у відкритому сайті, коли людина цього захоче.
  writeContent(out, 'Друга версія')
  const space = call('site', 'list', '--dir', me).split(' ')[0]
  const updated = Date.now()
  call('site', 'update', space, content, '--dir', me)
  const renew = olya.getByRole('button', { name: 'Показати нову версію' })
  await renew.waitFor()
  await shot(olya, 'site-renew')
  await renew.tap()
  await heading(olya, 'Друга версія')
  const delay = Date.now() - updated
  log(`нова версія в читача через ${delay} мс після команди`)
  assert.ok(delay < 3_000, 'хости не повідомили читача одразу (SYNC-3)')

  // SITE-9: друга вкладка поруч, потім без сайту-переглядача й без хостів.
  const second = await tab(olya.context(), 'Друга вкладка')
  await second.goto(link)
  await heading(second, 'Друга версія')
  await until('service worker', 20_000, () => olya.evaluate(async () => (await navigator.serviceWorker.getRegistration())?.active?.state === 'activated'))
  await Promise.all(rest.map(h => h.kill()))
  server.closeAllConnections()
  await new Promise(resolve => server.close(resolve))
  const offline = Date.now()
  await olya.reload()
  await heading(olya, 'Друга версія')
  log(`без мережі сайт відкрито за ${Date.now() - offline} мс`)
  await status(olya, /без мережі|з'єднуюся/)
  await second.reload()
  await heading(second, 'Друга версія')
  await shot(olya, 'site-offline')

  for (const p of pages) {
    const odd = p.errors.filter(e => !/net::ERR|Failed to load|ServiceWorker|Content[- ]Security[- ]Policy|Content at moz-nullprincipal|sandbox|Blocked|blocked|NetworkError|404|can.t establish/i.test(e))
    assert.deepEqual(odd, [], p.name)
  }
  log('усе гаразд')
} catch (err) {
  failed = true
  console.error(err)
  for (const p of pages) {
    if (p.isClosed()) continue
    console.error(`--- ${p.name}: ${p.errors.join('\n')}\n${await p.locator('body').innerText().catch(() => '')}`)
  }
  dump()
} finally {
  await browser.close()
  server.close()
  evil.close()
  cleanup()
}
process.exit(failed ? 1 : 0)
