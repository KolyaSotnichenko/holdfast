// Дрібні помічники для DOM. Чужий текст потрапляє на сторінку лише як текстовий вузол.

import { canShare, isApp, native } from './native.ts'

type Child = Node | string | undefined | false

export function h<K extends keyof HTMLElementTagNameMap> (
  tag: K, props: Partial<HTMLElementTagNameMap[K]> = {}, ...children: Child[]
): HTMLElementTagNameMap[K] {
  const el = Object.assign(document.createElement(tag), props)
  el.append(...children.filter(c => c !== undefined && c !== false))
  return el
}

const ICONS = {
  back: 'M15 5l-7 7 7 7',
  info: 'M12 11v6M12 7.5v.01M3 12a9 9 0 1 0 18 0a9 9 0 1 0-18 0',
  gear: 'M4 7h9M17 7h3M4 17h3M11 17h9M13 7a2 2 0 1 0 4 0a2 2 0 1 0-4 0M7 17a2 2 0 1 0 4 0a2 2 0 1 0-4 0',
  invite: 'M5 8a4 4 0 1 0 8 0a4 4 0 1 0-8 0M2 20a7 7 0 0 1 14 0M19 8v6M16 11h6',
  send: 'M12 19V5M6 11l6-6 6 6'
}

export function iconButton (icon: keyof typeof ICONS, label: string, onclick: () => void): HTMLButtonElement {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('aria-hidden', 'true')
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path')
  path.setAttribute('d', ICONS[icon])
  svg.append(path)
  const b = h('button', { className: 'icon', type: 'button', title: label, onclick }, svg)
  b.setAttribute('aria-label', label)
  return b
}

export function toast (text: string): void {
  document.querySelector('.toast')?.remove()
  const el = h('div', { className: 'toast' }, text)
  el.setAttribute('role', 'status')
  document.body.append(el)
  setTimeout(() => { el.remove() }, 2500)
}

export async function copy (text: string): Promise<void> {
  try {
    await (isApp ? native('copy', { text }) : navigator.clipboard.writeText(text))
    toast('Скопійовано')
  } catch {
    toast('Не вдалося скопіювати. Виділіть текст і скопіюйте вручну.')
  }
}

export async function share (text: string): Promise<void> {
  if (isApp && !canShare) { await native('share', { text }); return }
  if (navigator.share === undefined) { await copy(text); return }
  try {
    await navigator.share(text.startsWith('https://') ? { url: text } : { text })
  } catch (err) {
    if ((err as Error).name !== 'AbortError') await copy(text)
  }
}

/**
 * Воркер, який гине разом зі сторінкою. Safari і WKWebView тримають сторінку, з якої пішли,
 * готовою до повернення, і її воркер далі займав би сховище: наступна сторінка вирішила б, що
 * чат відкрито в іншій вкладці. Коли до такої сторінки повернулися, вона починає спочатку.
 */
export function pageWorker (url: string): Worker {
  const worker = new Worker(url)
  addEventListener('pagehide', () => { worker.terminate() })
  addEventListener('pageshow', e => { if (e.persisted) location.reload() })
  return worker
}
