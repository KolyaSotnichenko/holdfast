// Посилання всередині сайту: який файл мав на увазі автор сторінки. Чиста логіка, без DOM.

const ROOT = 'https://site.invalid/'

const encodePath = (path: string): string => path.split('/').map(encodeURIComponent).join('/')

export interface Target { path: string, fragment: string }

/** Розбирає посилання ref зі сторінки from. undefined означає, що воно веде за межі сайту. */
export function resolve (ref: string, from: string): Target | undefined {
  try {
    const url = new URL(ref.trim(), ROOT + encodePath(from))
    if (url.href !== ROOT && !url.href.startsWith(ROOT)) return undefined
    return { path: decodeURIComponent(url.pathname.slice(1)), fragment: decodeURIComponent(url.hash.slice(1)) }
  } catch {
    return undefined
  }
}

/** Шукає сторінку так, як це роблять вебсервери: тека це її index.html. */
export function pageOf (path: string, has: (path: string) => boolean): string | undefined {
  const dir = path.replace(/\/+$/, '')
  return [path, dir === '' ? 'index.html' : `${dir}/index.html`, `${dir}.html`].find(has)
}

/** Адреса сторінки сайту для рядка браузера: після посилання на простір. */
export const hashOf = (invite: string, { path, fragment }: Target): string =>
  `#${invite}${path === '' || path === 'index.html' ? '' : `/${encodePath(path)}`}${fragment === '' ? '' : `#${encodeURIComponent(fragment)}`}`

export function parseHash (hash: string): { invite: string, target: Target } {
  const [, invite = '', rest = ''] = /^#?([^/#]*)(.*)$/s.exec(hash) ?? []
  return { invite, target: resolve(rest, '') ?? { path: '', fragment: '' } }
}

/** Замінює адреси в CSS. swap повертає undefined, якщо чіпати не треба. */
export function rewriteCss (css: string, swap: (ref: string) => string | undefined): string {
  return css.replace(/\/\*[\s\S]*?\*\/|url\(\s*(?:"([^"]*)"|'([^']*)'|([^"')\s]+))\s*\)|(@import\s+)(?:"([^"]*)"|'([^']*)')/gi,
    (whole, a?: string, b?: string, c?: string, rule?: string, d?: string, e?: string) => {
      const ref = a ?? b ?? c ?? d ?? e
      const next = ref === undefined ? undefined : swap(ref)
      return next === undefined ? whole : `${rule ?? ''}url("${next}")`
    })
}

/** Замінює адреси в import і export … from. swap отримує лише відносні й абсолютні шляхи. */
export function rewriteModule (js: string, swap: (ref: string) => string | undefined): string {
  return js.replace(/(\bfrom\s*|\bimport\s*\(?\s*)(["'])(\.{0,2}\/[^"'\n]*)\2/g, (whole, before: string, quote: string, ref: string) => {
    const next = swap(ref)
    return next === undefined ? whole : `${before}${quote}${next}${quote}`
  })
}

/** Замінює адреси в srcset. */
export function rewriteSrcset (srcset: string, swap: (ref: string) => string | undefined): string {
  return srcset.replace(/(^|,\s+|,(?=\S))\s*([^\s,]\S*[^\s,]|[^\s,])/g, (_, before: string, ref: string) => before + (swap(ref) ?? ref))
}
