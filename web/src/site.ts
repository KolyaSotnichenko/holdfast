// Переглядач сайтів із мережі Holdfast (розділ 19 SPEC). Код сайту чужий, тому живе в
// окремій рамці без доступу до цієї сторінки.
import { Holdfast, HoldfastError, type SiteView, spaceOf } from 'holdfast-sdk'
import { hashOf, pageOf, parseHash, type Target } from './assets.ts'
import { h, iconButton, pageWorker, share } from './dom.ts'
import { isApp, publicUrl } from './native.ts'
import { keepSite } from './copies.ts'
import { readFrame, type ToFrame } from './site-protocol.ts'
import { copiesText } from './words.ts'

declare const FRAME_CODE: string
declare const WORKER: string
declare const CORE: string

const root = document.querySelector('#site') as HTMLElement
/** Стільки чекаємо, перш ніж казати про нестачу копій або мовчання хостів. */
const PATIENCE = 20_000

const toList = (): void => { location.href = './index.html' }
const splash = (text: string, ...more: Node[]): void => { root.replaceChildren(h('div', { className: 'splash' }, h('p', {}, text), ...more)) }
/** Чекати мовчки не можна: людина має знати, що сталося, і мати що натиснути (SITE-9b). */
const trouble = (text: string, ...more: Node[]): void => {
  splash(text, ...more, h('button', { className: 'button main', type: 'button', onclick: () => { location.reload() } }, 'Спробувати ще раз'),
    ...(isApp ? [h('button', { className: 'button', type: 'button', onclick: toList }, 'До списку чатів')] : []))
}

function explain (err: unknown): string {
  const { code, message } = err as HoldfastError
  if (code === 'bad_code') return 'Посилання пошкоджене. Скопіюйте його повністю.'
  if (code === 'no_browser_address') return 'Хости цього сайту не приймають браузери. Їхнім власникам треба оновити holdfastd.'
  return `Не вдалося відкрити сайт: ${message}`
}

function askLink (): void {
  const link = h('input', { type: 'text', placeholder: 'https://…#hfspace1.…', spellcheck: false })
  const error = h('p', { className: 'error' })
  const form = h('form', { className: 'form page' }, h('h1', {}, 'Сайти в мережі Holdfast'),
    h('p', {}, 'Такий сайт лежить не на одному сервері, а копіями на кількох комп\'ютерах. Коли один із них зникає, сайт працює далі.'),
    h('label', { className: 'field' }, 'Посилання на сайт', link), error,
    h('div', { className: 'row' }, h('button', { className: 'button main', type: 'submit' }, 'Відкрити')))
  form.onsubmit = e => {
    e.preventDefault()
    const { invite, target } = parseHash(link.value.trim().replace(/^[^#]*#/, ''))
    if (spaceOf(invite) === undefined) error.textContent = 'Це не схоже на посилання на сайт. Скопіюйте його повністю.'
    else { location.hash = hashOf(invite, target); location.reload() }
  }
  root.replaceChildren(form)
}

class Viewer {
  readonly #client: Holdfast
  readonly #space: string
  readonly #invite: string
  #target: Target
  readonly #status = h('span', { className: 'status' })
  readonly #renew = h('button', { className: 'button small renew', type: 'button', hidden: true }, 'Показати нову версію')
  readonly #stage = h('div', { className: 'stage' })
  readonly #bar: HTMLElement
  #frame: HTMLIFrameElement | undefined
  #files = new Map<string, Blob>()
  #version = ''
  #loading = ''
  #latest: SiteView | undefined
  readonly #opened = Date.now()
  #enough = Date.now()

  constructor (client: Holdfast, space: string, invite: string, target: Target) {
    this.#client = client
    this.#space = space
    this.#invite = invite
    this.#target = target
    this.#status.setAttribute('role', 'status')
    this.#renew.onclick = () => { void this.#load() }
    this.#bar = h('header', { className: 'sitebar' }, isApp && iconButton('back', 'До списку чатів', toList), h('span', { className: 'dot' }), h('b', {}, 'Мережа Holdfast'), this.#status,
      h('button', { className: 'button small', type: 'button', onclick: () => { void share(isApp ? publicUrl('site.html', location.hash.slice(1)) : location.href) } }, 'Поділитися'),
      h('a', { href: `./#publish:${invite}` }, 'Зробити свій'), this.#renew)
    addEventListener('message', ({ source, data }) => {
      if (source === null || source !== this.#frame?.contentWindow) return
      const m = readFrame(data)
      if (m === undefined) return
      if ('go' in m) this.go(m.go, true)
      else if ('title' in m) document.title = m.title === '' ? 'Сайт Holdfast' : `${m.title} · Holdfast`
      else for (const old of [...this.#stage.children]) if (old !== this.#frame) old.remove()
    })
    client.subscribeSite(space, view => { this.#draw(view) }, err => {
      if (this.#version === '') trouble(explain(err))
    })
    setInterval(() => { if (this.#latest !== undefined) this.#draw(this.#latest) }, 5_000)
  }

  go (target: Target, push: boolean): void {
    this.#target = target
    if (push) history.pushState(null, '', hashOf(this.#invite, target))
    if (this.#version !== '') this.#show()
  }

  #draw (v: SiteView): void {
    this.#latest = v
    const late = Date.now() - this.#opened > PATIENCE
    if (this.#version === '') {
      if (v.version !== '') void this.#load()
      else if (v.ready) splash('За цим посиланням сайту немає.')
      else if (v.received > 0) splash(`Завантажую сайт… ${(v.received / 1e6).toFixed(1)} МБ`)
      else if (late) trouble('Жоден комп\'ютер із копією сайту не відповідає. Щойно хтось із них з\'явиться, сайт відкриється сам.')
      else splash('Шукаю сайт у мережі…')
      return
    }
    if (v.copies >= v.want) this.#enough = Date.now()
    const short = Date.now() - this.#enough > PATIENCE
    this.#status.textContent = !v.online ? (late ? 'без мережі, показую збережену копію' : 'з\'єднуюся…')
      : v.copies >= v.want ? copiesText(v.copies) : short ? `копій ${v.copies} з ${v.want}` : 'на зв\'язку'
    this.#bar.dataset.state = !v.online ? 'offline' : short ? 'short' : 'good'
    this.#renew.hidden = v.version === this.#version
  }

  /** Бере з ядра всі файли останньої версії й показує сторінку. */
  async #load (): Promise<void> {
    const { version, files } = this.#latest!
    if (this.#loading === version) return
    this.#loading = version
    const blobs = await Promise.all(files.map(async f => {
      const data = await this.#client.siteFile(this.#space, version, f.path)
      return data === null ? undefined : [f.path, new Blob([data], { type: f.type })] as const
    })).catch(err => {
      // Інакше кнопка нової версії більше нічого б не робила.
      if (this.#loading === version) this.#loading = ''
      throw err
    })
    if (this.#loading !== version) return
    this.#loading = ''
    if (blobs.includes(undefined)) return // уже є новіша версія, про неї буде подія
    this.#files = new Map(blobs.filter(b => b !== undefined))
    if (this.#version === '') {
      root.replaceChildren(this.#bar, this.#stage)
      this.#keep().catch(() => {}) // копія лише додаткова
    }
    this.#version = version
    this.#show()
    this.#draw(this.#latest!)
  }

  async #keep (): Promise<void> {
    const html = await this.#files.get('index.html')?.text() ?? ''
    const title = new DOMParser().parseFromString(html, 'text/html').title.trim().slice(0, 60)
    await keepSite(this.#space, this.#invite, title === '' ? 'Сайт без назви' : title)
  }

  #show (): void {
    const page = pageOf(this.#target.path, p => this.#files.has(p))
    if (page === undefined || this.#files.get(page)!.type !== 'text/html') {
      document.title = 'Сайт Holdfast'
      this.#frame = undefined
      this.#stage.replaceChildren(h('div', { className: 'splash' }, h('p', {}, 'На цьому сайті немає такої сторінки.'),
        h('button', { className: 'button main', type: 'button', onclick: () => { this.go({ path: '', fragment: '' }, true) } }, 'На головну')))
      return
    }
    const frame = h('iframe', { title: 'Сайт', referrerPolicy: 'no-referrer' })
    frame.setAttribute('sandbox', 'allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox')
    frame.srcdoc = `<!doctype html><script>${FRAME_CODE}</script>`
    const { fragment } = this.#target
    frame.addEventListener('load', () => {
      const m: ToFrame = { files: this.#files, page, fragment }
      // Рамка не має власного origin, тож назвати його неможливо.
      frame.contentWindow?.postMessage(m, '*')
    }, { once: true })
    this.#frame = frame
    this.#stage.append(frame) // попередня сторінка лишається, доки нова не готова
  }
}

async function main (): Promise<void> {
  if (!isApp && 'serviceWorker' in navigator) navigator.serviceWorker.register('./sw.js').catch(() => {})
  const { invite, target } = parseHash(location.hash)
  if (invite === '') { askLink(); return }
  const space = spaceOf(invite)
  if (space === undefined) { splash(explain(new HoldfastError('', 'bad_code'))); return }
  if (!('locks' in navigator) || !('RTCPeerConnection' in window) || !('DecompressionStream' in window)) {
    splash('Цей браузер застарий. Оновіть його або відкрийте сайт в іншому.')
    return
  }
  const client = await Holdfast.start({
    worker: pageWorker(WORKER),
    core: CORE,
    // Кожен сайт має власне сховище, окреме й від чату.
    database: `holdfast-site-${space}`,
    busy: 'read',
    // Хостам сайту постійний ключ застосунку знати ні до чого (GUI-5).
    ...(isApp ? { seeds: 'temporary' as const } : {}),
    onFailure: reason => {
      trouble('Сайт зупинився. Можливо, на пристрої закінчилося місце.', h('p', { className: 'hint' }, reason))
    }
  })
  await client.join(invite)
  const viewer = new Viewer(client, space, invite, target)
  addEventListener('popstate', () => {
    const now = parseHash(location.hash)
    if (now.invite !== invite) location.reload()
    else viewer.go(now.target, false)
  })
}

const slow = setTimeout(() => { trouble('Сайт відкривається довше, ніж звичайно. Можливо, слабкий зв\'язок.') }, PATIENCE)
main().catch((err: unknown) => { trouble(explain(err)) }).finally(() => { clearTimeout(slow) })
