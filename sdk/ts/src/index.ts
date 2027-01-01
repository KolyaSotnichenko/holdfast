// Клієнт Holdfast для браузера (розділ 11 SPEC). Ключі, кеш і чергу тримає сам, а все,
// що приходить від хостів, перевіряє.

import { HoldfastError } from './core.ts'
import { decode as decodeCbor } from './cbor.ts'
import { toHex } from './hex.ts'
import { addrBytes, type Book, isBrowserAddress, Network } from './network.ts'
import type { FromWorker, OpenResult, ToWorker } from './protocol.ts'

export { HoldfastError } from './core.ts'
export { type Cbor, decode as decodeCbor, encode as encodeCbor } from './cbor.ts'

export interface Options {
  /** Воркер із коду holdfast-sdk/worker. */
  worker: Worker
  /** Адреса core.wasm.gz. */
  core: string
  /** Назва бази IndexedDB. */
  database?: string
  /** Що робити, коли сховище зайняла інша вкладка: чекати (типово) або лише читати (SITE-9). */
  busy?: 'wait' | 'read'
  /**
   * Ключі, які береже хтось інший, наприклад сховище ОС: по 32 байти. temporary: нові щоразу. В обох
   * випадках у базу вони не потрапляють. Без цього SDK створює ключі й тримає їх у базі.
   */
  seeds?: { user: Uint8Array, node: Uint8Array } | 'temporary' | undefined
  /** Сховище зайняла інша вкладка. start завершиться, коли її закриють. */
  onWaiting?: () => void
  /** Працювати далі не можна: диск не пише або ядро зупинилося. Допоможе перезапуск сторінки. */
  onFailure?: (reason: string) => void
}

export type Role = 'admin' | 'writer' | 'reader' | 'guest' | ''

export interface Entry {
  id: string
  author: string
  payload: Uint8Array
  /** queued: ще немає W квитанцій. refused: простір цей запис не враховує (ACL-8). */
  state: 'queued' | 'saved' | 'refused'
}

export interface SpaceView {
  /** Початкова синхронізація завершилася. */
  ready: boolean
  owner: string
  role: Role
  canWrite: boolean
  open: boolean
  /** Записи зашифровано. */
  private: boolean
  /** Ключ уже є. У зашифрованому просторі його передає власник або адмін. */
  hasKey: boolean
  /** Скільки записів поки не вдається розшифрувати. */
  locked: number
  receipts: number
  rules: boolean
  hosts: Array<{ id: string, active: boolean }>
  /** Хости, які щось приховують або відстали (LC-3). */
  behind: string[]
  degraded: boolean
  copies: number
  want: number
  online: boolean
  /** Код останньої відмови хоста: QUOTA, INVALID, NO_ACCESS (хост не віддає простору). */
  refused: string
  /** Роль guest мають ключі запрошень. name людина назвала сама, коли просила доступ. */
  members: Array<{ key: string, role: Role, name: string }>
  /**
   * Чи може людина просити доступ за запрошенням (ACL-11). wait: запрошення ще не дійшло до
   * хостів. off: його вимкнули.
   */
  asking: '' | 'wait' | 'can' | 'sent' | 'declined' | 'off'
  /** Прохання, які чекають на відповідь. Порожньо, якщо відповідати не вам. */
  requests: Array<{ key: string, name: string }>
  entries: Entry[]
}

export interface SiteFile { path: string, type: string, size: number }

/** Сайт у просторі (розділ 19 SPEC). */
export interface SiteView {
  /** Початкова синхронізація завершилася. */
  ready: boolean
  /** Скільки байтів уже отримано. */
  received: number
  /** Поточна версія. Порожня, якщо сайту в просторі немає. */
  version: string
  files: SiteFile[]
  hosts: string[]
  copies: number
  want: number
  online: boolean
  /** Скільки власних операцій ще не збережено на хостах. */
  unsaved: number
  /** Код останньої відмови хоста, наприклад QUOTA. */
  refused: string
}

/** Файл, який публікують. */
export interface SiteSource { path: string, type: string, data: Uint8Array }

export interface CreateOptions {
  /** Коди згоди хостів. Без них SDK сам просить місце у знайомих хостів (HOST-7). */
  hosts?: string[]
  /** Коди згоди, які додати до отриманих від знайомих хостів. Самих лише їх не досить. */
  extra?: string[]
  /** Скільки копій тримати (R). */
  copies?: number
  /** Після скількох квитанцій запис збережено (W). Типово 2, а якщо копій менше трьох, то 1 (D-52). */
  receipts?: number
  /**
   * Шифрувати записи: хости бачитимуть лише шифр, а читатимуть ті, кому власник дав роль
   * (розділ 13 SPEC). Типово так, якщо немає open і rules: ключа відкритого простору немає
   * від кого отримати, а правила бачили б лише шифр.
   */
  private?: boolean
  /** Писати може кожен, хто має посилання. */
  open?: boolean
  /** Модуль правил (розділ 7 SPEC). */
  rules?: Uint8Array
}

type RawView = Omit<SpaceView, 'entries'> & {
  unsaved: string[]
  records: Array<{ id: string, author?: string, payload?: string, effective: boolean }>
}

const MAX_OFFERS = 5 // хостів у новому просторі: 3 копії й запас
const COPIES = 3
const OFFER_TIMEOUT = 12_000
const OFFER_REST = 1_500 // стільки чекаємо решту після першої згоди

/** Як часто оновлювати стан хостів, про який ядро не повідомляє. */
const REFRESH = 2_000

export class Holdfast {
  /** Публічний ключ користувача. */
  user = ''
  /** Простори, відкриті на цьому пристрої. */
  spaces: string[] = []

  readonly #worker: Worker
  readonly #options: Options
  readonly #calls = new Map<number, { resolve: (v: any) => void, reject: (e: Error) => void }>()
  readonly #watched = new Map<string, Watched>()
  readonly #sites = new Map<string, WatchedSite>()
  readonly #offers = new Set<(host: string, code: string) => void>()
  #next = 1
  #network?: Network

  private constructor (options: Options) {
    this.#options = options
    this.#worker = options.worker
    this.#worker.onmessage = ({ data }: MessageEvent<FromWorker>) => { this.#handle(data) }
    this.#worker.onerror = e => { this.#fail(e.message || 'the worker did not start') }
  }

  static async start (options: Options): Promise<Holdfast> {
    const h = new Holdfast(options)
    const { nodeSeed, book } = await h.#call<OpenResult>('open', options.database ?? 'holdfast', options.busy ?? 'wait', options.seeds)
    h.#network = await Network.start({
      seed: nodeSeed,
      book,
      onMessage: (from, protocol, raw) => { h.#post({ from, protocol, raw }, [raw.buffer as ArrayBuffer]) },
      onConnect: id => { h.#call('reconnected', id).catch(() => {}) },
      onBook: (next: Book) => { h.#call('saveBook', next).catch((err: Error) => { h.#fail(err.message) }) }
    })
    const { user, spaces } = await h.#call<{ user: string, spaces: string[] }>('start', options.core)
    h.user = user
    h.spaces = spaces
    // Телефон присипляє сторінку. Коли вона прокинулася, не чекаємо наступної спроби.
    const wake = (): void => { if (document.visibilityState === 'visible') h.resume() }
    document.addEventListener('visibilitychange', wake)
    addEventListener('online', wake)
    // Подія приходить і тоді, коли змінилася лише оцінка швидкості, тому порівнюємо вид мережі.
    const net = (navigator as { connection?: EventTarget & { type?: string } }).connection
    let type = net?.type
    net?.addEventListener('change', () => {
      if (net.type === type) return
      type = net.type
      wake()
    })
    setInterval(() => {
      if (document.visibilityState === 'visible') for (const id of [...h.#watched.keys(), ...h.#sites.keys()]) h.#refresh(id)
    }, REFRESH)
    return h
  }

  /** Просить браузер не стирати ключі й чергу. false означає, що він може це зробити (LC-7). */
  static async persist (): Promise<boolean> {
    return await navigator.storage?.persist?.() ?? false
  }

  resume (): void {
    this.#network?.resume().then(async () => { await this.#call('resume') }).catch(() => {})
  }

  /**
   * Просить у знайомих хостів місце для цього користувача (HOST-7, HOST-7f). Повертає коди згоди:
   * near від хостів, з якими є з'єднання, і far від тих, хто відповів через інший хост.
   * Кидає no_hosts, якщо жодного хоста ще не знає, і no_space, якщо ніхто не дав.
   */
  async offers (except: string[] = []): Promise<{ near: string[], far: string[] }> {
    const answers = new Map<string, string>()
    let asked: string[] | undefined
    const given = (): Array<[string, string]> => [...answers].filter(([, code]) => code !== '')
    await new Promise<void>((resolve, reject) => {
      let timer = setTimeout(() => { done() }, OFFER_TIMEOUT)
      const done = (): void => { clearTimeout(timer); this.#offers.delete(take); resolve() }
      const check = (): void => { if (asked?.every(h => answers.has(h)) === true || given().length === MAX_OFFERS) done() }
      const take = (host: string, code: string): void => {
        // Згода через посередника може випередити пряму відповідь, а відмова її не скасовує.
        const first = code !== '' && given().length === 0
        if (!answers.get(host)) answers.set(host, code)
        if (first) {
          clearTimeout(timer)
          timer = setTimeout(done, OFFER_REST)
        }
        check()
      }
      this.#offers.add(take)
      this.#call<string[]>('askSpace', this.#network!.known(), except).then(list => { asked = list; check() })
        .catch((err: Error) => { done(); reject(err) })
    })
    if (asked?.length === 0) throw new HoldfastError('no known hosts', 'no_hosts')
    if (given().length === 0) throw new HoldfastError('no host gives space', 'no_space')
    const connected = this.#network!.connected()
    const codes = (near: boolean): string[] => given().filter(([host]) => connected.includes(host) === near).map(([, code]) => code)
    return { near: codes(true), far: codes(false) }
  }

  /** Місце в знайомих хостів разом із тим, яке застосунок уже має. direct: скільки з них досяжні напряму. */
  async #ask (extra: string[]): Promise<{ hosts: string[], direct: number }> {
    const { hosts } = await this.#call<{ hosts: string[] }>('readCodes', extra)
    const { near, far } = await this.offers(hosts)
    const direct = [...extra, ...near]
    // Самі лише недосяжні хости простору не отримають: віддати його їм нема через кого.
    if (direct.length === 0) throw new HoldfastError('no reachable host gives space', 'no_space')
    return { hosts: [...direct, ...far.slice(0, Math.max(0, COPIES - direct.length))], direct: direct.length } // HOST-7g
  }

  /** Створює простір і повертає його id. */
  async create (o: CreateOptions = {}): Promise<string> {
    const own = o.hosts ?? o.extra ?? []
    if (own.length > 0) await this.#learn(own)
    const { hosts, direct } = o.hosts !== undefined ? { hosts: o.hosts, direct: o.hosts.length } : await this.#ask(o.extra ?? [])
    const copies = o.copies ?? Math.min(COPIES, hosts.length)
    const space = await this.#call<string>('create', {
      copies,
      receipts: o.receipts ?? (copies < COPIES || direct < 2 ? 1 : 2),
      open: o.open ?? false,
      private: o.private ?? !(o.open === true || o.rules !== undefined),
      module: o.rules ?? new Uint8Array(),
      hosts
    })
    this.spaces = await this.#call('spaces')
    return space
  }

  /** Відкриває простір за посиланням і повертає його id. */
  async join (invite: string): Promise<string> {
    const space = await this.#call<string>('join', invite, await this.meet(invite))
    this.spaces = await this.#call('spaces')
    return space
  }

  /** Запам'ятовує хости з посилання, не відкриваючи самого простору. */
  async meet (invite: string): Promise<string[]> {
    const { addrs } = await this.#call<{ addrs: Array<string | Uint8Array> }>('parseInvite', invite)
    return this.#usable(this.#addAddrs(addrs))
  }

  /** Посилання на простір з адресами його хостів. */
  async invite (space: string): Promise<string> {
    return await this.#call('invite', space, await this.#hostAddrs(space))
  }

  /**
   * Доведення доступу для іншого вузла цієї ж людини: за ним хости віддадуть йому приватний
   * простір (PRIV-5a). nodeSeed це ключ того вузла. Ключа людини вузол не отримує.
   */
  async access (space: string, nodeSeed: Uint8Array): Promise<{ key: string, sig: string }> {
    return await this.#call('access', space, nodeSeed)
  }

  /**
   * Запрошення: хто його має, може просити доступ, а власник бачить прохання в requests
   * (ACL-9). Незашифрований простір він може ще й читати. Доступне власникові й адмінам.
   */
  async inviteWriter (space: string): Promise<string> {
    const addrs = (await this.#hostAddrs(space)).map(own => own.filter(isBrowserAddress).map(a => [a, addrBytes(a)]))
    return await this.#call('inviteWriter', space, addrs.filter(own => own.length > 0))
  }

  /** Вимикає всі запрошення до простору. Наступне посилання матиме новий ключ. */
  async closeInvites (space: string): Promise<void> {
    const { members } = await this.#watch(space).view()
    for (const m of members) if (m.role === 'guest') await this.setRole(space, m.key, '')
  }

  /** Просить доступ за запрошенням, з яким відкрили простір (ACL-10). name до 64 байтів. */
  async ask (space: string, name: string): Promise<void> {
    await this.#call('ask', space, name)
  }

  /**
   * Публікує нову версію сайту в просторі (розділ 19 SPEC). Завершується, коли вона лежить на
   * пристрої, а скільки ще не дійшло до хостів, каже SiteView.unsaved. false: змін немає.
   */
  async publishSite (space: string, files: SiteSource[]): Promise<boolean> {
    return await this.#call('publish', space, files)
  }

  /** Адреси хостів простору. Записів сайту, а їх бувають мегабайти, заради цього не читає. */
  async #hostAddrs (space: string): Promise<string[][]> {
    const site = this.#sites.get(space)
    let hosts: string[]
    if (site !== undefined) hosts = (await site.view()).hosts
    else {
      const all = (await this.#watch(space).view()).hosts
      const active = all.filter(h => h.active)
      hosts = (active.length > 0 ? active : all).map(h => h.id)
    }
    return hosts.map(h => this.#network!.addrsOf(h)).filter(a => a.length > 0)
  }

  /** Записує дані. Завершується, коли запис лежить на пристрої, навіть без мережі. */
  async append (space: string, payload: Uint8Array): Promise<string> {
    return await this.#call('append', space, payload)
  }

  /** Дає роль. Порожня роль відкликає доступ. */
  async setRole (space: string, key: string, role: Role): Promise<void> {
    await this.#call('setRole', space, key, role)
  }

  async addHosts (space: string, codes: string[]): Promise<void> {
    await this.#learn(codes)
    await this.#call('addHosts', space, codes)
  }

  async dropHost (space: string, host: string): Promise<void> {
    await this.#call('dropHost', space, host)
  }

  /** Викликає f зараз і після кожної зміни простору. Повертає функцію, яка це припиняє. */
  subscribe (space: string, f: (view: SpaceView) => void): () => void {
    const w = this.#watch(space)
    w.listeners.add(f)
    if (w.last !== undefined) f(w.last)
    this.#refresh(space)
    return () => { w.listeners.delete(f) }
  }

  /** Викликає f після кожної зміни сайту в просторі, а onError, коли ядро не змогло відповісти. */
  subscribeSite (space: string, f: (view: SiteView) => void, onError: (err: Error) => void = () => {}): () => void {
    let w = this.#sites.get(space)
    if (w === undefined) {
      w = new WatchedSite(async () => await this.#call('site', space), () => this.#network!.connected())
      this.#sites.set(space, w)
    }
    w.listeners.add(f)
    w.failures.add(onError)
    if (w.last !== undefined) f(w.last)
    this.#refresh(space)
    return () => { w.listeners.delete(f); w.failures.delete(onError) }
  }

  /** Повертає вміст файлу або null, якщо версія вже інша. */
  async siteFile (space: string, version: string, path: string): Promise<Uint8Array<ArrayBuffer> | null> {
    return await this.#call('siteFile', space, version, path)
  }

  /** Читає адреси з кодів згоди. */
  async #learn (codes: string[]): Promise<void> {
    const { addrs, hosts } = await this.#call<{ addrs: string[], hosts: string[] }>('readCodes', codes)
    this.#addAddrs(addrs)
    this.#usable(hosts)
  }

  #addAddrs (addrs: Array<string | Uint8Array>): string[] {
    try {
      return this.#network!.addAddrs(addrs)
    } catch (err) {
      throw new HoldfastError((err as Error).message, 'bad_code')
    }
  }

  /** До кожного з хостів браузер має знати дорогу. */
  #usable (nodes: string[]): string[] {
    if (nodes.length === 0 || !nodes.every(n => this.#network!.addrsOf(n).some(isBrowserAddress))) {
      throw new HoldfastError('a host has no address for browsers', 'no_browser_address')
    }
    return nodes
  }

  #watch (space: string): Watched {
    let w = this.#watched.get(space)
    if (w === undefined) {
      w = new Watched(async () => await this.#call('view', space), () => this.#network!.connected())
      this.#watched.set(space, w)
    }
    return w
  }

  #refresh (space: string): void {
    for (const w of [this.#watched.get(space), this.#sites.get(space)]) {
      w?.refresh().catch((err: HoldfastError) => {
        // Після зупинки ядра відповіді не буде, про це каже onFailure.
        if (err.code !== 'stopped') for (const f of w.failures) f(err)
      })
    }
  }

  #handle (m: FromWorker): void {
    if ('result' in m) {
      const call = this.#calls.get(m.result)
      this.#calls.delete(m.result)
      if ('error' in m) call?.reject(new HoldfastError(m.error, m.code))
      else call?.resolve(m.value)
    } else if ('send' in m) this.#network?.send(m.send, m.protocol, m.raw)
    else if ('waiting' in m) this.#options.onWaiting?.()
    else if ('crashed' in m) this.#fail(m.crashed)
    else if (m.event === 'disk') this.#fail(m.reason)
    else if (m.event === 'offer') for (const take of [...this.#offers]) take(m.node, m.reason)
    else this.#refresh(m.space)
  }

  #fail (reason: string): void {
    for (const { reject } of this.#calls.values()) reject(new HoldfastError(reason, 'stopped'))
    this.#calls.clear()
    this.#options.onFailure?.(reason)
  }

  #post (m: ToWorker, transfer: Transferable[] = []): void {
    this.#worker.postMessage(m, transfer)
  }

  async #call<T = void> (method: string, ...args: unknown[]): Promise<T> {
    const id = this.#next++
    return await new Promise<T>((resolve, reject) => {
      this.#calls.set(id, { resolve, reject })
      this.#post({ call: id, method, args })
    })
  }
}

/** Останній відомий стан чогось у просторі. */
abstract class Watch<View> {
  readonly listeners = new Set<(view: View) => void>()
  readonly failures = new Set<(err: Error) => void>()
  last: View | undefined
  readonly #load: () => Promise<string>
  readonly #connected: () => string[]
  #seen = ''
  #running: Promise<void> | undefined
  #again = false

  constructor (load: () => Promise<string>, connected: () => string[]) {
    this.#load = load
    this.#connected = connected
  }

  protected abstract parse (raw: string, connected: string[]): View

  async view (): Promise<View> {
    await this.refresh()
    return this.last!
  }

  /** Одночасно йде одне оновлення: події під час нього дають ще одне. */
  async refresh (): Promise<void> {
    if (this.#running !== undefined) {
      this.#again = true
      await this.#running
      return
    }
    this.#running = (async () => {
      do {
        this.#again = false
        this.#take(await this.#load())
      } while (this.#again)
    })()
    try {
      await this.#running
    } finally {
      this.#running = undefined
    }
  }

  #take (raw: string): void {
    const connected = this.#connected()
    const seen = `${connected.join()} ${raw}`
    if (seen === this.#seen) return
    this.#seen = seen
    this.last = this.parse(raw, connected)
    for (const f of this.listeners) f(this.last)
  }
}

/** Вміст запису ядро передає один раз, далі лише його id. */
class Watched extends Watch<SpaceView> {
  readonly #known = new Map<string, { author: string, payload: Uint8Array }>()

  protected parse (raw: string, connected: string[]): SpaceView {
    const { unsaved, records, ...rest } = JSON.parse(raw) as RawView
    const queued = new Set(unsaved)
    const entries = records.map((r): Entry => {
      if (r.author !== undefined) this.#known.set(r.id, { author: r.author, payload: fromBase64(r.payload ?? '') })
      return { id: r.id, ...this.#known.get(r.id)!, state: !r.effective ? 'refused' : queued.has(r.id) ? 'queued' : 'saved' }
    })
    // Ядро спершу вважає хост живим і лише згодом помічає, що він мовчить.
    return { ...rest, online: rest.online && rest.hosts.some(h => connected.includes(h.id)), entries }
  }
}

class WatchedSite extends Watch<SiteView> {
  protected parse (raw: string, connected: string[]): SiteView {
    const view = JSON.parse(raw) as SiteView
    return { ...view, online: view.online && view.hosts.some(h => connected.includes(h)) }
  }
}

/** Ідентифікатор простору з посилання. undefined, якщо це не посилання. */
export function spaceOf (invite: string): string | undefined {
  const [prefix, code] = invite.split('.')
  if ((prefix !== 'hfspace1' && prefix !== 'hfinvite1') || code === undefined) return undefined
  try {
    const fields = decodeCbor(fromBase64(code.replaceAll('-', '+').replaceAll('_', '/')))
    const id = Array.isArray(fields) ? fields[0] : undefined
    return id instanceof Uint8Array && id.length === 32 ? toHex(id) : undefined
  } catch {
    return undefined
  }
}

const fromBase64 = (s: string): Uint8Array => Uint8Array.from(atob(s), c => c.charCodeAt(0))
