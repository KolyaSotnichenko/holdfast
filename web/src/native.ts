// Міст до програми, коли сторінка працює всередині застосунку (розділ 20 SPEC). У звичайному
// браузері його немає, і збірка для нього цього коду не містить.
import { HoldfastError } from 'holdfast-sdk'

declare const APP: boolean
/** Адреса звичайної сторінки. Лише в збірці для застосунку. */
declare const HOME: string

export const isApp = APP

type Ask = (method: string, args: object) => Promise<string>

export interface Sharing {
  on: boolean
  /** Вимкнено, але копії ще віддаємо (GUI-8). */
  ending: boolean
  total: number
  promised: number
  people: number
  used: number
  spaces: number
  public: boolean
  free: number
  error?: string
}

interface Methods {
  seeds: { args: object, value: { user: string, node: string } }
  copy: { args: { text: string }, value: null }
  share: { args: { text: string }, value: null }
  'share.status': { args: object, value: Sharing }
  'share.on': { args: { total: number }, value: Sharing }
  'share.off': { args: { erase: boolean }, value: Sharing }
  'share.code': { args: { owner: string }, value: string }
}

const mac = (globalThis as { webkit?: { messageHandlers?: { holdfast?: { postMessage: (m: object) => Promise<string> } } } }).webkit?.messageHandlers?.holdfast

/** Місцем ділиться лише комп'ютер (GUI-6). */
export const canShare = isApp && mac !== undefined

const connected: Promise<Ask> | undefined = !isApp ? undefined
  : mac !== undefined ? Promise.resolve(async (method, args) => await mac.postMessage({ method, args: JSON.stringify(args) }))
    : android()

/** Android надсилає сторінці порт, щойно вона завантажилася. */
async function android (): Promise<Ask> {
  const port = await new Promise<MessagePort>(resolve => {
    addEventListener('message', function take (e) {
      // Повідомлення програми не має ні вікна, ні адреси. Усі інші, зокрема від чужого сайту, їх мають.
      if (e.source !== null || e.origin !== '' || e.ports[0] === undefined) return
      removeEventListener('message', take)
      resolve(e.ports[0])
    })
  })
  const calls = new Map<number, (answer: string) => void>()
  let next = 1
  port.onmessage = ({ data }: MessageEvent<string>) => {
    const { id, answer } = JSON.parse(data) as { id: number, answer: string }
    calls.get(id)?.(answer)
    calls.delete(id)
  }
  return async (method, args) => await new Promise(resolve => {
    const id = next++
    calls.set(id, resolve)
    port.postMessage(JSON.stringify({ id, method, args: JSON.stringify(args) }))
  })
}

export async function native<M extends keyof Methods> (method: M, args: Methods[M]['args']): Promise<Methods[M]['value']> {
  if (connected === undefined) throw new Error('not in the app')
  const answer = JSON.parse(await (await connected)(method, args)) as { value: Methods[M]['value'], error?: string, code?: string }
  if (answer.error !== undefined) throw new HoldfastError(answer.error, answer.code ?? 'error')
  return answer.value
}

/** Ключі зі сховища ОС (GUI-2). У браузері їх тримає IndexedDB. */
export async function seeds (): Promise<{ user: Uint8Array, node: Uint8Array } | undefined> {
  if (!isApp) return undefined
  const { user, node } = await native('seeds', {})
  return { user: bytes(user), node: bytes(node) }
}

const bytes = (hex: string): Uint8Array => Uint8Array.from(hex.match(/../g) ?? [], b => parseInt(b, 16))

/** Адреса, яку можна надіслати іншій людині: застосунку в неї може не бути (GUI-4). */
export const publicUrl = (page: '' | 'site.html', hash: string): string =>
  `${isApp ? HOME : new URL('./', location.href).href}${page}#${hash}`

/** Де лежить посилання на перший хост (HOST-7e). */
export const startUrl = isApp ? `${HOME}start.txt` : './start.txt'
