// Кадри потоку: довжина у varint і повідомлення (NET-2a).

/** Найбільше повідомлення. */
export const MAX_FRAME = 2 << 20

export function frame (raw: Uint8Array): Uint8Array {
  const head: number[] = []
  let n = raw.length
  for (; n >= 0x80; n = Math.floor(n / 128)) head.push((n % 128) | 0x80)
  head.push(n)
  const out = new Uint8Array(head.length + raw.length)
  out.set(head)
  out.set(raw, head.length)
  return out
}

/** Збирає кадри зі шматків. Пам'ять росте разом з отриманими байтами, а не за обіцянкою. */
export class FrameReader {
  readonly #limit: number
  #chunks: Uint8Array[] = []
  #size = 0 // скільки байтів повідомлення вже є
  #want = 0
  #shift = 0
  #body = false

  constructor (limit: number) {
    this.#limit = limit
  }

  /** Повертає повідомлення, які завершилися цим шматком. */
  push (chunk: Uint8Array): Uint8Array[] {
    const done: Uint8Array[] = []
    let at = 0
    while (at < chunk.length) {
      if (!this.#body) {
        const b = chunk[at++]!
        this.#want += (b & 0x7f) * 2 ** this.#shift
        this.#shift += 7
        if (this.#want > this.#limit || this.#shift > 35) throw new Error('frame is too large')
        if (b >= 0x80) continue
        this.#body = true
      }
      const part = chunk.slice(at, at + this.#want - this.#size)
      at += part.length
      if (part.length > 0) this.#chunks.push(part)
      this.#size += part.length
      if (this.#size < this.#want) continue
      const raw = new Uint8Array(this.#size)
      let to = 0
      for (const c of this.#chunks) { raw.set(c, to); to += c.length }
      done.push(raw)
      this.#chunks = []
      this.#size = this.#want = this.#shift = 0
      this.#body = false
    }
    return done
  }
}
