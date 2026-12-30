// Чат Holdfast у браузері. Застосунок лише показує простір, усе інше робить SDK.
import { type Entry, Holdfast, HoldfastError, type SpaceView } from 'holdfast-sdk'
import { copy, h, iconButton, share, toast } from './dom.ts'
import { decodeMessage, encodeMessage, fitName, type Message, printable, problem } from './message.ts'

const root = document.querySelector('#app') as HTMLElement
const PAGE = 200 // стільки останніх повідомлень показуємо одразу

let client: Holdfast
/** Firefox питає людину, тож відповідь може прийти пізно або ніколи. */
let persistent: Promise<boolean>
/** Прибирає поточний екран. */
let leave = (): void => {}

function show (...nodes: Node[]): void {
  leave()
  leave = () => {}
  root.replaceChildren(...nodes)
}

// --- Локальні налаштування: ім'я й назви чатів. Ключі та записи тримає SDK. ---

const settings = {
  get name (): string { return localStorage.getItem('name') ?? '' },
  set name (v: string) { localStorage.setItem('name', fitName(v)) },
  title (space: string): string { return localStorage.getItem(`title:${space}`) || `Чат ${space.slice(0, 6)}` },
  setTitle (space: string, v: string): void { localStorage.setItem(`title:${space}`, v.trim().slice(0, 60)) }
}

const shortKey = (key: string): string => key.slice(0, 8)

function plural (n: number, one: string, few: string, many: string): string {
  const rest = n % 100
  if (rest > 10 && rest < 20) return `${n} ${many}`
  return `${n} ${n % 10 === 1 ? one : n % 10 > 1 && n % 10 < 5 ? few : many}`
}

const copiesText = (n: number): string => plural(n, 'копія', 'копії', 'копій')

function explain (err: unknown): string {
  const { code, message } = err as HoldfastError
  switch (code) {
    case 'bad_code': return 'Це не схоже на код або посилання Holdfast. Скопіюйте його повністю.'
    case 'no_browser_address': return 'Хост не приймає браузери. Його власникові треба оновити holdfastd.'
    case 'forbidden': return 'У вас немає на це права.'
    case 'rejected': return 'Правила цього чату не приймають таке повідомлення.'
    case 'too_large': return 'Завелике повідомлення.'
    case 'few_hosts': return 'Хостів менше, ніж треба копій. Спершу додайте інший хост.'
    case 'foreign_grant': return 'Цей код згоди видано для іншого чату або іншої людини.'
    case 'stopped': return 'Чат зупинився. Перезавантажте сторінку.'
  }
  return `Не вдалося: ${message}`
}

/** Виконує дію кнопки й показує помилку в error. */
async function act (button: HTMLButtonElement, error: HTMLElement, f: () => Promise<void>): Promise<void> {
  button.disabled = true
  error.textContent = ''
  try {
    await f()
  } catch (err) {
    error.textContent = explain(err)
  } finally {
    button.disabled = false
  }
}

function errorLine (): HTMLElement {
  const el = h('p', { className: 'error' })
  el.setAttribute('role', 'alert')
  return el
}

const page = (title: string, back: (() => void) | undefined, ...sections: Node[]): Node[] => [
  h('header', { className: 'bar' }, back !== undefined && iconButton('back', 'Назад', back),
    h('div', { className: 'title' }, h('h1', {}, title)),
    back === undefined && iconButton('gear', 'Налаштування', showSettings)),
  h('div', { className: 'page' }, ...sections)
]

function storageNotice (): HTMLElement {
  const el = h('p', { className: 'notice', hidden: true },
    'Браузер не обіцяє зберігати дані цього сайту. Якщо довго його не відкривати, він може стерти ваш ключ і повідомлення з черги. Додайте сторінку на головний екран або в закладки.')
  void persistent.then(yes => { el.hidden = yes })
  return el
}

// --- Список чатів ---

function showHome (): void {
  const list = h('ul', { className: 'list' })
  const link = h('input', { type: 'text', autocomplete: 'off', placeholder: 'hfspace1.…' })
  const error = errorLine()
  const open = h('button', { className: 'button main', type: 'submit' }, 'Відкрити')
  const form = h('form', { className: 'form', onsubmit: e => { e.preventDefault(); void act(open, error, async () => { await join(link.value) }) } },
    h('label', { className: 'field' }, 'Посилання на чат', link), h('div', { className: 'row' }, open), error)
  show(...page('Чати', undefined,
    storageNotice(),
    client.spaces.length === 0
      ? h('p', {}, 'Тут ще порожньо. Відкрийте чат за посиланням, яке вам надіслали, або створіть свій.')
      : list,
    h('section', {}, h('h2', {}, 'Відкрити чат'), form),
    h('section', {}, h('h2', {}, 'Створити чат'),
      h('p', { className: 'hint' }, 'Знадобиться код згоди від кожного хоста, який зберігатиме повідомлення.'),
      h('div', { className: 'row' }, h('button', { className: 'button', type: 'button', onclick: showCreate }, 'Створити чат')))))
  const stops = client.spaces.map(space => {
    const preview = h('span', {}, 'Шукаю хости…')
    list.append(h('li', {}, h('button', { className: 'chat', type: 'button', onclick: () => { showChat(space) } },
      h('b', {}, settings.title(space)), preview)))
    return client.subscribe(space, view => {
      const last = view.entries.findLast(e => e.state !== 'refused')
      const m = last !== undefined ? decodeMessage(last.payload) : undefined
      preview.textContent = m !== undefined
        ? `${last!.author === client.user ? 'Ви' : printable(m.name) || shortKey(last!.author)}: ${printable(m.text)}`
        : view.ready ? 'Повідомлень ще немає' : 'Шукаю хости…'
    })
  })
  leave = () => { for (const stop of stops) stop() }
}

async function join (text: string): Promise<void> {
  // Приймаємо і саме посилання, і адресу сторінки з ним після #.
  showChat(await client.join(text.trim().split('#').at(-1)!))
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
      if (hosts.length === 0) { error.textContent = 'Вставте хоча б один код згоди.'; return }
      const space = await client.create({ hosts, open: open.checked })
      if (title.value.trim() !== '') settings.setTitle(space, title.value)
      showChat(space)
    })
  }
  show(...page('Новий чат', showHome,
    h('label', { className: 'field' }, 'Назва, яку бачите лише ви', title),
    h('section', {}, h('label', { className: 'field' }, 'Коди згоди хостів', codes),
      h('p', { className: 'hint' }, 'По одному в рядку. Код дає власник хоста, на якому працює holdfastd. З трьома хостами чат переживе падіння одного, а з четвертим ще й сам відновить третю копію.')),
    h('section', {}, h('label', { className: 'check' }, open, 'Писати може кожен, хто має посилання'),
      h('p', { className: 'hint' }, 'Інакше ви дозволяєте писати кожному окремо. Читати зможе кожен, хто має посилання. Повідомлення не зашифровані від власників хостів.')),
    error, h('div', { className: 'row' }, go)))
}

function showSettings (): void {
  const name = h('input', { type: 'text', value: settings.name, oninput: () => { settings.name = name.value } })
  show(...page('Налаштування', showHome,
    storageNotice(),
    h('section', {}, h('label', { className: 'field' }, 'Ваше ім\'я', name),
      h('p', { className: 'hint' }, 'Його побачать інші поруч із вашими повідомленнями. Ім\'я може вписати хто завгодно, тому поруч завжди видно початок ключа.')),
    keySection()))
}

const keySection = (): HTMLElement => h('section', {}, h('h2', {}, 'Ваш ключ'),
  h('p', { className: 'key' }, client.user),
  h('p', { className: 'hint' }, 'Надішліть його власникові чату, щоб він дозволив вам писати. Секретна частина ключа лежить лише в цьому браузері, копії немає.'),
  h('div', { className: 'row' }, h('button', { className: 'button small', type: 'button', onclick: () => { void copy(client.user) } }, 'Скопіювати ключ')))

// --- Чат ---

/** Стільки чекаємо, перш ніж казати про нестачу копій: щойно відкритий чат ще їх рахує. */
const PATIENCE = 20_000

function warnings (v: SpaceView, short: boolean): string[] {
  const list: string[] = []
  if (!v.ready) return list
  if (v.hosts.length === 0) list.push('Жоден хост не зберігає цей чат.')
  else if (v.online && short) {
    list.push(`Повних копій зараз ${v.copies} з ${v.want}. Якщо хост не повернеться, його замінить запасний. Коли запасного немає, власник чату може додати хост.`)
  }
  if (v.behind.length > 0) {
    list.push(`Хост ${v.behind.map(shortKey).join(', ')} понад хвилину показує не всі повідомлення. Він щось приховує або відстав.`)
  }
  if (v.refused === 'QUOTA') list.push('На хості закінчилося місце для цього чату.')
  else if (v.refused === 'INVALID') list.push('Хост не прийняв ваше повідомлення.')
  return list
}

function statusText (v: SpaceView, short: boolean): string {
  const queued = v.entries.filter(e => e.state === 'queued').length
  const waiting = queued > 0 ? `, у черзі ${queued}` : ''
  if (!v.online) return (v.ready ? 'Немає зв\'язку з хостами' : 'Шукаю хости…') + waiting
  if (!v.ready) return 'Завантажую повідомлення…'
  const copies = v.copies >= v.want || short ? `, ${copiesText(v.copies)}` : ''
  return `На зв'язку${copies}${waiting}`
}

function showChat (space: string): void {
  const status = h('div', { className: 'status' }, 'Відкриваю…')
  status.setAttribute('role', 'status')
  const notices = h('div', {})
  const items = h('ol', {})
  const log = h('div', { className: 'log', tabIndex: 0 }, items)
  const foot = h('div', {})
  show(h('header', { className: 'bar' }, iconButton('back', 'До списку чатів', showHome),
    h('div', { className: 'title' }, h('h1', {}, settings.title(space)), status),
    iconButton('info', 'Про чат', () => { showDetails(space) })), notices, log, foot)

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

  function drawLog (v: SpaceView): void {
    const nodes: Node[] = v.entries.length > limit ? [h('li', { className: 'day' }, older)] : []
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
    const next = !v.ready ? 'wait' : v.canWrite ? 'write' : 'read'
    if (next === mode) return
    mode = next
    if (next === 'write') foot.replaceChildren(composer(space))
    else if (next === 'read') {
      foot.replaceChildren(h('div', { className: 'locked' }, 'Ви можете лише читати. Щоб писати, надішліть власникові чату свій ключ.',
        h('div', { className: 'row' }, h('button', { className: 'button small', type: 'button', onclick: () => { void copy(client.user) } }, 'Скопіювати мій ключ'))))
    } else foot.replaceChildren()
  }

  let shortSince = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  const draw = (v: SpaceView): void => {
    latest = v
    if (!v.ready || !v.online || v.copies >= v.want) shortSince = 0
    else if (shortSince === 0) {
      shortSince = Date.now()
      clearTimeout(timer)
      timer = setTimeout(() => { draw(latest) }, PATIENCE)
    }
    const short = shortSince !== 0 && Date.now() - shortSince >= PATIENCE
    const bottom = log.scrollHeight - log.scrollTop - log.clientHeight < 80
    status.textContent = statusText(v, short)
    const texts = warnings(v, short)
    if (texts.join('\n') !== [...notices.children].map(n => n.textContent).join('\n')) {
      notices.replaceChildren(...texts.map(t => h('p', { className: 'notice' }, t)))
    }
    drawFoot(v)
    drawLog(v)
    if (bottom) log.scrollTop = log.scrollHeight
  }
  const stop = client.subscribe(space, draw)
  leave = () => { stop(); clearTimeout(timer) }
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
  const invite = h('button', { className: 'button main', type: 'button' }, 'Поділитися посиланням')
  const inviteError = errorLine()
  invite.onclick = () => {
    void act(invite, inviteError, async () => {
      await share(`${location.origin}${location.pathname}#${await client.invite(space)}`)
    })
  }
  const manage = h('section', {})
  show(...page('Про чат', back,
    h('label', { className: 'field' }, 'Назва, яку бачите лише ви', title),
    h('section', {}, h('div', { className: 'row' }, invite), inviteError,
      h('p', { className: 'hint' }, 'Хто має посилання, зможе читати чат.')),
    body, manage, keySection()))

  let shown = ''
  const stop = client.subscribe(space, v => {
    const now = JSON.stringify([v.hosts, v.members, v.behind, v.role, v.open, v.owner])
    if (now === shown) return
    shown = now
    const owner = v.owner === client.user
    const admin = owner || v.role === 'admin'
    const names = new Map(v.entries.map(e => [e.author, printable(decodeMessage(e.payload)?.name ?? '')]))
    const person = (key: string): Node[] => [document.createTextNode(names.get(key) || 'Без імені'), h('div', { className: 'hint' }, shortKey(key))]
    const error = errorLine()
    const confirmed = (label: string, question: string, f: () => Promise<void>): HTMLElement => {
      const b = h('button', { className: 'button small bad', type: 'button' }, label)
      b.onclick = () => {
        // Другий дотик підтверджує.
        if (b.textContent === label) { b.textContent = question; setTimeout(() => { b.textContent = label }, 4000); return }
        void act(b, error, f)
      }
      return b
    }
    body.replaceChildren(h('h2', {}, 'Хости'),
      h('p', { className: 'hint' }, `Повідомлення збережено, коли його підтвердили щонайменше ${plural(v.receipts, 'хост', 'хости', 'хостів')}.`),
      h('ul', { className: 'list' }, ...v.hosts.map(host => h('li', { className: 'item' },
        h('div', {}, shortKey(host.id), h('div', { className: 'hint' },
          v.behind.includes(host.id) ? 'показує не все' : host.active ? 'зберігає' : 'запасний або не на зв\'язку')),
        owner && confirmed('Прибрати', 'Точно прибрати?', async () => { await client.dropHost(space, host.id) })))),
      h('h2', {}, 'Хто може писати'),
      v.open ? h('p', {}, 'Кожен, хто має посилання.') : h('ul', { className: 'list' },
        h('li', { className: 'item' }, h('div', {}, ...person(v.owner)), h('span', { className: 'hint' }, owner ? 'власник, це ви' : 'власник')),
        ...v.members.filter(m => m.key !== v.owner).map(m => h('li', { className: 'item' },
          h('div', {}, ...person(m.key)), h('span', { className: 'hint' }, { admin: 'адмін', writer: 'пише', reader: 'читає', '': '' }[m.role]),
          admin && (owner || m.role !== 'admin') && confirmed('Відкликати', 'Точно відкликати?', async () => { await client.setRole(space, m.key, '') })))),
      error)

    if (!admin || manage.childNodes.length > 0) return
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
  leave = stop
}

// --- Запуск ---

const splash = (text: string, ...more: Node[]): void => { show(h('div', { className: 'splash' }, h('p', {}, text), ...more)) }

async function openHash (): Promise<void> {
  const invite = location.hash.slice(1)
  history.replaceState(null, '', location.pathname + location.search)
  if (invite === '') { showHome(); return }
  try {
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
    worker: new Worker('./worker.js'),
    core: './core.wasm.gz',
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
  if ('serviceWorker' in navigator) await navigator.serviceWorker.register('./sw.js')
}

main().catch((err: unknown) => { splash(explain(err)) })
