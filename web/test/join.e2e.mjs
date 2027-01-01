// T-M3B: люди без ключів, кодів і термінала. Оля створює чат кнопкою, Іван заходить за
// запрошенням і просить доступ, Оля дозволяє. Марта заходить на чужий сайт і публікує свій.
// Справжні процеси holdfastd, у яких оператор увімкнув роздачу місця (HOST-7).
//
//   npm run test:e2e:join       BROWSER=firefox вибирає рушій, SHOTS=тека зберігає знімки
import assert from 'node:assert/strict'
import { cpSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import { buildDaemon, call, cleanup, dump, Host, log, root, serve, until, work } from './hosts.mjs'

const playwright = createRequire(import.meta.url)('playwright')
const engine = process.env.BROWSER ?? 'chromium'
const shots = process.env.SHOTS
const server = serve(path.join(root, 'web/dist'))

let failed = false
const browser = await playwright[engine].launch()
const pages = []
try {
  buildDaemon()
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const url = `http://localhost:${server.address().port}/`
  const hosts = [1, 2].map(n => new Host(n))
  await Promise.all(hosts.map(h => h.start()))

  const phone = async (name, copied = true) => {
    const { userAgent, isMobile, ...device } = playwright.devices['Pixel 7']
    const context = await browser.newContext({ ...device, ...(engine === 'chromium' ? { userAgent, isMobile } : {}), locale: 'uk-UA' })
    if (copied) {
      await context.addInitScript(() => {
        Object.defineProperty(navigator, 'share', { value: undefined })
        Object.defineProperty(navigator, 'clipboard', { value: { writeText: async text => { window.copied = text } } })
      })
    }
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
    await page.screenshot({ path: path.join(shots, `join-${name}.png`) })
  }
  const button = (page, name) => page.getByRole('button', { name, exact: true })
  const taken = async (page, mark) => await until(mark, 10_000, async () => {
    const t = await page.evaluate(() => window.copied ?? '')
    return t.includes(mark) && t
  })
  const write = async (page, text) => {
    await page.getByLabel('Повідомлення').fill(text)
    await button(page, 'Надіслати').tap()
  }
  const message = (page, text, state) =>
    page.locator(`.msg${state ? `[data-state=${state}]` : ''}`).filter({ hasText: text }).waitFor({ timeout: 30_000 })

  // Хост оператора дізнаються з чужого сайту: так уперше приходить і справжня людина.
  const content = path.join(work, 'first')
  mkdirSync(content)
  writeFileSync(path.join(content, 'index.html'), '<!doctype html><title>Перший</title><h1>Чужий сайт</h1>')
  const me = path.join(work, 'me')
  const key = call('site', 'key', '--dir', me)
  const first = call('site', 'create', content, '--dir', me, '--viewer', `${url}site.html`, ...hosts.flatMap(h => ['--host', h.allow(key, '64MiB')]))

  // Без дозволу оператора місця ніхто не дає.
  const marta = await phone('Марта')
  await marta.goto(first)
  await marta.frameLocator('iframe').getByText('Чужий сайт').waitFor({ timeout: 30_000 })
  await marta.getByRole('link', { name: 'Зробити свій' }).click()
  await marta.getByRole('heading', { name: 'Опублікувати сайт' }).waitFor()
  assert.equal(await marta.evaluate(() => location.hash), '')
  const site = path.join(work, 'my-site') // з кирилицею в назві теки Playwright зависає
  mkdirSync(path.join(site, 'css'), { recursive: true })
  writeFileSync(path.join(site, 'index.html'), '<!doctype html><title>Вишивка Марти</title><link rel="stylesheet" href="css/main.css"><h1>Вишивка</h1><img src="photo.jpg" alt="">')
  writeFileSync(path.join(site, 'css/main.css'), 'h1 { color: rgb(1, 2, 3) }')
  writeFileSync(path.join(site, 'photo.jpg'), Buffer.alloc(3 << 20, 7))
  writeFileSync(path.join(site, '.env'), 'SECRET=1')
  await marta.getByLabel('Вибрати теку').setInputFiles(site)
  await marta.getByText(/Вибрано 3 файли, 3,1 МБ/).waitFor()
  await marta.getByText('Приховані файли пропущено: 1').waitFor()
  await button(marta, 'Опублікувати').tap()
  await marta.getByText('Жоден знайомий хост зараз не дає місця').waitFor({ timeout: 20_000 })
  await shot(marta, '1-refused')
  log('без дозволу оператора хости місця не дають')

  for (const h of hosts) call('offer', '--dir', h.dir, '--quota', '16MiB', '--total', '64MiB')
  const pressed = Date.now()
  await button(marta, 'Опублікувати').tap()
  await marta.getByText(/Опубліковано/).waitFor({ timeout: 60_000 })
  log(`сайт на 3 МБ опубліковано кнопкою за ${((Date.now() - pressed) / 1000).toFixed(1)} с`)
  await marta.getByText('Опубліковано, 2 копії').waitFor({ timeout: 30_000 })
  log('обидві копії повні')
  await marta.locator('.qr').waitFor()
  await shot(marta, '2-published')
  await button(marta, 'Поділитися посиланням').tap()
  const link = await taken(marta, 'site.html#hfspace1.')

  const reader = await phone('Читач')
  await reader.goto(link)
  // Під час оновлення попередня сторінка лишається, доки нова не готова: дивимося на останню.
  const shown = reader.locator('iframe').last().contentFrame()
  await shown.getByRole('heading', { name: 'Вишивка' }).waitFor({ timeout: 30_000 })
  assert.equal(await shown.locator('h1').evaluate(el => getComputedStyle(el).color), 'rgb(1, 2, 3)')
  log('інша людина відкрила його за посиланням')

  // Нова версія того самого сайту з одного файлу.
  await button(marta, 'Опублікувати нову версію').tap()
  const single = { name: 'сторінка.html', mimeType: 'text/html', buffer: Buffer.from('<!doctype html><title>Вишивка Марти</title><h1>Нова вишивка</h1>') }
  await marta.getByLabel('Вибрати файли').setInputFiles(single)
  await button(marta, 'Опублікувати').tap()
  await marta.getByText(/Опубліковано/).waitFor({ timeout: 30_000 })
  await button(reader, 'Показати нову версію').tap({ timeout: 30_000 })
  await shown.getByRole('heading', { name: 'Нова вишивка' }).waitFor()
  log('сайт оновлено кнопкою')
  await button(marta, 'Назад').tap()
  await marta.getByRole('button', { name: 'Вишивка Марти' }).waitFor()
  await shot(marta, '3-home')

  // Чат без кодів: хости Оля знає з того ж сайту, який відкрила в застосунку.
  const olya = await phone('Оля')
  await olya.goto(url)
  await button(olya, 'Створити чат').tap()
  await button(olya, 'Створити').tap()
  await olya.getByText('Не вдалося знайти, де зберегти дані').waitFor()
  await olya.goto(`${url}#publish:${first.split('#')[1]}`)
  await button(olya, 'Назад').tap()
  await button(olya, 'Створити чат').tap()
  await olya.getByLabel('Назва, яку бачите лише ви').fill('Похід')
  const create = Date.now()
  await button(olya, 'Створити').tap()
  await button(olya, 'Запросити людей').waitFor({ timeout: 20_000 })
  log(`чат без кодів створено за ${((Date.now() - create) / 1000).toFixed(1)} с`)
  await shot(olya, '4-empty')
  await button(olya, 'Запросити людей').tap()
  await olya.locator('.qr').waitFor()
  await shot(olya, '5-invite')
  await button(olya, 'Надіслати запрошення').tap()
  const invite = await taken(olya, '#hfinvite1.')
  assert.ok(invite.length < 700, `запрошення на ${invite.length} символів погано читається з QR-коду`)
  await button(olya, 'Назад').tap()
  await olya.getByLabel('Як вас підписувати?').fill('Оля')
  await write(olya, 'Збираємось о восьмій')
  await message(olya, 'о восьмій', 'saved')

  // Іван читає й пише лише після дозволу: чат зашифровано.
  const ivan = await phone('Іван')
  const opened = Date.now()
  await ivan.goto(invite)
  await ivan.getByLabel('Щоб увійти в чат, назвіться').waitFor({ timeout: 30_000 })
  log(`запрошений може просити доступ через ${((Date.now() - opened) / 1000).toFixed(1)} с`)
  assert.equal(await ivan.evaluate(() => location.hash), '', 'ключ запрошення не лишається в адресі')
  assert.equal(await ivan.getByLabel('Повідомлення').count(), 0)
  assert.equal(await ivan.locator('.msg').count(), 0, 'без дозволу читати нічого')
  // T-JOIN-6: що робити далі, видно одразу, навіть якщо вийти зі чату або перезавантажити сторінку.
  await ivan.locator('.status').getByText('Ви ще не в чаті').waitFor()
  if (engine === 'chromium') {
    const intent = await ivan.getByRole('link', { name: 'Відкрити в застосунку' }).getAttribute('href')
    assert.ok(intent.startsWith(`intent://chat#${invite.split('#')[1]}#Intent;`))
  }
  for (const leave of [() => button(ivan, 'До списку чатів').tap(), () => ivan.reload()]) {
    await leave()
    await ivan.getByRole('button', { name: /Чат .*Натисніть, щоб попросити доступ/ }).waitFor({ timeout: 10_000 })
  }
  // T-GUI-11: застосунку на телефоні немає, і браузер повернув людину сюди.
  await ivan.goto(invite.replace('#', '?app=none#'))
  await ivan.getByText('Застосунку Holdfast на цьому телефоні немає').waitFor()
  assert.equal(await ivan.evaluate(() => location.search), '')
  await ivan.getByLabel('Щоб увійти в чат, назвіться').fill('Іван')
  await shot(ivan, '6-newcomer')
  await button(ivan, 'Попросити доступ').tap()
  await ivan.getByText('Прохання надіслано').waitFor()
  const asked = Date.now()
  await olya.locator('.request').filter({ hasText: 'Іван' }).waitFor()
  log(`власниця побачила прохання через ${((Date.now() - asked) / 1000).toFixed(1)} с`)
  await shot(olya, '7-request')

  // Після перезавантаження прохання не губиться й удруге не просить.
  await ivan.reload()
  await ivan.getByRole('button', { name: /Чат .*Чекаємо, доки вас впустять/ }).tap()
  await ivan.getByText('Прохання надіслано').waitFor()
  await button(olya, 'Дозволити').tap()
  const allowed = Date.now()
  await ivan.getByLabel('Повідомлення').waitFor()
  await message(ivan, 'о восьмій')
  log(`після «Дозволити» можна читати й писати через ${((Date.now() - allowed) / 1000).toFixed(1)} с`)
  await write(ivan, 'Буду!')
  await message(ivan, 'Буду!', 'saved')
  await message(olya, 'Буду!')
  assert.equal(await olya.locator('.request').count(), 0)

  // T-START: людина з порожнім браузером відкрила головну сторінку. Перший хост назвала сторінка.
  const withStart = path.join(work, 'with-start')
  cpSync(path.join(root, 'web/dist'), withStart, { recursive: true })
  writeFileSync(path.join(withStart, 'start.txt'), first.split('#')[1])
  const site3 = serve(withStart)
  await new Promise(resolve => site3.listen(0, '127.0.0.1', resolve))
  const newbie = await phone('Новачок')
  await newbie.goto(`http://localhost:${site3.address().port}/`)
  await button(newbie, 'Опублікувати сайт').tap()
  await newbie.getByLabel('Вибрати файли').setInputFiles(single)
  await button(newbie, 'Опублікувати').tap()
  await newbie.getByText(/Опубліковано/).waitFor({ timeout: 30_000 })
  await newbie.close()
  site3.close()
  log('новачок опублікував сайт із головної сторінки')

  // T-OFFER-6: до другого хоста цей телефон не дістається, як до комп'ютера за роутером. Місце там
  // він просить через перший, і новий чат має копію в обох.
  const far = await phone('Здалеку')
  await far.addInitScript(port => {
    const set = RTCPeerConnection.prototype.setRemoteDescription
    RTCPeerConnection.prototype.setRemoteDescription = async function (d) {
      if (d.sdp.includes(` ${port} `)) { globalThis.blocked = true; throw new Error('unreachable') }
      return await set.call(this, d)
    }
  }, hosts[1].port)
  await far.goto(first)
  await far.frameLocator('iframe').getByText('Чужий сайт').waitFor({ timeout: 30_000 })
  await far.getByRole('link', { name: 'Зробити свій' }).click()
  await button(far, 'Назад').tap()
  await button(far, 'Створити чат').tap()
  const wanted = Date.now()
  await button(far, 'Створити').tap()
  await button(far, 'Запросити людей').waitFor({ timeout: 20_000 })
  const waited = Date.now() - wanted
  assert.equal(await far.evaluate(() => globalThis.blocked), true, 'the second host was reachable')
  await far.getByLabel('Як вас підписувати?').fill('Здалеку')
  await write(far, 'Є хто?')
  await message(far, 'Є хто?', 'saved')
  const id = (await far.getByRole('heading', { level: 1 }).textContent()).split(' ')[1]
  for (const h of hosts) await until(`copy on ${h.dir}`, 20_000, () => h.read().spaces.some(s => s.space.startsWith(id)))
  await far.close()
  log(`чат із копією на недосяжному хості створено за ${(waited / 1000).toFixed(1)} с`)

  // T-UPD: вийшла нова збірка. Хто щойно відкрив запрошення, одразу потрапляє в неї з тим самим
  // запрошенням. Хто вже щось робить, отримує кнопку, а набране лишається.
  const release = path.join(work, 'release')
  cpSync(path.join(root, 'web/dist'), release, { recursive: true })
  const site2 = serve(release)
  await new Promise(resolve => site2.listen(0, '127.0.0.1', resolve))
  const moved = invite.replace(url, `http://localhost:${site2.address().port}/`)
  const publish = n => {
    for (const [f, from, to] of [['index.html', /<title>.*<\/title>/, `<title>Збірка ${n}</title>`], ['sw.js', /const VERSION = '[^']*'/, `const VERSION = 'holdfast-${n}'`]]) {
      writeFileSync(path.join(release, f), readFileSync(path.join(release, f), 'utf8').replace(from, to))
    }
  }
  const title = async (page, n) => { await page.waitForFunction(t => document.title === t, `Збірка ${n}`, { timeout: 20_000 }) }
  publish(1)
  const guest = await phone('Гість')
  await guest.goto(moved)
  await guest.evaluate(async () => { await navigator.serviceWorker.ready })
  await guest.goto('about:blank')
  publish(2)
  await guest.goto(moved)
  await title(guest, 2)
  await guest.getByLabel('Щоб увійти в чат, назвіться').fill('Гість')
  assert.equal(await guest.evaluate(() => location.hash), '')
  await guest.getByLabel('Щоб увійти в чат, назвіться').press('End')
  publish(3)
  await guest.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')) })
  await button(guest, 'Оновити').waitFor({ timeout: 20_000 })
  await shot(guest, '8-update')
  assert.equal(await guest.getByLabel('Щоб увійти в чат, назвіться').inputValue(), 'Гість')
  assert.ok(await guest.evaluate(() => document.documentElement.scrollHeight <= innerHeight), 'смуга не виштовхує поле за екран')
  await button(guest, 'Оновити').tap()
  await title(guest, 3)
  await guest.close()
  site2.close()
  log('нова збірка вмикається сама')

  // T-OPS-5b: посилання відкрили всередині Telegram. Порада є до прохання, посилання не губиться.
  const inside = await phone('У Telegram')
  await inside.addInitScript(() => { window.TelegramWebviewProxy = {} })
  await inside.goto(invite)
  await inside.getByText('Краще відкрийте чат у').waitFor({ timeout: 30_000 })
  await shot(inside, '9-inside-app')
  assert.equal(await inside.evaluate(() => location.hash), invite.slice(invite.indexOf('#')))
  await button(inside, 'Скопіювати посилання').tap()
  assert.equal(await inside.evaluate(() => window.copied), invite)
  assert.equal(await ivan.getByText('Краще відкрийте чат у').count(), 0)
  await inside.close()
  log('у вбудованому браузері видно пораду')

  // Відмова й вимкнене посилання.
  const stranger = await phone('Чужий')
  await stranger.goto(invite)
  await stranger.getByLabel('Щоб увійти в чат, назвіться').fill('Чужий')
  await button(stranger, 'Попросити доступ').tap()
  await button(olya, 'Відхилити').tap()
  await stranger.getByText('Ваше прохання відхилили').waitFor()
  await button(olya, 'Запросити').tap()
  await button(olya, 'Вимкнути посилання').tap()
  await button(olya, 'Точно вимкнути?').tap()
  await olya.getByText('Посилання вимкнено').waitFor()
  const late = await phone('Запізнілий')
  await late.goto(invite)
  await late.getByText('Хост не віддає вам цей чат').waitFor({ timeout: 30_000 })
  await button(olya, 'Створити нове').tap()
  await button(olya, 'Надіслати запрошення').tap()
  const next = await until('нове запрошення', 10_000, async () => {
    const t = await olya.evaluate(() => window.copied)
    return t !== invite && t
  })
  await late.goto('about:blank')
  await late.goto(next)
  await late.getByLabel('Щоб увійти в чат, назвіться').waitFor({ timeout: 30_000 })
  await button(olya, 'Назад').tap()
  await write(olya, 'Чат далі живий')
  await message(olya, 'Чат далі живий', 'saved')
  await message(ivan, 'Чат далі живий')
  log('відмова, вимкнене й нове посилання працюють')

  for (const p of pages) assert.deepEqual(p.errors.filter(e => !/net::ERR|Failed to load resource|ServiceWorker/.test(e)), [], p.name)
  log('усе гаразд')
} catch (err) {
  failed = true
  console.error(err)
  for (const p of pages) {
    if (p.isClosed()) continue
    console.error(`--- ${p.name}: ${p.errors.join('; ')}\n${await p.locator('body').innerText().catch(() => '')}`)
  }
  dump()
} finally {
  await browser.close()
  server.close()
  cleanup()
}
process.exit(failed ? 1 : 0)
