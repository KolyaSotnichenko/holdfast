// QR-код для запрошень (ISO/IEC 18004): лише байтовий режим і рівень корекції L, цього
// вистачає для посилання на екрані. Чиста логіка, без DOM.

/** Для версій 1…40, рівень L: байтів корекції в блоці й кількість блоків. */
const CHECK = [7, 10, 15, 20, 26, 18, 20, 24, 30, 18, 20, 24, 26, 30, 22, 24, 28, 30, 28, 28, 28, 28, 30, 30, 26, 28, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30]
const BLOCKS = [1, 1, 1, 1, 1, 2, 2, 2, 2, 4, 4, 4, 4, 4, 6, 6, 6, 6, 7, 8, 8, 9, 9, 10, 12, 12, 12, 13, 14, 15, 16, 17, 18, 19, 19, 20, 21, 22, 24, 25]

// Поле GF(256) з многочленом 0x11d.
const EXP = new Uint8Array(510)
const LOG = new Uint8Array(256)
for (let i = 0, x = 1; i < 255; i++) {
  EXP[i] = EXP[i + 255] = x
  LOG[x] = i
  x = x << 1 ^ (x & 0x80 ? 0x11d : 0)
}
const mul = (a: number, b: number): number => a === 0 || b === 0 ? 0 : EXP[LOG[a]! + LOG[b]!]!

/** Байти корекції Ріда — Соломона. */
function remainder (data: Uint8Array, n: number): Uint8Array {
  let gen = [1]
  for (let i = 0; i < n; i++) {
    const next = [...gen, 0]
    gen.forEach((c, k) => { next[k + 1]! ^= mul(c, EXP[i]!) })
    gen = next
  }
  const out = new Uint8Array(n)
  for (const b of data) {
    const factor = b ^ out[0]!
    out.copyWithin(0, 1)
    out[n - 1] = 0
    for (let k = 0; k < n; k++) out[k]! ^= mul(gen[k + 1]!, factor)
  }
  return out
}

/** Позиції центрів вирівнювальних узорів. */
function centers (version: number): number[] {
  if (version === 1) return []
  const n = Math.floor(version / 7) + 2
  const step = Math.floor((version * 8 + n * 3 + 5) / (n * 4 - 4)) * 2
  return [6, ...Array.from({ length: n - 1 }, (_, i) => version * 4 + 10 - (n - 2 - i) * step)]
}

/** Скільки байтів даних і корекції разом уміщує версія. */
function capacity (version: number): number {
  let bits = (16 * version + 128) * version + 64
  if (version >= 2) {
    const n = Math.floor(version / 7) + 2
    bits -= (25 * n - 10) * n - 55
    if (version >= 7) bits -= 36
  }
  return bits >> 3
}

const MASKS: Array<(x: number, y: number) => boolean> = [
  (x, y) => (x + y) % 2 === 0,
  (_, y) => y % 2 === 0,
  x => x % 3 === 0,
  (x, y) => (x + y) % 3 === 0,
  (x, y) => (Math.floor(x / 3) + Math.floor(y / 2)) % 2 === 0,
  (x, y) => x * y % 2 + x * y % 3 === 0,
  (x, y) => (x * y % 2 + x * y % 3) % 2 === 0,
  (x, y) => ((x + y) % 2 + x * y % 3) % 2 === 0
]

/** Повертає рядки модулів: true означає темний. Тихої зони навколо немає. */
export function qr (text: string): boolean[][] {
  const data = new TextEncoder().encode(text)
  let version = 1
  const room = (v: number): number => capacity(v) - CHECK[v - 1]! * BLOCKS[v - 1]!
  while (version <= 40 && room(version) * 8 < 4 + (version < 10 ? 8 : 16) + data.length * 8) version++
  if (version > 40) throw new RangeError('qr: too long')

  const words = interleave(pack(data, version, room(version)), version)
  const size = 17 + 4 * version
  const grid = Array.from({ length: size }, () => Array<boolean>(size).fill(false))
  const fixed = Array.from({ length: size }, () => Array<boolean>(size).fill(false))
  const set = (x: number, y: number, dark: boolean): void => {
    if (x < 0 || y < 0 || x >= size || y >= size) return
    grid[y]![x] = dark
    fixed[y]![x] = true
  }
  const square = (cx: number, cy: number, r: number, dark: (d: number) => boolean): void => {
    for (let dy = -r; dy <= r; dy++) for (let dx = -r; dx <= r; dx++) set(cx + dx, cy + dy, dark(Math.max(Math.abs(dx), Math.abs(dy))))
  }

  for (let i = 0; i < size; i++) { set(6, i, i % 2 === 0); set(i, 6, i % 2 === 0) }
  for (const [x, y] of [[3, 3], [size - 4, 3], [3, size - 4]] as const) square(x, y, 4, d => d !== 2 && d !== 4)
  const at = centers(version)
  const last = at.length - 1
  at.forEach((x, i) => { at.forEach((y, j) => {
    if (!(i === 0 && j === 0) && !(i === 0 && j === last) && !(i === last && j === 0)) square(x, y, 2, d => d !== 1)
  }) })
  const format = (mask: number): void => {
    const info = 1 << 3 | mask // рівень L має код 01
    let rem = info
    for (let i = 0; i < 10; i++) rem = rem << 1 ^ (rem >> 9) * 0x537
    const bits = (info << 10 | rem) ^ 0x5412
    const bit = (i: number): boolean => (bits >> i & 1) === 1
    for (let i = 0; i < 6; i++) set(8, i, bit(i))
    set(8, 7, bit(6)); set(8, 8, bit(7)); set(7, 8, bit(8))
    for (let i = 9; i < 15; i++) set(14 - i, 8, bit(i))
    for (let i = 0; i < 8; i++) set(size - 1 - i, 8, bit(i))
    for (let i = 8; i < 15; i++) set(8, size - 15 + i, bit(i))
    set(8, size - 8, true)
  }
  format(0)
  if (version >= 7) {
    let rem = version
    for (let i = 0; i < 12; i++) rem = rem << 1 ^ (rem >> 11) * 0x1f25
    const bits = version << 12 | rem
    for (let i = 0; i < 18; i++) {
      const [a, b] = [size - 11 + i % 3, Math.floor(i / 3)]
      set(a, b, (bits >> i & 1) === 1)
      set(b, a, (bits >> i & 1) === 1)
    }
  }

  // Дані йдуть змійкою парами стовпців справа наліво.
  let i = 0
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5
    for (let step = 0; step < size; step++) {
      for (const x of [right, right - 1]) {
        const y = (right + 1 & 2) === 0 ? size - 1 - step : step
        if (fixed[y]![x]!) continue
        grid[y]![x] = i < words.length * 8 && (words[i >> 3]! >> 7 - (i & 7) & 1) === 1
        i++
      }
    }
  }

  const masked = (mask: number): boolean[][] => {
    format(mask)
    return grid.map((row, y) => row.map((dark, x) => dark !== (!fixed[y]![x]! && MASKS[mask]!(x, y))))
  }
  let best = masked(0)
  let least = penalty(best)
  for (let m = 1; m < 8; m++) {
    const next = masked(m)
    const p = penalty(next)
    if (p < least) [best, least] = [next, p]
  }
  return best
}

function pack (data: Uint8Array, version: number, room: number): Uint8Array {
  const out = new Uint8Array(room)
  let at = 0
  const put = (value: number, bits: number): void => {
    for (let i = bits - 1; i >= 0; i--, at++) out[at >> 3]! |= (value >> i & 1) << 7 - (at & 7)
  }
  put(4, 4)
  put(data.length, version < 10 ? 8 : 16)
  for (const b of data) put(b, 8)
  at = Math.min(at + 4, room * 8)
  for (let i = Math.ceil(at / 8), pad = 0xec; i < room; i++, pad ^= 0xec ^ 0x11) out[i] = pad
  return out
}

function interleave (data: Uint8Array, version: number): Uint8Array {
  const count = BLOCKS[version - 1]!
  const check = CHECK[version - 1]!
  const total = capacity(version)
  const long = total % count // стільки блоків на байт довші
  const base = Math.floor(total / count) - check
  const blocks: Uint8Array[] = []
  for (let i = 0, from = 0; i < count; i++) {
    const n = base + (i >= count - long ? 1 : 0)
    blocks.push(data.subarray(from, from += n))
  }
  const checks = blocks.map(b => remainder(b, check))
  const out: number[] = []
  for (let i = 0; i <= base; i++) for (const b of blocks) if (i < b.length) out.push(b[i]!)
  for (let i = 0; i < check; i++) for (const c of checks) out.push(c[i]!)
  return Uint8Array.from(out)
}

/** Що менше, то легше камері прочитати. */
function penalty (g: boolean[][]): number {
  const size = g.length
  let total = 0
  let dark = 0
  const lines = [...g, ...g.map((_, x) => g.map(row => row[x]!))]
  for (const line of lines) {
    let run = 0
    for (let i = 0; i < size; i++) {
      run = i > 0 && line[i] === line[i - 1] ? run + 1 : 1
      if (run === 5) total += 3
      else if (run > 5) total++
    }
    const s = line.map(d => d ? '1' : '0').join('')
    for (const finder of ['00001011101', '10111010000']) {
      for (let i = s.indexOf(finder); i >= 0; i = s.indexOf(finder, i + 1)) total += 40
    }
  }
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      if (g[y]![x]!) dark++
      if (x > 0 && y > 0 && g[y]![x] === g[y]![x - 1] && g[y]![x] === g[y - 1]![x] && g[y]![x] === g[y - 1]![x - 1]) total += 3
    }
  }
  return total + Math.floor(Math.abs(dark / size / size * 20 - 10)) * 10
}
