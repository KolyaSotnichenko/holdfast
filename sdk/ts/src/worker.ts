// Воркер: ядро, сховище й правила (LC-6, LC-7). Перевірка підписів і правил не гальмує
// сторінку.

import '../dist/wasm_exec.js'
import { type CoreApi, loadCore, unwrap } from './core.ts'
import type { FromWorker, ToWorker } from './protocol.ts'
import { RulesRunner } from './rules.ts'
import { type Seeds, Store } from './store.ts'

const scope = self as unknown as {
  postMessage: (m: FromWorker, transfer?: Transferable[]) => void
  onmessage: ((e: MessageEvent<ToWorker>) => void) | null
}

let store: Store
let core: CoreApi | undefined
let written: Promise<void> = Promise.resolve()

const post = (m: FromWorker): void => { scope.postMessage(m) }
const crashed = (reason: string): void => { core = undefined; post({ crashed: reason }) }

const methods: Record<string, (...args: any[]) => Promise<unknown>> = {
  /** Відкриває сховище. Якщо його зайняла інша вкладка, чекає або лише читає. */
  async open (database: string, busy: 'wait' | 'read', seeds?: Seeds) {
    const lock = `holdfast:${database}`
    let readonly = false
    await new Promise<void>((resolve, reject) => {
      const hold = async (): Promise<void> => { resolve(); await new Promise(() => {}) }
      navigator.locks.request(lock, { ifAvailable: true }, async got => {
        if (got !== null) { await hold(); return }
        if (busy === 'read') { readonly = true; resolve(); return }
        post({ waiting: true })
        navigator.locks.request(lock, hold).catch(reject)
      }).catch(reject)
    })
    store = await Store.open(database, readonly, seeds)
    return { nodeSeed: await store.seed('node'), book: await store.get('book') ?? {} }
  },

  async start (coreUrl: string) {
    const [wasm, userSeed, nodeSeed, saved, invites] = await Promise.all([
      fetchCore(coreUrl), store.seed('user'), store.seed('node'), store.load(), store.get<Record<string, Join>>('joined')
    ])
    const go = await loadCore(wasm, () => { crashed('the core stopped') })
    const rules = new RulesRunner()
    core = unwrap(go.start({ nodeSeed, userSeed, ...saved }, {
      send: (to, protocol, raw) => { scope.postMessage({ send: to, protocol, raw }, [raw.buffer as ArrayBuffer]) },
      event: (event, space, op, node, reason) => { post({ event, space, op, node, reason }) },
      commit (records, done, finish) {
        const now = store.commit(records, done)
        written = now
        now.then(() => { finish(null) }, (err: unknown) => { finish(String(err)) })
      },
      hasRules: id => rules.has(id),
      compileRules: (id, metered) => rules.compile(id, metered),
      runRules: (id, input) => rules.run(id, input)
    }))
    // Хости-підказки з посилань ядро не зберігає, а до першої синхронізації й самого
    // простору на диску немає.
    joined = invites ?? {}
    for (const { invite, hosts } of Object.values(joined)) call('join', invite, hosts)
    return { user: core.user, spaces: spaces() }
  },

  async parseInvite (invite: string) { return call('join', invite, []) },

  async join (invite: string, hosts: string[]) {
    const { space } = call('join', invite, hosts) as { space: string }
    // Посилання для читання не забирає запрошення, яке вже є: у ньому ключ, щоб просити доступ.
    const old = joined[space]?.invite ?? ''
    joined[space] = { invite: invite.startsWith('hfspace1.') && old.startsWith('hfinvite1.') ? old : invite, hosts }
    await store.set('joined', joined)
    return space
  },

  async saveBook (book: unknown) { await store.set('book', book) },
  async spaces () { return spaces() }
}

interface Join { invite: string, hosts: string[] }
let joined: Record<string, Join> = {}

function spaces (): string[] {
  return [...new Set([...call('spaces') as string[], ...Object.keys(joined)])]
}

function call (method: string, ...args: unknown[]): unknown {
  const f = core?.[method]
  if (typeof f !== 'function') throw new Error(`the core has no ${method}`)
  return unwrap(f(...args))
}

/** Ядро лежить стисненим, щоб розмір не залежав від вебсервера. */
async function fetchCore (url: string): Promise<Response> {
  const response = await fetch(url)
  if (!response.ok || response.body === null) throw new Error(`core: HTTP ${response.status}`)
  return new Response(response.body.pipeThrough(new DecompressionStream('gzip')),
    { headers: { 'content-type': 'application/wasm' } })
}

/** Ці методи створюють операції: відповідаємо, коли запис уже на диску. */
const writes = new Set(['create', 'addHosts', 'dropHost', 'append', 'setRole', 'inviteWriter', 'ask', 'publish'])

scope.onmessage = ({ data }) => {
  if ('from' in data) {
    // Зіпсоване повідомлення хоста відкидаємо.
    try { call('handle', data.from, data.protocol, data.raw) } catch {}
    return
  }
  const { call: result, method, args } = data
  void (async () => {
    try {
      const own = methods[method]
      const value = own !== undefined ? await own(...args) : call(method, ...args)
      if (writes.has(method)) await written
      post({ result, value })
    } catch (err) {
      const { message, code } = err as Error & { code?: unknown }
      post({ result, error: message, code: typeof code === 'string' ? code : 'error' })
    }
  })()
}
