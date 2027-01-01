// «Поділитися місцем» (GUI-6…GUI-10): згода, стан і одна кнопка, щоб вимкнути.
import { h } from './dom.ts'
import { native, type Sharing } from './native.ts'
import { act, backButton, confirmed, errorLine, explain, onLeave, page, show } from './screen.ts'
import { plural } from './words.ts'

const SIZES = [2, 10, 50]
const GB = 1e9
const REFRESH = 5_000

export const gigabytes = (n: number): string =>
  n < 1e6 ? `${Math.ceil(n / 1e3)} КБ` : n < GB ? `${Math.round(n / 1e6)} МБ` : `${(n / GB).toFixed(n % GB === 0 ? 0 : 1).replace('.', ',')} ГБ`

/** Рядок на головному екрані. */
export function sharingRow (home: () => void): HTMLElement {
  const text = h('span', {}, '')
  const row = h('button', { className: 'chat', type: 'button', onclick: () => { showSharing(home) } }, h('b', {}, 'Поділитися місцем'), text)
  native('share.status', {}).then(s => {
    text.textContent = s.error !== undefined ? 'Не працює. Натисніть, щоб побачити чому'
      : s.on ? `Увімкнено, до ${gigabytes(s.total)}` : s.ending ? 'Вимкнено, віддаю копії' : 'Вимкнено'
  }, err => { text.textContent = explain(err) })
  return row
}

export function showSharing (home: () => void): void {
  const body = h('section', {}, h('p', {}, 'Дивлюся…'))
  const error = errorLine()
  let shown = ''
  const draw = (s: Sharing): void => {
    // Кнопки не перемальовуємо без потреби: людина могла саме на них натискати.
    const kind = s.error !== undefined ? 'broken' : s.on ? 'on' : s.ending ? 'ending' : 'off'
    if (kind !== shown) {
      shown = kind
      body.replaceChildren(...{ off, on, ending, broken }[kind](s))
    }
    const state = body.querySelector('[role=status]')
    if (state !== null) state.textContent = describe(s)
  }
  const change = (button: HTMLButtonElement, f: () => Promise<Sharing>): void => {
    void act(button, error, async () => { draw(await f()) })
  }
  const erase = (label: string): HTMLElement => confirmed(label, 'Точно стерти?', error, async () => { draw(await native('share.off', { erase: true })) })
  const stop = (): HTMLElement => {
    const b = h('button', { className: 'button', type: 'button' }, 'Вимкнути')
    b.onclick = () => { change(b, async () => await native('share.off', { erase: false })) }
    return b
  }
  const status = (): HTMLElement => {
    const p = h('p', {})
    p.setAttribute('role', 'status')
    return p
  }

  function off (s: Sharing): Node[] {
    const choice = SIZES.map((gb, i) => {
      const input = h('input', { type: 'radio', name: 'size', value: String(gb), checked: i === 0, onchange: () => { label() } })
      return { input, row: h('label', { className: 'check' }, input, `${gb} ГБ`) }
    })
    const size = (): number => Number(choice.find(c => c.input.checked)!.input.value)
    const go = h('button', { className: 'button main', type: 'button' })
    const label = (): void => { go.textContent = `Погоджуюся поділитися, до ${size()} ГБ` }
    label()
    go.onclick = () => { change(go, async () => await native('share.on', { total: size() * GB })) }
    return [
      h('p', {}, 'Віддайте частину диска мережі, і ваші нові чати й сайти матимуть ще одну копію, на цьому комп\'ютері.'),
      h('h2', {}, 'На що ви погоджуєтеся'),
      h('ul', { className: 'terms' },
        h('li', {}, 'Тут лежатимуть дані інших людей, насамперед тих, із ким у вас спільні чати чи сайти. Звичайні чати зашифровані, і прочитати їх ви не зможете. Сайти й відкриті чати не зашифровані.'),
        h('li', {}, 'Ці люди бачитимуть адресу вашого інтернет-з\'єднання.'),
        h('li', {}, 'Витрачатимуться місце на диску, інтернет і трохи батареї. Застосунок попросить ваш роутер відкрити один порт.'),
        h('li', {}, 'Holdfast запускатиметься разом із комп\'ютером. Поки комп\'ютер спить, копії на ньому недоступні.'),
        h('li', {}, 'Вимкнути це можна будь-коли однією кнопкою.')),
      h('h2', {}, 'Скільки віддати іншим'), ...choice.map(c => c.row),
      h('p', { className: 'hint' }, `Вільно на диску ${gigabytes(s.free)}. Копії ваших власних чатів і сайтів сюди не рахуються, для них межа така сама.`),
      h('div', { className: 'row' }, go)]
  }
  function on (): Node[] {
    return [status(), h('div', { className: 'row' }, stop()),
      h('p', { className: 'hint' }, 'Після вимкнення комп\'ютер ще добу віддає копії, щоб інші встигли їх забрати, а потім стирає.')]
  }
  function ending (): Node[] {
    const again = h('button', { className: 'button', type: 'button' }, 'Увімкнути знову')
    again.onclick = () => { change(again, async () => { const s = await native('share.status', {}); return await native('share.on', { total: s.total }) }) }
    return [status(), h('div', { className: 'row' }, again, erase('Стерти зараз')),
      h('p', { className: 'hint' }, 'Якщо стерти зараз, хтось може втратити свою останню копію.')]
  }
  function broken (s: Sharing): Node[] {
    return [h('p', {}, 'Місцем поділитися не вийшло: хост на цьому комп\'ютері не працює. Перезапустіть застосунок. Якщо не допоможе, зітріть копії й увімкніть знову.'),
      h('p', { className: 'hint' }, s.error!), h('div', { className: 'row' }, erase('Стерти копії'))]
  }

  show(...page('Поділитися місцем', backButton('Назад', home), body, error))
  const refresh = (): void => { native('share.status', {}).then(draw, err => { error.textContent = explain(err) }) }
  refresh()
  const timer = setInterval(refresh, REFRESH)
  onLeave(() => { clearInterval(timer) })
}

function describe (s: Sharing): string {
  const holds = s.spaces === 0 ? 'Копій тут поки немає.' : `Тут ${plural(s.spaces, 'копія', 'копії', 'копій')}, разом ${gigabytes(s.used)}.`
  if (!s.on) return `Вимкнено. ${holds} Комп'ютер віддаватиме їх ще добу, доки застосунок відкрито, а потім зітре.`
  return `Увімкнено, до ${gigabytes(s.total)}. Місце отримали: ${plural(s.people, 'людина', 'людини', 'людей')}. ${holds} ` + (s.public
    ? 'Комп\'ютер видно з інтернету.'
    : 'Схоже, з інтернету ваш комп\'ютер не видно: роутер не відкрив порт. Копії все одно працюють. Попросити тут місце зможуть ті, хто має з вами спільний чат або сайт: їхнє прохання передасть інший хост.')
}
