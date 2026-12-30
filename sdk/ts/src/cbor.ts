// Невелика частина детермінованого CBOR (OP-2): рівно те, чого треба застосунку й обміну
// адресами. Операції кодує й перевіряє ядро.

export type Cbor = number | boolean | string | Uint8Array | Cbor[] | Map<string, Cbor>

const utf8 = new TextEncoder()

function head (out: number[], major: number, n: number): void {
  if (!Number.isSafeInteger(n) || n < 0) throw new RangeError(`cbor: bad number ${n}`)
  const type = major << 5
  if (n < 24) out.push(type | n)
  else if (n < 0x100) out.push(type | 24, n)
  else if (n < 0x10000) out.push(type | 25, n >> 8, n & 0xff)
  else if (n < 0x100000000) out.push(type | 26, n >>> 24, (n >> 16) & 0xff, (n >> 8) & 0xff, n & 0xff)
  else {
    out.push(type | 27)
    for (let shift = 7; shift >= 0; shift--) out.push(Math.floor(n / 2 ** (8 * shift)) % 256)
  }
}

function append (out: number[], v: Cbor): void {
  if (typeof v === 'number') head(out, 0, v)
  else if (typeof v === 'boolean') out.push(v ? 0xf5 : 0xf4)
  else if (typeof v === 'string') {
    const raw = utf8.encode(v)
    head(out, 3, raw.length)
    for (const b of raw) out.push(b)
  } else if (v instanceof Uint8Array) {
    head(out, 2, v.length)
    for (const b of v) out.push(b)
  } else if (Array.isArray(v)) {
    head(out, 4, v.length)
    for (const item of v) append(out, item)
  } else {
    // Ключі йдуть за зростанням їхнього кодування: спершу коротші.
    const items = [...v].map(([k, value]) => ({ key: encode(k), value }))
    items.sort((a, b) => compare(a.key, b.key))
    head(out, 5, items.length)
    for (const { key, value } of items) {
      for (const b of key) out.push(b)
      append(out, value)
    }
  }
}

function compare (a: Uint8Array, b: Uint8Array): number {
  for (let i = 0; i < Math.min(a.length, b.length); i++) {
    if (a[i] !== b[i]) return a[i]! - b[i]!
  }
  return a.length - b.length
}

export function encode (v: Cbor): Uint8Array {
  const out: number[] = []
  append(out, v)
  return Uint8Array.from(out)
}

/** Розбирає одне значення. Інший запис тих самих даних вважає помилкою. */
export function decode (raw: Uint8Array): Cbor {
  let at = 0
  const take = (n: number): Uint8Array => {
    if (n > raw.length - at) throw new Error('cbor: unexpected end')
    at += n
    return raw.subarray(at - n, at)
  }
  const value = (depth: number): Cbor => {
    if (depth > 16) throw new Error('cbor: nested too deep')
    const first = take(1)[0]!
    if (first === 0xf4 || first === 0xf5) return first === 0xf5
    const major = first >> 5
    const info = first & 31
    let n = info
    if (info >= 24) {
      if (info > 27) throw new Error('cbor: unsupported')
      n = 0
      for (const b of take(1 << (info - 24))) n = n * 256 + b
      const least = [24, 0x100, 0x10000, 0x100000000][info - 24]!
      if (n < least || !Number.isSafeInteger(n)) throw new Error('cbor: not deterministic')
    }
    switch (major) {
      case 0: return n
      case 2: return take(n).slice()
      case 3: return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(take(n))
      case 4: {
        const items: Cbor[] = []
        for (let i = 0; i < n; i++) items.push(value(depth + 1))
        return items
      }
      case 5: {
        const map = new Map<string, Cbor>()
        let last: Uint8Array | undefined
        for (let i = 0; i < n; i++) {
          const start = at
          const key = value(depth + 1)
          const written = raw.subarray(start, at)
          if (typeof key !== 'string') throw new Error('cbor: key is not text')
          if (last !== undefined && compare(last, written) >= 0) throw new Error('cbor: not deterministic')
          last = written
          map.set(key, value(depth + 1))
        }
        return map
      }
    }
    throw new Error('cbor: unsupported')
  }
  const v = value(0)
  if (at !== raw.length) throw new Error('cbor: extra bytes')
  return v
}
