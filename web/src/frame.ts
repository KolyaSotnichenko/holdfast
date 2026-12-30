// Працює всередині iframe із sandbox, де немає ані ключів, ані сховища (SITE-6). Отримує
// файли сайту від переглядача й показує сторінку: адреси файлів стають адресами blob.
import { pageOf, resolve, rewriteCss, rewriteModule, rewriteSrcset } from './assets.ts'
import type { FromFrame, ToFrame } from './site-protocol.ts'

const tell = (m: FromFrame): void => { parent.postMessage(m, '*') }

addEventListener('message', function start ({ source, data }: MessageEvent<ToFrame>) {
  if (source !== parent) return
  removeEventListener('message', start)
  void open(data)
})

async function open ({ files, page, fragment }: ToFrame): Promise<void> {
  const urls = new Map<string, string>()
  const texts = new Map<string, string>()
  await Promise.all([...files].map(async ([path, blob]) => {
    if (/^text\/(css|javascript)$/.test(blob.type)) texts.set(path, await blob.text())
  }))
  const making = new Set<string>()

  /** Адреса blob для файлу. Файли, які посилаються на себе по колу, лишаються як є. */
  function urlOf (path: string): string | undefined {
    const known = urls.get(path)
    if (known !== undefined) return known
    const blob = files.get(path)
    if (blob === undefined || making.has(path)) return undefined
    making.add(path)
    const text = texts.get(path)
    const swap = swapFrom(path)
    const ready = text === undefined ? blob : new Blob([blob.type === 'text/css' ? rewriteCss(text, swap) : rewriteModule(text, swap)], { type: blob.type })
    making.delete(path)
    const url = URL.createObjectURL(ready)
    urls.set(path, url)
    return url
  }
  const swapFrom = (from: string) => (ref: string): string | undefined => {
    const to = ref.startsWith('#') ? undefined : resolve(ref, from)
    return to === undefined ? undefined : urlOf(to.path)
  }

  const doc = new DOMParser().parseFromString(await files.get(page)!.text(), 'text/html')
  const base = resolve(doc.querySelector('base[href]')?.getAttribute('href') ?? '', page)?.path ?? page
  const swap = swapFrom(base)
  const isPage = (path: string): boolean => files.has(path)

  function fix (el: Element): void {
    const change = (name: string, f: (v: string) => string | undefined): void => {
      const old = el.getAttribute(name)
      const next = old === null ? undefined : f(old)
      if (next !== undefined && next !== old) el.setAttribute(name, next)
    }
    if (el.matches('script')) return
    if (!el.matches('a, area')) for (const name of ['src', 'href', 'poster', 'data']) change(name, swap)
    change('srcset', v => rewriteSrcset(v, swap))
    change('style', v => rewriteCss(v, swap))
    if (el.matches('style')) {
      const css = rewriteCss(el.textContent ?? '', swap)
      if (css !== el.textContent) el.textContent = css
    }
  }

  // Ці теги керували б адресами або політикою всередині рамки.
  for (const el of doc.querySelectorAll('base, meta[http-equiv], link[rel~=preload], link[rel~=modulepreload], link[rel~=manifest]')) el.remove()
  doc.querySelectorAll('*').forEach(fix)
  for (const el of doc.querySelectorAll('script')) {
    const isModule = el.type === 'module'
    if (!isModule && !/^$|javascript/.test(el.type)) continue
    const src = el.getAttribute('src')
    if (src !== null) {
      const url = swap(src)
      if (url !== undefined) el.src = url
    } else {
      // Вбудований код політика не пускає, а такий самий у blob пускає.
      const code = isModule ? rewriteModule(el.text, swap) : el.text
      el.text = ''
      el.src = URL.createObjectURL(new Blob([code], { type: 'text/javascript' }))
    }
    el.removeAttribute('integrity')
    el.removeAttribute('crossorigin')
  }

  document.open()
  // Обробники треба додати після open: воно прибирає всі попередні.
  addEventListener('click', e => {
    const a = e.composedPath().find((n): n is Element => n instanceof Element && n.matches('a[href], area[href]'))
    const href = a?.getAttribute('href')
    if (a === undefined || href == null || e.defaultPrevented) return
    if (href.startsWith('#')) {
      e.preventDefault()
      show(decodeURIComponent(href.slice(1)))
      return
    }
    const to = resolve(href, base)
    if (to === undefined) {
      // Чужа адреса лише в новій вкладці, без звідки прийшли.
      a.setAttribute('target', '_blank')
      a.setAttribute('rel', 'noopener noreferrer')
      return
    }
    e.preventDefault()
    const file = pageOf(to.path, isPage)
    if (file === undefined || files.get(file)!.type === 'text/html') tell({ go: { path: to.path, fragment: to.fragment } })
    else {
      const save = Object.assign(document.createElement('a'), { href: URL.createObjectURL(files.get(file)!), download: file.split('/').at(-1) })
      save.click()
    }
  })
  // Надсилати форму нікуди. Без цього замість сторінки з'явилася б помилка браузера.
  addEventListener('submit', e => { e.preventDefault() })
  addEventListener('load', () => {
    if (fragment !== '') show(fragment)
    tell({ title: document.title })
  })
  // Картинки й стилі, які додає сам сайт під час роботи.
  new MutationObserver(list => {
    for (const { type, target, addedNodes } of list) {
      if (type === 'attributes') fix(target as Element)
      for (const n of addedNodes) if (n instanceof Element) [n, ...n.querySelectorAll('*')].forEach(fix)
    }
  }).observe(document, { subtree: true, childList: true, attributes: true, attributeFilter: ['src', 'href', 'poster', 'srcset', 'style'] })
  const native = window.fetch
  window.fetch = async (input, init) => {
    const to = typeof input === 'string' || input instanceof URL ? resolve(String(input), base) : undefined
    const file = to === undefined ? undefined : files.get(to.path)
    if (to === undefined) return await native(input, init)
    return file !== undefined ? new Response(file, { headers: { 'content-type': file.type } }) : new Response(null, { status: 404 })
  }
  document.write(`${doc.doctype !== null ? '<!doctype html>' : ''}${doc.documentElement.outerHTML}`)
  document.close()
  tell({ shown: true })
}

function show (id: string): void {
  if (id === '' || id === 'top') scrollTo(0, 0)
  else (document.getElementById(id) ?? document.getElementsByName(id)[0])?.scrollIntoView()
}
