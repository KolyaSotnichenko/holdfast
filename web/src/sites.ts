// Публікація сайту кнопкою (SITE-11). Сайт це звичайний простір людини, тож ключ до нього
// той самий, що й до чатів, і лежить у цьому браузері.
import { type Holdfast, HoldfastError, type SiteView } from 'holdfast-sdk'
import { h, share } from './dom.ts'
import { isApp, publicUrl } from './native.ts'
import { type Picked, plan, type Plan } from './files.ts'
import { act, backButton, errorLine, onLeave, page, qrImage, show } from './screen.ts'
import { create } from './start.ts'
import { copiesText, plural } from './words.ts'

const KEY = 'site:'

/** Свої сайти: простір і назва. */
export const sites = {
  title: (space: string): string | null => localStorage.getItem(KEY + space),
  save (space: string, title: string): void { localStorage.setItem(KEY + space, title) }
}

const sizeText = (n: number): string => n < 1e6 ? `${Math.max(1, Math.round(n / 1e3))} КБ` : `${(n / 1e6).toFixed(1).replace('.', ',')} МБ`

const PROBLEMS = {
  empty: 'Тут немає файлів, які можна опублікувати.',
  no_index: 'Не бачу головної сторінки. Назвіть її index.html і покладіть просто в теку сайту.',
  many: 'Забагато файлів: на сайті їх може бути до 2000.',
  large: 'Сайт завеликий: усі файли разом мають займати до 32 МіБ.'
}

async function titleOf (file: File): Promise<string> {
  const title = new DOMParser().parseFromString(await file.text(), 'text/html').title.trim()
  return title.slice(0, 60) || 'Сайт без назви'
}

/** Екран публікації. Із space публікує нову версію наявного сайту. */
export function showPublish (client: Holdfast, home: () => void, space?: string): void {
  let ready: Extract<Plan<File>, { files: unknown }> | undefined
  const chosen = h('p', {})
  chosen.setAttribute('role', 'status')
  const error = errorLine()
  const go = h('button', { className: 'button main', type: 'button', disabled: true }, 'Опублікувати')
  const take = (files: Picked[]): void => {
    if (files.length === 0) return
    const got = plan(files as File[])
    ready = 'files' in got ? got : undefined
    go.disabled = ready === undefined
    error.textContent = 'problem' in got ? PROBLEMS[got.problem] : ''
    chosen.textContent = 'problem' in got ? '' : `Вибрано ${plural(got.files.length, 'файл', 'файли', 'файлів')}, ${sizeText(got.bytes)}.` +
      (got.hidden > 0 ? ` Приховані файли пропущено: ${got.hidden}.` : '')
  }
  const picker = (label: string, folder: boolean): HTMLElement | false => {
    const input = h('input', { type: 'file', multiple: true, className: 'file' })
    if (folder && !('webkitdirectory' in input)) return false
    if (folder) input.webkitdirectory = true
    input.onchange = () => { take([...input.files ?? []]) }
    return h('label', { className: 'button' }, label, input)
  }
  go.onclick = () => {
    void act(go, error, async () => {
      const files = await Promise.all(ready!.files.map(async f => ({ path: f.path, type: f.type, data: new Uint8Array(await f.file.arrayBuffer()) })))
        .catch(() => { throw new HoldfastError('the files changed, pick them again', 'files') })
      const title = await titleOf(ready!.files.find(f => f.path === 'index.html')!.file)
      // Після невдалої спроби продовжуємо з тим самим простором, а не створюємо ще один.
      space ??= await create(client, { private: false })
      sites.save(space, title)
      const changed = await client.publishSite(space, files)
      showSite(client, home, space, changed ? '' : 'Змін немає: ця версія вже опублікована.')
    })
  }
  show(...page(space === undefined ? 'Опублікувати сайт' : 'Нова версія сайту',
    backButton('Назад', () => { space === undefined ? home() : showSite(client, home, space) }),
    h('p', {}, 'Виберіть теку з готовим сайтом. Головна сторінка має називатися index.html. Якщо сторінка лише одна, виберіть її файл.'),
    h('div', { className: 'row' }, picker('Вибрати теку', true), picker('Вибрати файли', false)),
    chosen,
    h('p', { className: 'notice' }, 'Сайт побачить кожен, хто має посилання. Стерти опубліковане з усіх копій не можна, тому не кладіть туди особистого.'),
    error, h('div', { className: 'row' }, go)))
}

/** Свій сайт: посилання, стан копій і нова версія. */
export function showSite (client: Holdfast, home: () => void, space: string, note = ''): void {
  const status = h('p', {}, 'Готую…')
  status.setAttribute('role', 'status')
  const few = h('p', { className: 'notice', hidden: true })
  const link = h('div', { className: 'form' })
  const error = errorLine()
  const renew = h('button', { className: 'button', type: 'button', disabled: true, onclick: () => { showPublish(client, home, space) } }, 'Опублікувати нову версію')
  show(...page(sites.title(space) ?? 'Сайт', backButton('Назад', home), note !== '' ? h('p', {}, note) : h('span', { hidden: true }), status, few, link, error,
    h('section', {}, h('div', { className: 'row' }, renew),
      h('p', { className: 'hint' }, `Оновити сайт можна лише ${isApp ? 'на цьому пристрої' : 'з цього браузера'}: ключ до нього лежить тут, копії немає.`))))

  let most = 0
  let linked = false
  const draw = (v: SiteView): void => {
    most = Math.max(most, v.unsaved)
    renew.disabled = !v.ready
    status.textContent = v.refused === 'QUOTA' && v.unsaved > 0
      ? 'На хості закінчилося місце для вашого сайту. Решту файлів він не прийняв.'
      : v.unsaved > 0
        ? `Надсилаю на хости: ${Math.floor((1 - v.unsaved / most) * 100)} %. Не закривайте сторінку.${v.online ? '' : ' Чекаю на зв\'язок.'}`
        : v.version === '' ? (v.ready ? 'Сайту ще немає.' : 'Шукаю хости…')
          : `Опубліковано${v.copies > 0 ? `, ${copiesText(v.copies)}` : ''}.`
    // Чесно кажемо, скільки втрат сайт переживе (D-42).
    few.hidden = v.unsaved > 0 || v.version === '' || v.hosts.length > 1
    few.textContent = 'Копія поки лише одна. Якщо цей комп\'ютер вимкнуть, сайт не відкриється, доки той не повернеться.'
    if (linked || v.version === '' || v.unsaved > 0) return
    linked = true
    client.invite(space).then(code => {
      const url = publicUrl('site.html', code)
      const open = h('a', { className: 'button', href: `./site.html#${code}`, ...(isApp ? {} : { target: '_blank', rel: 'noopener' }) }, 'Відкрити')
      link.replaceChildren(qrImage(url), h('div', { className: 'row' },
        h('button', { className: 'button main', type: 'button', onclick: () => { void share(url) } }, 'Поділитися посиланням'), open))
    }, () => { linked = false })
  }
  onLeave(client.subscribeSite(space, draw, err => { error.textContent = err.message }))
}
