// Мережа браузера: js-libp2p і WebRTC Direct (LC-5, NET-1, NET-5). Лише доставляє байти:
// кому довіряти, вирішує ядро. Працює на сторінці, бо у воркері WebRTC немає.

import './compat.ts'
import { generateKeyPairFromSeed, publicKeyFromRaw } from '@libp2p/crypto/keys'
import { identify } from '@libp2p/identify'
import type { Connection, PeerId, Stream } from '@libp2p/interface'
import { peerIdFromPublicKey } from '@libp2p/peer-id'
import { webRTCDirect } from '@libp2p/webrtc'
import { multiaddr, type Multiaddr } from '@multiformats/multiaddr'
import { createLibp2p, type Libp2p } from 'libp2p'
import { decode, encode } from './cbor.ts'
import { FrameReader, frame, MAX_FRAME } from './frame.ts'
import { fromHex, toHex } from './hex.ts'

export const PROTOCOLS = ['/holdfast/sync/1', '/holdfast/store/1', '/holdfast/audit/1', '/holdfast/host/1', '/holdfast/consent/1']
const PEERS = '/holdfast/peers/1'

const OUTBOX_BYTES = 8 << 20
const MAX_ASK = 16
const MAX_ANSWER = 64 << 10
const DIAL_TIMEOUT = 10_000
const ASK_TIMEOUT = 3_000
const ASK_PEERS = 16
const BOOK_PEERS = 1024
const BOOK_ADDRS = 8
const BACKOFF_MIN = 1_000
const BACKOFF_MAX = 30_000

/** Адреси хостів: NodeID і адреси без /p2p/. */
export type Book = Record<string, string[]>

export interface NetworkOptions {
  seed: Uint8Array
  book: Book
  onMessage: (from: string, protocol: string, raw: Uint8Array) => void
  onBook: (book: Book) => void
  /** З'явилося з'єднання з вузлом: те, що загубилося дорогою, варто надіслати знову. */
  onConnect: (id: string) => void
}

interface Outbox { queue: Uint8Array[], bytes: number, running: boolean, stream?: Stream | undefined }
interface Remote { dialing?: Promise<Connection | undefined> | undefined, retryAt: number, backoff: number }

export const isBrowserAddress = (a: string): boolean => a.includes('/webrtc-direct/certhash/')

export class Network {
  readonly #options: NetworkOptions
  readonly #book: Map<string, string[]>
  readonly #out = new Map<string, Outbox>()
  readonly #remotes = new Map<string, Remote>()
  #node!: Libp2p

  private constructor (options: NetworkOptions) {
    this.#options = options
    this.#book = new Map(Object.entries(options.book))
  }

  static async start (options: NetworkOptions): Promise<Network> {
    const net = new Network(options)
    net.#node = await createLibp2p({
      privateKey: await generateKeyPairFromSeed('Ed25519', options.seed),
      transports: [webRTCDirect()],
      services: { identify: identify() },
      nodeInfo: { userAgent: 'holdfast' },
      // Хост може стояти вдома, у тій самій мережі, що й телефон.
      connectionGater: { denyDialMultiaddr: () => false }
    })
    for (const p of PROTOCOLS) {
      await net.#node.handle(p, (stream, conn) => { net.#receive(p, stream, conn.remotePeer) })
    }
    await net.#node.handle(PEERS, (stream, conn) => { net.#answer(stream, conn) })
    net.#node.addEventListener('peer:identify', ({ detail }) => {
      const id = nodeOf(detail.peerId)
      // Незнайомцям місця в книзі не даємо.
      if (id !== undefined && net.#remotes.has(id)) net.#remember(id, detail.listenAddrs.map(plain))
    })
    return net
  }

  async stop (): Promise<void> { await this.#node.stop() }

  /** Додає адреси вигляду /ip4/…/p2p/ID, рядками чи байтами, і повертає NodeID вузлів. */
  addAddrs (list: Array<string | Uint8Array>): string[] {
    const nodes = new Map<string, string[]>()
    for (const [id, addr] of list.map(split)) nodes.set(id, [...(nodes.get(id) ?? []), addr])
    for (const [id, addrs] of nodes) this.#remember(id, addrs)
    return [...nodes.keys()]
  }

  /** Адреси вузла з книги разом із /p2p/ID. */
  addrsOf (id: string): string[] {
    const peer = peerOf(id).toString()
    return (this.#book.get(id) ?? []).map(a => `${a}/p2p/${peer}`)
  }

  /** Хости, до яких браузер знає дорогу, спершу ті, з якими вже є з'єднання. */
  known (): string[] {
    const now = this.connected()
    const all = [...this.#book].filter(([, addrs]) => addrs.some(isBrowserAddress)).map(([id]) => id)
    return [...all.filter(id => now.includes(id)), ...all.filter(id => !now.includes(id))]
  }

  /** NodeID вузлів, з якими зараз є з'єднання. */
  connected (): string[] {
    return this.#node.getConnections().filter(c => c.status === 'open')
      .map(c => nodeOf(c.remotePeer)).filter(id => id !== undefined).sort()
  }

  /**
   * Мережа могла змінитися: забуває про паузи між спробами й закриває з'єднання, які вже
   * не відповідають. Після переходу з Wi-Fi на мобільну мережу вони ще довго здаються живими.
   */
  async resume (): Promise<void> {
    for (const r of this.#remotes.values()) r.retryAt = r.backoff = 0
    await Promise.all(this.#node.getConnections().map(async conn => {
      try {
        const stream = await conn.newStream(PEERS, { signal: AbortSignal.timeout(ASK_TIMEOUT) })
        stream.abort(new Error('done'))
      } catch (err) {
        conn.abort(err as Error)
      }
    }))
  }

  /** Не чекає на мережу: що не вміщується в чергу, губиться, ядро повторить. */
  send (to: string, protocol: string, raw: Uint8Array): void {
    const key = `${to} ${protocol}`
    let o = this.#out.get(key)
    if (o === undefined) this.#out.set(key, o = { queue: [], bytes: 0, running: false })
    if (raw.length > MAX_FRAME || o.bytes + raw.length > OUTBOX_BYTES) return
    o.queue.push(raw)
    o.bytes += raw.length
    if (!o.running) {
      o.running = true
      void this.#deliver(to, protocol, o).finally(() => { o.running = false })
    }
  }

  async #deliver (to: string, protocol: string, o: Outbox): Promise<void> {
    for (let raw = o.queue.shift(); raw !== undefined; raw = o.queue.shift()) {
      o.bytes -= raw.length
      // Старий потік міг померти разом із процесом хоста, тому друга спроба йде новим.
      for (let attempt = 0; attempt < 2; attempt++) {
        try {
          if (o.stream?.status !== 'open' || o.stream.writeStatus !== 'writable') {
            const conn = await this.#connect(to)
            if (conn === undefined) break // недосяжний, повідомлення втрачено
            const stream = await conn.newStream(protocol, { signal: AbortSignal.timeout(DIAL_TIMEOUT) })
            // Відповіді йдуть власним потоком того боку, але закриття треба помітити.
            stream.addEventListener('message', () => {})
            o.stream = stream
          }
          if (!o.stream.send(frame(raw))) await o.stream.onDrain({ signal: AbortSignal.timeout(60_000) })
          break
        } catch (err) {
          o.stream?.abort(err as Error)
          o.stream = undefined
        }
      }
    }
  }

  async #connect (id: string): Promise<Connection | undefined> {
    const peer = peerOf(id)
    const open = (): Connection | undefined => this.#node.getConnections(peer).find(c => c.status === 'open')
    const conn = open()
    if (conn !== undefined) return conn
    let r = this.#remotes.get(id)
    if (r === undefined) this.#remotes.set(id, r = { retryAt: 0, backoff: 0 })
    if (r.dialing !== undefined) return await r.dialing
    if (Date.now() < r.retryAt) return undefined
    const remote = r
    remote.dialing = (async () => {
      const found = await this.#dial(peer, this.#book.get(id) ?? []) ?? await this.#dial(peer, await this.#ask(id))
      remote.backoff = found !== undefined ? 0 : Math.min(Math.max(2 * remote.backoff, BACKOFF_MIN), BACKOFF_MAX)
      remote.retryAt = Date.now() + remote.backoff
      return found
    })().finally(() => { remote.dialing = undefined })
    return await remote.dialing
  }

  async #dial (peer: PeerId, addrs: string[]): Promise<Connection | undefined> {
    const targets = addrs.filter(isBrowserAddress).map(a => multiaddr(`${a}/p2p/${peer.toString()}`))
    if (targets.length === 0) return undefined
    try {
      const conn = await this.#node.dial(targets, { signal: AbortSignal.timeout(DIAL_TIMEOUT) })
      this.#remember(nodeOf(peer)!, [plain(conn.remoteAddr)])
      this.#options.onConnect(nodeOf(peer)!)
      return conn
    } catch {
      return undefined
    }
  }

  /** Питає про адресу вузли, з якими вже є з'єднання (NET-5). */
  async #ask (id: string): Promise<string[]> {
    const answers = await Promise.all(this.#node.getConnections().slice(0, ASK_PEERS).map(async conn => {
      const signal = AbortSignal.timeout(ASK_TIMEOUT)
      let stream: Stream | undefined
      try {
        stream = await conn.newStream(PEERS, { signal })
        const answer = first(stream, MAX_ANSWER, signal)
        stream.send(frame(encode([fromHex(id)])))
        const list = decode(await answer)
        const own = Array.isArray(list) ? list[0] : undefined
        if (!Array.isArray(own)) return []
        return own.slice(0, BOOK_ADDRS).filter(a => a instanceof Uint8Array).map(a => plain(multiaddr(a)))
      } catch {
        return []
      } finally {
        stream?.abort(new Error('done'))
      }
    }))
    return [...new Set(answers.flat())]
  }

  /**
   * Відповідає хосту на запит адрес із книги. Хости одного чату можуть не знати одне про
   * одного: коди згоди з їхніми адресами бачив лише власник.
   */
  #answer (stream: Stream, conn: Connection): void {
    void (async () => {
      const nodes = decode(await first(stream, MAX_ANSWER, AbortSignal.timeout(ASK_TIMEOUT)))
      if (!Array.isArray(nodes) || nodes.length > MAX_ASK) throw new Error('bad request')
      const local = isLoopback(conn.remoteAddr.toString())
      stream.send(frame(encode(nodes.map(n => {
        if (!(n instanceof Uint8Array) || n.length !== 32) throw new Error('bad request')
        return (this.#book.get(toHex(n)) ?? []).filter(a => local || !isLoopback(a)).map(a => multiaddr(a).bytes)
      }))))
      await stream.close()
    })().catch((err: Error) => { stream.abort(err) })
  }

  #receive (protocol: string, stream: Stream, peer: PeerId): void {
    const from = nodeOf(peer)
    if (from === undefined) { stream.abort(new Error('unsupported key')); return }
    const reader = new FrameReader(MAX_FRAME)
    stream.addEventListener('message', ({ data }) => {
      try {
        for (const raw of reader.push(data.subarray())) this.#options.onMessage(from, protocol, raw)
      } catch (err) {
        stream.abort(err as Error)
      }
    })
  }

  /** Ставить адреси на початок списку вузла, лишаючи принаймні одну для браузера. */
  #remember (id: string, addrs: string[]): void {
    const old = this.#book.get(id)
    if (addrs.length === 0 || (old === undefined && this.#book.size >= BOOK_PEERS)) return
    let all = [...new Set([...addrs, ...(old ?? [])])]
    // Адреса самого комп'ютера корисна, лише якщо інших немає (NET-5).
    if (!all.every(isLoopback)) all = all.filter(a => !isLoopback(a))
    const merged = all.slice(0, BOOK_ADDRS)
    const usable = all.find(isBrowserAddress)
    if (usable !== undefined && !merged.some(isBrowserAddress)) merged[BOOK_ADDRS - 1] = usable
    if (old?.length === merged.length && merged.every(a => old.includes(a))) return
    this.#book.set(id, merged)
    this.#options.onBook(Object.fromEntries(this.#book))
  }
}

async function first (stream: Stream, limit: number, signal: AbortSignal): Promise<Uint8Array> {
  return await new Promise((resolve, reject) => {
    const reader = new FrameReader(limit)
    signal.addEventListener('abort', () => { reject(signal.reason) })
    stream.addEventListener('close', () => { reject(new Error('closed')) })
    stream.addEventListener('message', ({ data }) => {
      try {
        for (const raw of reader.push(data.subarray())) resolve(raw)
      } catch (err) {
        reject(err)
      }
    })
  })
}

const isLoopback = (a: string): boolean => /^\/(ip4\/127\.|ip6\/::1\/)/.test(a)

const plain = (a: Multiaddr): string => a.toString().replace(/\/p2p\/[^/]+$/, '')

export const addrBytes = (a: string): Uint8Array => multiaddr(a).bytes

/** Ділить повну адресу на NodeID і решту. */
function split (full: string | Uint8Array): [string, string] {
  const a = multiaddr(full)
  const last = a.getComponents().at(-1)
  if (last?.name !== 'p2p' || last.value === undefined) throw new Error(`address needs /p2p/ID: ${a.toString()}`)
  // Ключ ed25519 вміщується в сам PeerID: останні 32 байти.
  const raw = multiaddr(`/p2p/${last.value}`).bytes
  const id = toHex(raw.subarray(-32))
  if (peerOf(id).toString() !== last.value) throw new Error(`not an ed25519 key: ${a.toString()}`)
  return [id, plain(a)]
}

function peerOf (id: string): PeerId {
  return peerIdFromPublicKey(publicKeyFromRaw(fromHex(id)))
}

function nodeOf (peer: PeerId): string | undefined {
  return peer.type === 'Ed25519' ? toHex(peer.publicKey.raw) : undefined
}
