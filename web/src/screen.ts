// Спільне для екранів застосунку: перехід між ними, дії кнопок і тексти помилок.
import type { HoldfastError } from 'holdfast-sdk'
import { h, iconButton } from './dom.ts'
import { qr } from './qr.ts'

export const root = document.querySelector('#app') as HTMLElement

let leave = (): void => {}

/** Показує новий екран і прибирає попередній. */
export function show (...nodes: Node[]): void {
  leave()
  leave = () => {}
  root.replaceChildren(...nodes)
}

/** Що зробити, коли людина піде з поточного екрана. */
export function onLeave (f: () => void): void { leave = f }

export const page = (title: string, side: HTMLElement | undefined, ...sections: Node[]): Node[] => [
  h('header', { className: 'bar' }, side?.classList.contains('back') === true && side,
    h('div', { className: 'title' }, h('h1', {}, title)),
    side?.classList.contains('back') === false && side),
  h('div', { className: 'page' }, ...sections)
]

export function backButton (label: string, onclick: () => void): HTMLElement {
  const b = iconButton('back', label, onclick)
  b.classList.add('back')
  return b
}

export function explain (err: unknown): string {
  const { code, message } = err as HoldfastError
  switch (code) {
    case 'bad_code': return 'Це не схоже на код або посилання Holdfast. Скопіюйте його повністю.'
    case 'no_browser_address': return 'Хост не приймає браузери. Його власникові треба оновити holdfastd.'
    case 'forbidden': return 'У вас немає на це права.'
    case 'rejected': return 'Правила цього чату не приймають таке повідомлення.'
    case 'too_large': return 'Завелике повідомлення.'
    case 'few_hosts': return 'Хостів менше, ніж треба копій. Спершу додайте інший хост.'
    case 'no_key': return 'Ключ від цього чату ще не дійшов до вас. Зачекайте, доки власник або адмін буде на зв\'язку.'
    case 'foreign_grant': return 'Цей код згоди видано для іншого чату або іншої людини.'
    case 'no_hosts': return 'Не вдалося знайти, де зберегти дані. Перевірте інтернет і спробуйте ще раз. Якщо не допоможе, відкрийте будь-який чат або сайт Holdfast за посиланням.'
    case 'no_space': return 'Жоден знайомий хост зараз не дає місця. Спробуйте пізніше або вставте код згоди від власника хоста.'
    case 'bad_name': return 'Впишіть ім\'я, до 64 байтів.'
    case 'bad_site': return 'Такий сайт опублікувати не можна: назва якогось файлу не підходить або файлів забагато.'
    case 'files': return 'Не вдалося прочитати файли. Виберіть їх ще раз.'
    case 'keys': return 'Сховище ключів цього пристрою не віддає ваших ключів. Нових застосунок не створює, щоб ви не стали іншою людиною. Розблокуйте пристрій, дозвольте доступ і відкрийте застосунок знову.'
    case 'no_disk': return 'На диску замало вільного місця. Виберіть менший розмір або звільніть місце.'
    case 'stopped': return 'Застосунок зупинився. Перезавантажте сторінку.'
  }
  return `Не вдалося: ${message}`
}

/** Виконує дію кнопки й показує помилку в error. */
export async function act (button: HTMLButtonElement, error: HTMLElement, f: () => Promise<void>): Promise<void> {
  button.disabled = true
  error.textContent = ''
  try {
    await f()
  } catch (err) {
    error.textContent = explain(err)
  } finally {
    button.disabled = false
  }
}

export function errorLine (): HTMLElement {
  const el = h('p', { className: 'error' })
  el.setAttribute('role', 'alert')
  return el
}

/** Кнопка, яку треба натиснути двічі: другий дотик підтверджує. */
export function confirmed (label: string, question: string, error: HTMLElement, f: () => Promise<void>): HTMLElement {
  const b = h('button', { className: 'button small bad', type: 'button' }, label)
  b.onclick = () => {
    if (b.textContent === label) { b.textContent = question; setTimeout(() => { b.textContent = label }, 4000); return }
    void act(b, error, f)
  }
  return b
}

/** QR-код завжди темний на світлому: інакше частина камер його не читає. */
export function qrImage (text: string): Element {
  const grid = qr(text)
  const quiet = 4
  const svg = (tag: string, attrs: Record<string, string>): Element => {
    const el = document.createElementNS('http://www.w3.org/2000/svg', tag)
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
    return el
  }
  const side = grid.length + 2 * quiet
  const image = svg('svg', { viewBox: `0 0 ${side} ${side}`, class: 'qr', role: 'img', 'aria-label': 'QR-код із посиланням', 'shape-rendering': 'crispEdges' })
  const dark = grid.flatMap((row, y) => row.map((d, x) => d ? `M${x + quiet} ${y + quiet}h1v1h-1z` : ''))
  image.append(svg('rect', { width: '100%', height: '100%', fill: '#fff' }), svg('path', { d: dark.join(''), fill: '#000' }))
  return image
}
