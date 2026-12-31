// Які файли потрапляють на сайт, коли людина публікує теку з браузера. Чиста логіка, без DOM.

export const MAX_FILES = 2000
export const MAX_BYTES = 32 << 20 // SITE-5

/** Та сама таблиця, що й у holdfastd: браузери й системи називають типи по-різному. */
const TYPES = new Map(Object.entries({
  html: 'text/html', htm: 'text/html', css: 'text/css', js: 'text/javascript', mjs: 'text/javascript',
  json: 'application/json', map: 'application/json', webmanifest: 'application/manifest+json',
  txt: 'text/plain', md: 'text/plain', xml: 'application/xml', csv: 'text/csv', pdf: 'application/pdf',
  svg: 'image/svg+xml', png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', gif: 'image/gif',
  webp: 'image/webp', avif: 'image/avif', ico: 'image/x-icon', wasm: 'application/wasm',
  woff: 'font/woff', woff2: 'font/woff2', ttf: 'font/ttf', otf: 'font/otf',
  mp3: 'audio/mpeg', ogg: 'audio/ogg', wav: 'audio/wav', mp4: 'video/mp4', webm: 'video/webm'
}))

export const typeOf = (path: string): string => TYPES.get(/\.([^./]+)$/.exec(path)?.[1]?.toLowerCase() ?? '') ?? 'application/octet-stream'

export interface Picked { name: string, size: number, /** Шлях разом із назвою вибраної теки. */ webkitRelativePath?: string }

export type Plan<F> =
  | { files: Array<{ path: string, type: string, file: F }>, bytes: number, hidden: number }
  | { problem: 'empty' | 'no_index' | 'many' | 'large' }

/**
 * Готує вибране до публікації. Приховані файли, наприклад .env і .git, не публікує ніколи:
 * сайт бачать усі, а стерти з нього нічого не можна (OP-7).
 */
export function plan<F extends Picked> (picked: F[]): Plan<F> {
  const all = picked.map(file => ({ file, path: file.webkitRelativePath?.replace(/^[^/]*\//, '') || file.name }))
  const files = all.filter(({ path }) => !path.split('/').some(part => part.startsWith('.')))
    .map(({ file, path }) => ({ file, path: path.normalize('NFC'), type: typeOf(path) }))
  if (files.length === 0) return { problem: 'empty' }
  // Одна сторінка з будь-якою назвою це теж сайт.
  const pages = files.filter(f => f.type === 'text/html')
  if (!files.some(f => f.path === 'index.html')) {
    if (pages.length !== 1 || pages[0]!.path.includes('/')) return { problem: 'no_index' }
    pages[0]!.path = 'index.html'
  }
  const bytes = files.reduce((n, { file }) => n + file.size, 0)
  if (files.length > MAX_FILES) return { problem: 'many' }
  if (bytes > MAX_BYTES) return { problem: 'large' }
  return { files, bytes, hidden: all.length - files.length }
}
