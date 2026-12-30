// Клієнт Holdfast для браузера (розділ 11 SPEC). Ключі, кеш і чергу тримає сам, а все,
// що приходить від хостів, перевіряє.

import { HoldfastError } from './core.ts'
import { decode as decodeCbor } from './cbor.ts'
import { toHex } from './hex.ts'
import { type Book, isBrowserAddress, Network } from './network.ts'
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
  /** Сховище зайняла інша вкладка. start завершиться, коли її закриють. */
  onWaiting?: () => void
  /** Працювати далі не можна: диск не пише або ядро зупинилося. Допоможе перезапуск сторінки. */
  onFailure?: (reason: string) => void
}

export type Role = 'admin' | 'writer' | 'reader' | ''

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
  receipts: number
  rules: boolean
  hosts: Array<{ id: string, active: boolean }>
  /** Хости, які щось приховують або відстали (LC-3). */
  behind: string[]
  degraded: boolean
  copies: number
  want: number
  online: boolean
  /** Код останньої відмови хоста, наприклад QUOTA. */
  refused: string
  members: Array<{ key: string, role: Role }>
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
}

export interface CreateOptions {
  /** Коди згоди хостів. */
  hosts: string[]
  /** Скільки копій тримати (R). */
  copies?: number
  /** Після скількох квитанцій запис збережено (W). */
  receipts?: number
  /** Писати може кожен, хто має посилання. */
  open?: boolean
  /** Модуль правил (розділ 7 SPEC). */
  rules?: Uint8Array
}

type RawView = Omit<SpaceView, 'entries'> & {
  unsaved: string[]
  records: Array<{ id: string, author?: string, payload?: string, effective: boolean }>
}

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
    const { nodeSeed, book } = await h.#call<OpenResult>('open', options.database ?? 'holdfast', options.busy ?? 'wait')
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

  /** Створює простір і повертає його id. */
  async create (o: CreateOptions): Promise<string> {
    const nodes = await this.#learn(o.hosts)
    const copies = o.copies ?? Math.min(3, nodes)
    const { space } = await this.#call<{ space: string }>('create', {
      copies,
      receipts: o.receipts ?? Math.min(2, copies),
      open: o.open ?? false,
      module: o.rules ?? new Uint8Array(),
      hosts: o.hosts
    })
    this.spaces = await this.#call('spaces')
    return space
  }

  /** Відкриває простір за посиланням і повертає його id. */
  async join (invite: string): Promise<string> {
    const { addrs } = await this.#call<{ addrs: string[] }>('parseInvite', invite)
    const space = await this.#call<string>('join', invite, this.#addAddrs(addrs))
    this.spaces = await this.#call('spaces')
    return space
  }

  /** Посилання на простір з адресами його хостів. */
  async invite (space: string): Promise<string> {
    const { hosts } = await this.#watch(space).view()
    const active = hosts.filter(h => h.active)
    const addrs = (active.length > 0 ? active : hosts).map(h => this.#network!.addrsOf(h.id)).filter(a => a.length > 0)
    return await this.#call('invite', space, addrs)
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

  /** Читає адреси з кодів згоди. Повертає кількість хостів. */
  async #learn (codes: string[]): Promise<number> {
    return this.#addAddrs(await this.#call<string[]>('readCodes', codes)).length
  }

  #addAddrs (addrs: string[]): string[] {
    let nodes: string[]
    try {
      nodes = this.#network!.addAddrs(addrs)
    } catch (err) {
      throw new HoldfastError((err as Error).message, 'bad_code')
    }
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
  if (prefix !== 'hfspace1' || code === undefined) return undefined
  try {
    const pair = decodeCbor(fromBase64(code.replaceAll('-', '+').replaceAll('_', '/')))
    const id = Array.isArray(pair) ? pair[0] : undefined
    return id instanceof Uint8Array && id.length === 32 ? toHex(id) : undefined
  } catch {
    return undefined
  }
}

const fromBase64 = (s: string): Uint8Array => Uint8Array.from(atob(s), c => c.charCodeAt(0))
