// Формат повідомлень чату, той самий, що в internal/chat.
import { type Cbor, decodeCbor, encodeCbor } from 'holdfast-sdk'

export const MAX_TEXT = 4 << 10 // байтів
export const MAX_NAME = 64 // байтів

export interface Message { name: string, text: string, time: number }

const size = (s: string): number => new TextEncoder().encode(s).length

/** Повертає те, що не так, або порожній рядок. */
export function problem (m: Message): '' | 'empty' | 'long' {
  if (m.text.trim() === '') return 'empty'
  return size(m.text) > MAX_TEXT || size(m.name) > MAX_NAME ? 'long' : ''
}

export function encodeMessage (m: Message): Uint8Array {
  return encodeCbor(new Map<string, Cbor>([['name', m.name.toWellFormed()], ['text', m.text.toWellFormed()], ['time', m.time]]))
}

/** Повертає undefined, якщо це не повідомлення чату. */
export function decodeMessage (raw: Uint8Array): Message | undefined {
  try {
    const map = decodeCbor(raw)
    if (!(map instanceof Map) || map.size !== 3) return undefined
    const m = { name: map.get('name'), text: map.get('text'), time: map.get('time') }
    if (typeof m.name !== 'string' || typeof m.text !== 'string' || typeof m.time !== 'number') return undefined
    return problem(m as Message) === '' ? m as Message : undefined
  } catch {
    return undefined
  }
}

/**
 * Прибирає з чужого тексту невидимі символи й керування напрямком письма: ними можна
 * підробити вигляд повідомлення. З'єднувач потрібен складеним емодзі.
 */
export function printable (s: string, lines = false): string {
  return s.replace(/[\p{Cc}\p{Cf}\u2028\u2029]/gu, c => {
    if (c === '\u200d' || (c === '\n' && lines)) return c
    return c === '\n' || c === '\t' ? ' ' : '\ufffd'
  })
}

/** Обрізає ім'я до межі формату, не розрізаючи символів. */
export function fitName (s: string): string {
  let out = ''
  for (const c of s.trim()) {
    if (size(out + c) > MAX_NAME) break
    out += c
  }
  return out
}
