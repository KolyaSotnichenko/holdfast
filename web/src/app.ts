// Чат Holdfast у браузері. Застосунок лише показує простір, усе інше робить SDK.
import { type Entry, Holdfast, type SpaceView } from 'holdfast-sdk'
import { appIntent, insideApp, isAndroid, isApple } from './browser.ts'
import { copy, h, iconButton, pageWorker, share, toast } from './dom.ts'
import { copiesText, plural } from './words.ts'
import { decodeMessage, encodeMessage, fitName, type Message, printable, problem } from './message.ts'
import { act, backButton, confirmed, errorLine, explain, onLeave, page, qrImage, root, show } from './screen.ts'
import { create } from './start.ts'
import { canKeep, canShare, isApp, publicUrl, seeds } from './native.ts'
import { sharingRow } from './sharing.ts'
import { copiesRow, keepAll, used } from './copies.ts'
import { showPublish, showSite, sites } from './sites.ts'

declare const WORKER: string
declare const CORE: string

const PAGE = 200 // стільки останніх повідомлень показуємо одразу

let client: Holdfast
/** Firefox питає людину, тож відповідь може прийти пізно або ніколи. */
let persistent: Promise<boolean>
// --- Локальні налаштування: ім'я й назви чатів. Ключі та записи тримає SDK. ---

const settings = {
  get name (): string { return localStorage.getItem('name') ?? '' },
  set name (v: string) { localStorage.setItem('name', fitName(v)) },
  title (space: string): string { return localStorage.getItem(`title:${space}`) || `Чат ${space.slice(0, 6)}` },
  setTitle (space: string, v: string): void { localStorage.setItem(`title:${space}`, v.trim().slice(0, 60)) }
}

const inApp = !isApp && insideApp(window, navigator.userAgent, (navigator as { standalone?: boolean }).standalone === true)
/** Посилання, за якими чати відкрито щойно: щоб перенести їх у звичайний браузер. */
const links = new Map<string, string>()

const shortKey = (key: string): string => key.slice(0, 8)

function storageNotice (): HTMLElement {
  const el = h('p', { className: 'notice', hidden: true },
    'Браузер не обіцяє зберігати дані цього сайту. Якщо довго його не відкривати, він може стерти ваш ключ і повідомлення з черги. ' +
    // На iOS сторінка з головного екрана має окреме сховище: порада додати її туди дала б нового користувача.
    (isApple(navigator.userAgent) ? 'Заходьте сюди хоча б раз на тиждень.' : 'Додайте сторінку на головний екран або в закладки.'))
  void persistent.then(yes => { el.hidden = yes || isApp })
  return el
}

// --- Список чатів і сайтів ---

const titleOf = (space: string): string => sites.title(space) ?? settings.title(space)

function showHome (): void {
  keepAll(client, titleOf).catch(() => {}) // стан і помилки показує екран копій
  const chats = client.spaces.filter(space => sites.title(space) === null)
  const own = client.spaces.filter(space => sites.title(space) !== null)
  const list = h('ul', { className: 'list' })
  const link = h('input', { type: 'text', autocomplete: 'off', placeholder: 'https://…' })
  const error = errorLine()
  const open = h('button', { className: 'button main', type: 'submit' }, 'Відкрити')
  const form = h('form', { className: 'form', onsubmit: e => { e.preventDefault(); void act(open, error, async () => { await join(link.value) }) } },
    h('label', { className: 'field' }, 'Посилання на чат або сайт', link), h('div', { className: 'row' }, open), error)
  show(...page('Чати', iconButton('gear', 'Налаштування', showSettings),
    storageNotice(),
    chats.length === 0
      ? h('p', {}, 'Тут ще порожньо. Щоб потрапити в чат знайомих, попросіть у них запрошення: у чаті вони натискають «Запросити», потім «Надіслати запрошення». Відкрийте надіслане посилання, і все.')
      : list,
    h('section', {}, h('h2', {}, 'Відкрити за посиланням'), form),
    h('section', {}, h('h2', {}, 'Створити своє'),
      h('div', { className: 'row' }, h('button', { className: 'button', type: 'button', onclick: showCreate }, 'Створити чат'),
        h('button', { className: 'button', type: 'button', onclick: () => { showPublish(client, showHome) } }, 'Опублікувати сайт'))),
    ...(canKeep ? [copiesRow(client, titleOf, showHome)] : []),
    ...(canShare ? [h('section', {}, h('h2', {}, 'Цей комп\'ютер'), sharingRow(showHome))] : []),
    h('section', { hidden: own.length === 0 }, h('h2', {}, 'Мої сайти'), h('ul', { className: 'list' }, ...own.map(space => h('li', {},
      h('button', { className: 'chat', type: 'button', onclick: () => { showSite(client, showHome, space) } }, h('b', {}, sites.title(space)!))))))))
  const stops = chats.map(space => {
    const preview = h('span', {}, CONNECTING)
    list.append(h('li', {}, h('button', { className: 'chat', type: 'button', onclick: () => { showChat(space) } },
      h('b', {}, settings.title(space)), preview)))
    return client.subscribe(space, view => {
      const last = view.entries.findLast(e => e.state !== 'refused')
      const m = last !== undefined ? decodeMessage(last.payload) : undefined
      const [asks] = view.requests
      const outside = standing(view)
      preview.classList.toggle('asks', asks !== undefined || view.asking === 'can')
      preview.textContent = asks !== undefined
        ? `${printable(asks.name)} просить доступ${view.requests.length > 1 ? `, і ще ${view.requests.length - 1}` : ''}`
        : m !== undefined
          ? `${last!.author === client.user ? 'Ви' : printable(m.name) || shortKey(last!.author)}: ${printable(m.text)}`
          : !view.ready ? (view.refused === 'NO_ACCESS' ? 'Хост не віддає вам цей чат' : CONNECTING)
            : view.asking === 'can' ? 'Натисніть, щоб попросити доступ'
              : outside ?? (view.private && !view.hasKey ? 'Читати можна буде, коли вас впустять' : 'Повідомлень ще немає')
    })
  })
  onLeave(() => { for (const stop of stops) stop() })
}

async function join (text: string): Promise<void> {
  // Приймаємо і саме посилання, і адресу сторінки з ним після #.
  const site = /site\.html(#.+)$/s.exec(text.trim())
  if (site !== null) { location.href = `./site.html${site[1]!}`; return }
  const code = text.trim().split('#').at(-1)!
  const space = await client.join(code)
  links.set(space, code)
  showChat(space)
}

function showCreate (): void {
  const title = h('input', { type: 'text', maxLength: 60, placeholder: 'Наприклад, Родина' })
  const codes = h('textarea', { rows: 5, placeholder: 'hfgrant1.…', spellcheck: false })
  const open = h('input', { type: 'checkbox' })
  const error = errorLine()
  const go = h('button', { className: 'button main', type: 'button' }, 'Створити')
  go.onclick = () => {
    void act(go, error, async () => {
      const hosts = codes.value.split(/\s+/).filter(s => s !== '')
      const space = await create(client, { ...(hosts.length > 0 ? { hosts } : {}), open: open.checked })
      if (title.value.trim() !== '') settings.setTitle(space, title.value)
      showChat(space)
    })
  }
  show(...page('Новий чат', backButton('Назад', showHome),
    h('label', { className: 'field' }, 'Назва, яку бачите лише ви', title),
    h('section', {}, h('label', { className: 'check' }, open, 'Писати може кожен, хто має посилання'),
      h('p', { className: 'hint' }, 'Зазвичай ви впускаєте кожного окремо, а повідомлення зашифровані: власники хостів бачать лише шифр. З цією позначкою чат відкритий. Його читає кожен, хто має посилання, і власники хостів теж.')),
    h('details', {}, h('summary', {}, 'У мене є коди згоди хостів'), h('label', { className: 'field' }, 'Коди згоди хостів', codes),
      h('p', { className: 'hint' }, 'По одному в рядку. Код дає власник хоста, на якому працює holdfastd. Без кодів застосунок сам попросить місце.')),
    error, h('div', { className: 'row' }, go)))
}

function showSettings (): void {
  const name = h('input', { type: 'text', value: settings.name, oninput: () => { settings.name = name.value } })
  show(...page('Налаштування', backButton('Назад', showHome),
    storageNotice(),
    h('section', {}, h('label', { className: 'field' }, 'Ваше ім\'я', name),
      h('p', { className: 'hint' }, 'Його побачать інші поруч із вашими повідомленнями. Ім\'я може вписати хто завгодно, тому поруч завжди видно початок ключа.')),
    keySection()))
}

const keySection = (): HTMLElement => h('section', {}, h('h2', {}, 'Ваш ключ'),
  h('p', { className: 'key' }, client.user),
  h('p', { className: 'hint' }, 'За ним вас упізнають у чатах. Секретна частина ключа лежить лише ' + (isApp ? 'у сховищі ключів цього пристрою' : 'в цьому браузері') + ', копії немає.'),
  h('div', { className: 'row' }, h('button', { className: 'button small', type: 'button', onclick: () => { void copy(client.user) } }, 'Скопіювати ключ')))

// --- Чат ---

/** Стільки чекаємо, перш ніж казати про нестачу копій: щойно відкритий чат ще їх рахує. */
const PATIENCE = 20_000
/** Стільки чекаємо, перш ніж казати, що хост не віддає чату. */
const BARRED = 8_000

function warnings (v: SpaceView, short: boolean, barred: boolean): string[] {
  const list: string[] = []
  if (barred) list.push(v.ready ? 'Хост більше не віддає вам нових повідомлень цього чату.' : 'Хост не віддає вам цей чат. Запрошення вимкнули, доступ забрали або посилання не те. Попросіть нове запрошення.')
  if (!v.ready) return list
  if (v.locked > 0 && v.hasKey) list.push(`Ще не розшифровано: ${plural(v.locked, 'повідомлення', 'повідомлення', 'повідомлень')}. Чекаю на ключ від власника або адміна.`)
  if (v.hosts.length === 0) list.push('Жоден хост не зберігає цей чат.')
  else if (v.online && short) {
    list.push(`Звідси видно повних копій: ${v.copies} з ${v.want}. Інший хост вимкнено, або цей пристрій не може з'єднатися з ним напряму. Якщо хост не повернеться, його замінить запасний, а коли запасного немає, власник чату може додати хост.`)
  }
  if (v.behind.length > 0) {
    list.push(`Хост ${v.behind.map(shortKey).join(', ')} понад хвилину показує не всі повідомлення. Він щось приховує або відстав.`)
  }
  if (v.refused === 'QUOTA' && v.asking === 'sent') list.push('Хост не прийняв прохання: за цим посиланням їх уже забагато. Попросіть нове.')
  else if (v.refused === 'QUOTA') list.push('На хості закінчилося місце для цього чату.')
  else if (v.refused === 'INVALID') list.push('Хост не прийняв ваше повідомлення.')
  return list
}

const CONNECTING = 'З\'єднуюся…'

/** Чому людина ще не в чаті, за яким прийшла із запрошенням (ACL-11a). Відкритий для читання чат вона вже бачить. */
function standing (v: SpaceView): string | undefined {
  if (!v.ready || !v.private || v.canWrite) return undefined
  switch (v.asking) {
    case 'can': return 'Ви ще не в чаті'
    case 'sent': return 'Чекаємо, доки вас впустять'
    case 'wait': return 'Чекаємо на запрошення'
    case 'declined': return 'Вас не впустили'
    case 'off': return 'Запрошення вимкнено'
  }
  return undefined
}

function statusText (v: SpaceView, short: boolean): string {
  const queued = v.entries.filter(e => e.state === 'queued').length
  const waiting = queued > 0 ? `, у черзі ${queued}` : ''
  if (!v.online) return (v.ready ? 'Немає зв\'язку з хостами' : CONNECTING) + waiting
  if (!v.ready) return 'Завантажую повідомлення…'
  const outside = standing(v)
  if (outside !== undefined) return outside
  const copies = v.copies >= v.want || short ? `, ${copiesText(v.copies)}` : ''
  return `На зв'язку${copies}${v.private ? '' : ', без шифрування'}${waiting}`
}

function showChat (space: string): void {
  used(space)
  const status = h('div', { className: 'status' }, 'Відкриваю…')
  status.setAttribute('role', 'status')
  const notices = h('div', {})
  const asks = h('div', {})
  const items = h('ol', {})
  const log = h('div', { className: 'log', tabIndex: 0 }, items)
  const foot = h('div', {})
  show(h('header', { className: 'bar' }, backButton('До списку чатів', showHome),
    h('div', { className: 'title' }, h('h1', {}, settings.title(space)), status),
    iconButton('invite', 'Запросити', () => { showInvite(space, () => { showChat(space) }) }),
    iconButton('info', 'Про чат', () => { showDetails(space) })), notices, asks, log, foot)

  const rows = new Map<string, HTMLElement>()
  let limit = PAGE
  let latest: SpaceView
  let mode = ''

  const older = h('button', { className: 'button small', type: 'button' }, 'Показати старіші')
  older.onclick = () => {
    const from = log.scrollHeight - log.scrollTop
    limit += PAGE
    drawLog(latest)
    log.scrollTop = log.scrollHeight - from
  }

  const start = h('li', { className: 'start' }, 'Повідомлень ще немає.',
    h('button', { className: 'button main', type: 'button', onclick: () => { showInvite(space, () => { showChat(space) }) } }, 'Запросити людей'))

  function drawLog (v: SpaceView): void {
    const nodes: Node[] = v.entries.length > limit ? [h('li', { className: 'day' }, older)] : []
    if (v.ready && v.entries.length === 0 && isAdmin(v)) nodes.push(start)
    let day = ''
    let author = ''
    for (const e of v.entries.slice(-limit)) {
      const m = decodeMessage(e.payload)
      const date = m !== undefined ? new Date(m.time * 1000).toLocaleDateString('uk', { day: 'numeric', month: 'long' }) : day
      if (date !== day) nodes.push(h('li', { className: 'day' }, date))
      const first = e.author !== author || date !== day
      day = date
      author = e.author
      const key = `${e.id} ${e.state} ${first}`
      let row = rows.get(key)
      if (row === undefined) rows.set(key, row = messageRow(e, m, first))
      nodes.push(row)
    }
    // Не чіпаємо вузли, які вже на місці, щоб не збивати виділення й читача екрана.
    nodes.forEach((n, i) => { if (items.childNodes[i] !== n) items.insertBefore(n, items.childNodes[i] ?? null) })
    while (items.childNodes.length > nodes.length) items.lastChild!.remove()
  }

  function drawFoot (v: SpaceView): void {
    const next = !v.ready ? 'wait' : v.canWrite ? v.hasKey || !v.private ? 'write' : 'key' : `read ${v.asking} ${v.private} ${v.hasKey}`
    if (next === mode) return
    mode = next
    if (next === 'write') foot.replaceChildren(composer(space))
    else if (next === 'key') foot.replaceChildren(h('div', { className: 'locked' }, 'Вас впустили. Чекаю на ключ від чату: його надішле власник або адмін, щойно буде на зв\'язку.'))
    else foot.replaceChildren(...v.ready ? [newcomer(space, v)] : [])
  }

  const askError = errorLine()
  let asked = ''
  function drawAsks (v: SpaceView): void {
    const now = JSON.stringify(v.requests)
    if (now === asked) return
    asked = now
    asks.replaceChildren(...v.requests.slice(0, MAX_SHOWN).map(r => {
      const name = printable(r.name)
      const yes = h('button', { className: 'button small main', type: 'button' }, 'Дозволити')
      const no = h('button', { className: 'button small', type: 'button' }, 'Відхилити')
      yes.onclick = () => { void act(yes, askError, async () => { await client.setRole(space, r.key, 'writer'); toast(`${name}: тепер у чаті`) }) }
      no.onclick = () => { void act(no, askError, async () => { await client.setRole(space, r.key, '') }) }
      return h('div', { className: 'request' }, h('div', {}, h('b', {}, name), ' ', h('small', {}, shortKey(r.key)), ' просить доступ', v.private && h('div', { className: 'hint' }, 'Побачить і всі попередні повідомлення')), yes, no)
    }), v.requests.length > MAX_SHOWN && h('p', { className: 'request hint' }, `І ще ${v.requests.length - MAX_SHOWN}. Якщо це чужі, вимкніть посилання: «Запросити», «Вимкнути посилання».`) || '', askError)
  }

  let shortSince = 0
  let barredSince = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  const draw = (v: SpaceView): void => {
    latest = v
    // Перша відмова звичайна: доки чат не відкрито, застосунок ще не знає, що треба довести доступ.
    const refused = v.refused === 'NO_ACCESS'
    const lacking = v.ready && v.online && v.copies < v.want
    const again = (delay: number): number => {
      clearTimeout(timer)
      timer = setTimeout(() => { draw(latest) }, delay)
      return Date.now()
    }
    if (!lacking) shortSince = 0
    else if (shortSince === 0) shortSince = again(PATIENCE)
    if (!refused) barredSince = 0
    else if (barredSince === 0) barredSince = again(BARRED)
    const barred = barredSince !== 0 && Date.now() - barredSince >= BARRED
    // Таймер один: коли спрацював коротший, довший заводимо знову.
    if (barred && shortSince !== 0 && Date.now() - shortSince < PATIENCE) again(PATIENCE - (Date.now() - shortSince))
    const short = shortSince !== 0 && Date.now() - shortSince >= PATIENCE
    const bottom = log.scrollHeight - log.scrollTop - log.clientHeight < 80
    status.textContent = statusText(v, short)
    const texts = warnings(v, short, barred)
    if (texts.join('\n') !== [...notices.children].map(n => n.textContent).join('\n')) {
      notices.replaceChildren(...texts.map(t => h('p', { className: 'notice' }, t)))
    }
    drawAsks(v)
    drawFoot(v)
    drawLog(v)
    if (bottom) log.scrollTop = log.scrollHeight
  }
  const stop = client.subscribe(space, draw)
  onLeave(() => { stop(); clearTimeout(timer) })
}

const isAdmin = (v: SpaceView): boolean => v.owner === client.user || v.role === 'admin'
const ASK_INVITE = 'Я бачу чат у Holdfast, але можу лише читати. Надішли мені, будь ласка, запрошення: онови сторінку, відкрий чат, натисни «Запросити» вгорі, а тоді «Надіслати запрошення».'
const MAX_SHOWN = 3 // стільки прохань видно одразу

/** Порада перейти у звичайний браузер, доки людина ще не попросила доступ (OPS-5b). */
function moveOut (space: string): HTMLElement | false {
  const code = links.get(space)
  if (!inApp || code === undefined) return false
  const browser = isApple(navigator.userAgent) ? 'Safari' : 'звичайному браузері'
  return h('div', { className: 'notice' }, h('p', {}, `Краще відкрийте чат у ${browser}. Зараз він усередині іншого застосунку, і в ${browser} доступ довелося б просити знову.`),
    h('div', { className: 'row' }, h('button', { className: 'button small', type: 'button', onclick: () => { void copy(publicUrl('', code)) } }, 'Скопіювати посилання')),
    h('p', {}, `Вставте його в адресний рядок. Або лишайтеся тут, якщо ${browser === 'Safari' ? 'Safari вам не потрібен' : 'так зручніше'}.`))
}

/** Перейти в застосунок краще до прохання: ключ у ньому інший (GUI-4a). */
function toApp (space: string): HTMLElement | false {
  const code = links.get(space)
  if (isApp || !isAndroid(navigator.userAgent) || code === undefined) return false
  return h('p', { className: 'hint' }, 'Маєте застосунок Holdfast? ', h('a', { href: appIntent(code, publicUrl('', '').slice(0, -1)) }, 'Відкрити в застосунку'))
}

/** Замість поля повідомлення: що може зробити той, кому писати ще не дозволили. */
function newcomer (space: string, v: SpaceView): HTMLElement {
  const box = (...nodes: Array<Node | string>): HTMLElement => h('div', { className: 'locked' }, ...nodes)
  switch (v.asking) {
    case 'can': {
      const name = h('input', { type: 'text', value: settings.name, autocomplete: 'name', required: true })
      const error = errorLine()
      const go = h('button', { className: 'button main', type: 'submit' }, 'Попросити доступ')
      return h('form', { className: 'locked', onsubmit: e => {
        e.preventDefault()
        void act(go, error, async () => {
          settings.name = name.value
          await client.ask(space, settings.name)
        })
      } }, moveOut(space), h('label', { className: 'field' }, v.private ? 'Щоб увійти в чат, назвіться' : 'Щоб писати тут, назвіться', name), h('div', { className: 'row' }, go),
      v.private && h('p', { className: 'hint' }, 'Повідомлення зашифровані. Ви побачите їх, коли вас впустять.'), toApp(space), error)
    }
    case 'sent': return box(v.private ? 'Прохання надіслано. Коли його приймуть, тут з\'являться повідомлення.' : 'Прохання надіслано. Коли його приймуть, тут з\'явиться поле для повідомлень.')
    case 'wait': return box('Запрошення ще не дійшло до хостів. Воно спрацює, щойно той, хто вас запросив, буде на зв\'язку.')
    case 'declined': return box(v.private ? 'Ваше прохання відхилили.' : 'Ваше прохання відхилили. Читати чат можна й далі.')
    case 'off': return box('Це запрошення вже вимкнули. Попросіть нове посилання.')
  }
  if (v.private) return box('Вам не дозволено писати в цьому чаті. Нові повідомлення читають лише ті, кого впустили.')
  return box('Це посилання дає лише читати. Щоб писати, потрібне запрошення від власника чату.',
    h('div', { className: 'row' }, h('button', { className: 'button main', type: 'button', onclick: () => { void share(ASK_INVITE) } }, 'Попросити запрошення')))
}

// --- Запрошення ---

function showInvite (space: string, back: () => void): void {
  const body = h('section', {}, h('p', {}, 'Готую посилання…'))
  const error = errorLine()
  show(...page('Запросити', backButton('Назад', back), body, error))
  const url = (code: string): string => publicUrl('', code)
  const link = (text: string, label: string, ...more: Array<Node | string>): void => {
    body.replaceChildren(qrImage(text),
      h('div', { className: 'row' }, h('button', { className: 'button main', type: 'button', onclick: () => { void share(text) } }, label)), ...more)
  }
  const hint = (text: string): HTMLElement => h('p', { className: 'hint' }, text)
  const make = async (v: SpaceView): Promise<void> => {
    if (v.private && !isAdmin(v)) {
      body.replaceChildren(h('p', {}, 'Запрошувати в цей чат можуть лише власник і адміни. Попросіть їх надіслати запрошення.'))
      return
    }
    if (v.open || !isAdmin(v)) {
      link(url(await client.invite(space)), 'Поділитися посиланням',
        hint(v.open ? 'Хто має посилання, може читати чат і писати в ньому.' : 'Хто має посилання, може читати чат. Запрошувати писати можуть лише власник і адміни.'))
      return
    }
    const off = confirmed('Вимкнути посилання', 'Точно вимкнути?', error, async () => {
      await client.closeInvites(space)
      const again = h('button', { className: 'button', type: 'button' }, 'Створити нове')
      again.onclick = () => { void act(again, error, async () => { await make(v) }) }
      body.replaceChildren(h('p', {}, 'Посилання вимкнено. Нових прохань за ним не буде.' + (v.private ? '' : ' Хто його вже має, може читати чат і далі.')), h('div', { className: 'row' }, again))
    })
    const read = h('button', { className: 'button small', type: 'button' }, 'Посилання лише для читання')
    read.onclick = () => { void act(read, error, async () => { await share(url(await client.invite(space))) }) }
    link(url(await client.inviteWriter(space)), 'Надіслати запрошення',
      hint('Людина відкриє посилання або наведе камеру, впише ім\'я й попросить доступ. Ви побачите прохання в чаті й натиснете «Дозволити». ' + (v.private ? 'Лише тоді вона прочитає чат, разом із попередніми повідомленнями.' : 'Читати чат вона зможе одразу.')),
      h('div', { className: 'row' }, !v.private && read, off))
  }
  const stop = client.subscribe(space, v => {
    if (!v.ready) return
    queueMicrotask(() => { stop() })
    make(v).catch((err: unknown) => { error.textContent = explain(err) })
  })
  onLeave(stop)
}

function messageRow (e: Entry, m: Message | undefined, first: boolean): HTMLElement {
  const mine = e.author === client.user
  const time = m !== undefined ? new Date(m.time * 1000).toLocaleTimeString('uk', { hour: '2-digit', minute: '2-digit' }) : ''
  const state = !mine ? '' : { queued: ' · у черзі', saved: ' · збережено', refused: ' · не діє: вам не дозволено писати' }[e.state]
  const who = h('div', { className: 'who' }, m !== undefined && m.name.trim() !== '' && `${printable(m.name)} `, h('small', {}, shortKey(e.author)))
  who.style.setProperty('--hue', String(parseInt(e.author.slice(0, 4), 16) % 360))
  const row = h('li', { className: `msg ${mine ? `mine ${e.state}` : ''} ${first ? 'first' : ''}` }, first && !mine && who,
    h('div', { className: 'text' }, m !== undefined ? printable(m.text, true) : 'Повідомлення невідомого формату'),
    h('span', { className: 'meta' }, time + state))
  row.dataset['state'] = e.state
  return row
}

function composer (space: string): HTMLElement {
  const text = h('textarea', { rows: 1, placeholder: 'Повідомлення' })
  text.setAttribute('aria-label', 'Повідомлення')
  text.value = drafts.get(space) ?? ''
  text.oninput = () => { drafts.set(space, text.value) }
  const send = async (): Promise<void> => {
    const m: Message = { name: settings.name, text: text.value.trim(), time: Math.floor(Date.now() / 1000) }
    const bad = problem(m)
    if (bad === 'long') toast('Повідомлення задовге: до 4 КБ.')
    if (bad !== '') return
    const typed = text.value
    text.value = ''
    drafts.delete(space)
    try {
      await client.append(space, encodeMessage(m))
      const log = root.querySelector('.log')
      if (log !== null) log.scrollTop = log.scrollHeight
    } catch (err) {
      // Набране не губимо.
      text.value = typed + text.value
      drafts.set(space, text.value)
      toast(explain(err))
    }
  }
  text.onkeydown = e => {
    // На телефоні Enter переносить рядок, на комп'ютері надсилає.
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && matchMedia('(pointer: fine)').matches) {
      e.preventDefault()
      void send()
    }
  }
  const button = iconButton('send', 'Надіслати', () => { text.focus(); void send() })
  const box = h('div', { className: 'compose' }, text, button)
  if (settings.name !== '') return box
  const name = h('input', { type: 'text', oninput: () => { settings.name = name.value } })
  return h('div', {}, h('label', { className: 'field ask' }, 'Як вас підписувати?', name), box)
}

const drafts = new Map<string, string>()

// --- Про чат ---

function showDetails (space: string): void {
  const body = h('section', {})
  const back = (): void => { showChat(space) }
  const title = h('input', { type: 'text', maxLength: 60, value: settings.title(space), oninput: () => { settings.setTitle(space, title.value) } })
  const manage = h('details', { hidden: true }, h('summary', {}, 'Додати вручну'))
  show(...page('Про чат', backButton('Назад', back),
    h('label', { className: 'field' }, 'Назва, яку бачите лише ви', title),
    h('div', { className: 'row' }, h('button', { className: 'button main', type: 'button', onclick: () => { showInvite(space, () => { showDetails(space) }) } }, 'Запросити людей')),
    body, manage))

  let shown = ''
  const stop = client.subscribe(space, v => {
    const now = JSON.stringify([v.hosts, v.members, v.behind, v.role, v.open, v.owner])
    if (now === shown) return
    shown = now
    const owner = v.owner === client.user
    const admin = isAdmin(v)
    const members = v.members.filter(m => m.key !== v.owner && m.role !== 'guest')
    const names = new Map(members.map(m => [m.key, printable(m.name)]))
    for (const e of v.entries) names.set(e.author, printable(decodeMessage(e.payload)?.name ?? '') || names.get(e.author) || '')
    const person = (key: string): Node[] => [document.createTextNode(names.get(key) || 'Без імені'), h('div', { className: 'hint' }, shortKey(key))]
    const error = errorLine()
    body.replaceChildren(h('h2', {}, 'Хто може прочитати'), h('p', {}, v.private
      ? 'Лише ті, кого впустили. Повідомлення зашифровані. Власники хостів бачать шифр, ключі учасників, час і розмір записів.'
      : v.open ? 'Кожен, хто має посилання, і власники хостів. Цей чат не зашифровано.'
        : 'Кожен, хто має посилання, і власники хостів. Цей чат не зашифровано, і ввімкнути шифрування в ньому не можна. Для особистого створіть новий чат: він буде зашифрований.'),
      h('h2', {}, 'Хости'),
      h('p', { className: 'hint' }, `Повідомлення збережено, коли його підтвердили щонайменше ${plural(v.receipts, 'хост', 'хости', 'хостів')}.`),
      h('ul', { className: 'list' }, ...v.hosts.map(host => h('li', { className: 'item' },
        h('div', {}, shortKey(host.id), h('div', { className: 'hint' },
          v.behind.includes(host.id) ? 'показує не все' : host.active ? 'зберігає' : 'запасний або не на зв\'язку')),
        owner && confirmed('Прибрати', 'Точно прибрати?', error, async () => { await client.dropHost(space, host.id) })))),
      h('h2', {}, 'Хто може писати'),
      v.open ? h('p', {}, 'Кожен, хто має посилання.') : h('ul', { className: 'list' },
        h('li', { className: 'item' }, h('div', {}, ...person(v.owner)), h('span', { className: 'hint' }, owner ? 'власник, це ви' : 'власник')),
        ...members.map(m => h('li', { className: 'item' },
          h('div', {}, ...person(m.key)), h('span', { className: 'hint' }, { admin: 'адмін', writer: 'пише', reader: 'читає', guest: '', '': '' }[m.role]),
          admin && (owner || m.role !== 'admin') && confirmed('Відкликати', 'Точно відкликати?', error, async () => { await client.setRole(space, m.key, '') })))),
      error)

    if (!admin || !manage.hidden) return
    manage.hidden = v.open && !owner
    const key = h('input', { type: 'text', autocomplete: 'off', placeholder: '64 символи' })
    const allowError = errorLine()
    const allow = h('button', { className: 'button', type: 'button' }, 'Дозволити писати')
    allow.onclick = () => {
      void act(allow, allowError, async () => {
        await client.setRole(space, key.value.trim(), 'writer')
        key.value = ''
        toast('Дозволено')
      })
    }
    if (!v.open) manage.append(h('label', { className: 'field' }, 'Ключ людини, якій дозволяєте писати', key), h('div', { className: 'row' }, allow), allowError)
    if (!owner) return
    const code = h('textarea', { rows: 3, placeholder: 'hfgrant1.…', spellcheck: false })
    const hostError = errorLine()
    const add = h('button', { className: 'button', type: 'button' }, 'Додати хост')
    add.onclick = () => {
      void act(add, hostError, async () => {
        await client.addHosts(space, code.value.split(/\s+/).filter(s => s !== ''))
        code.value = ''
        toast('Хост додано')
      })
    }
    manage.append(h('label', { className: 'field' }, 'Код згоди нового хоста', code), h('div', { className: 'row' }, add), hostError)
  })
  onLeave(stop)
}

// --- Запуск ---

const splash = (text: string, ...more: Node[]): void => { show(h('div', { className: 'splash' }, h('p', {}, text), ...more)) }

/** Посилання «Зробити свій сайт» у переглядачі. */
const PUBLISH = 'publish:'

/** Із чим відкрили сторінку. Потрібне, щоб нова збірка відкрила те саме. */
let opened = ''

/** Нова збірка (SITE-9c): якщо людина ще нічого не торкалася, вмикаємо її самі, інакше питаємо. */
async function keepFresh (): Promise<void> {
  if (isApp || !('serviceWorker' in navigator)) return
  let touched = false
  for (const kind of ['pointerdown', 'keydown']) addEventListener(kind, () => { touched = true }, { once: true, capture: true })
  // Перша збірка в цьому браузері нікого не замінює.
  let had = navigator.serviceWorker.controller !== null
  navigator.serviceWorker.addEventListener('controllerchange', () => {
    if (!had) { had = true; return }
    if (!touched) {
      if (opened !== '') history.replaceState(null, '', `#${opened}`)
      location.reload()
      return
    }
    document.querySelector('.update')?.remove()
    root.before(h('div', { className: 'notice update' }, 'Вийшла нова версія.',
      h('button', { className: 'button small', type: 'button', onclick: () => { location.reload() } }, 'Оновити')))
  })
  const registration = await navigator.serviceWorker.register('./sw.js')
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') registration.update().catch(() => {}) // без мережі працює стара
  })
}

async function openHash (): Promise<void> {
  const invite = location.hash.slice(1)
  opened = invite
  // У вбудованому браузері посилання лишаємо: з ним працює «Відкрити в Safari» з його меню.
  const noApp = new URLSearchParams(location.search).get('app') === 'none'
  if (!inApp) history.replaceState(null, '', location.pathname + (noApp ? '' : location.search))
  if (invite === '') { showHome(); return }
  if (noApp) toast('Застосунку Holdfast на цьому телефоні немає. Можна продовжити тут.')
  try {
    if (invite.startsWith(PUBLISH)) {
      // Людина прийшла з чужого сайту: звідти знаємо хости, які можуть дати місце.
      await client.meet(invite.slice(PUBLISH.length))
      showPublish(client, showHome)
      return
    }
    await join(invite)
  } catch (err) {
    showHome()
    toast(explain(err))
  }
}

async function main (): Promise<void> {
  if (!('locks' in navigator) || !('RTCPeerConnection' in window) || !('DecompressionStream' in window)) {
    splash('Цей браузер застарий для чату. Оновіть його або відкрийте сторінку в іншому.')
    return
  }
  client = await Holdfast.start({
    worker: pageWorker(WORKER),
    core: CORE,
    seeds: await seeds(),
    onWaiting: () => { splash('Чат відкрито в іншій вкладці. Закрийте її, і він продовжиться тут.') },
    onFailure: reason => {
      splash('Чат зупинився. Можливо, на пристрої закінчилося місце. Те, що вже збережено, не зникло.',
        h('p', { className: 'hint' }, reason),
        h('button', { className: 'button main', type: 'button', onclick: () => { location.reload() } }, 'Перезавантажити'))
    }
  })
  persistent = Holdfast.persist().catch(() => false)
  addEventListener('hashchange', () => { if (location.hash !== '') void openHash() })
  await openHash()
  await keepFresh()
}

main().catch((err: unknown) => { splash(explain(err)) })
