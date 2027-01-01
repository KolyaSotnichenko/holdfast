// «Тримати копії моїх чатів і сайтів» на телефоні (GUI-11…GUI-14): згода, список і вимкнення.
// Самі копії тримає помічник, якого запускає Android (LC-9). Сторінка лише каже йому, що тримати.
import type { Holdfast } from 'holdfast-sdk'
import { h } from './dom.ts'
import { bytes, canKeep, type Copies, native, type Planned } from './native.ts'
import { act, backButton, errorLine, explain, onLeave, page, show } from './screen.ts'
import { gigabytes } from './sharing.ts'
import { order, type Kept } from './plan.ts'
import { plural } from './words.ts'

const KEY = 'copies'
const SIZES = [100, 250]
const MB = 1e6
const REFRESH = 5_000
const NAME = 'Тримати копії моїх чатів і сайтів'

const load = (): Record<string, Kept> => JSON.parse(localStorage.getItem(KEY) ?? '{}') as Record<string, Kept>
const save = (all: Record<string, Kept>): void => { localStorage.setItem(KEY, JSON.stringify(all)) }

/** Запам'ятовує, що людина користувалася простором. */
export function used (space: string, more: Partial<Kept> = {}): void {
  if (!canKeep) return
  const all = load()
  all[space] = { link: '', title: '', ...all[space], ...more, used: Date.now() }
  save(all)
}

async function push (): Promise<Copies> {
  return await native('copies.plan', { spaces: order(load()).map(([, k]): Planned => ({ link: k.link, ...(k.proof !== undefined ? { proofs: [k.proof] } : {}) })) })
}

/** Сайт відкрито в переглядачі. Він публічний, тож доведення не треба. */
export async function keepSite (space: string, link: string, title: string): Promise<void> {
  if (!canKeep) return
  used(space, { link, title })
  if ((await native('copies.status', {})).on) await push()
}

/** Оновлює посилання й доведення всіх просторів застосунку й передає список помічникові. */
export async function keepAll (client: Holdfast, title: (space: string) => string): Promise<void> {
  if (!canKeep) return
  const { on, seed } = await native('copies.status', {})
  if (!on) return
  const fresh = new Map<string, Partial<Kept>>()
  for (const space of client.spaces) {
    try {
      fresh.set(space, { link: await client.invite(space), proof: await client.access(space, bytes(seed)) })
    } catch {
      // Простір ще не завантажився. Візьмемо його наступного разу.
    }
  }
  const all = load()
  for (const space of client.spaces) all[space] = { link: '', used: 0, ...all[space], ...fresh.get(space), title: title(space) }
  save(all)
  await push()
}

/** Рядок на головному екрані. Порожній, якщо помічника для цього телефона немає. */
export function copiesRow (client: Holdfast, title: (space: string) => string, home: () => void): HTMLElement {
  const text = h('span', {}, '')
  const row = h('section', { hidden: true }, h('h2', {}, 'Цей телефон'),
    h('button', { className: 'chat', type: 'button', onclick: () => { showCopies(client, title, home) } }, h('b', {}, NAME), text))
  native('copies.status', {}).then(s => {
    row.hidden = !s.supported
    text.textContent = !s.on ? 'Вимкнено' : s.error !== undefined ? 'Не працює. Натисніть, щоб побачити чому' : `Увімкнено, до ${gigabytes(s.limit)}`
  }, () => {})
  return row
}

function showCopies (client: Holdfast, title: (space: string) => string, home: () => void): void {
  const body = h('section', {}, h('p', {}, 'Дивлюся…'))
  const error = errorLine()
  let shown = ''
  const draw = (s: Copies): void => {
    // Кнопки не перемальовуємо без потреби: людина могла саме на них натискати.
    const kept = load()
    const kind = JSON.stringify([s.on, s.spaces, Object.keys(kept).filter(id => kept[id]!.off === true)])
    if (kind !== shown) {
      shown = kind
      body.replaceChildren(...(s.on ? on(s, kept) : off()))
    }
    const state = body.querySelector('[role=status]')
    if (state !== null) state.textContent = describe(s)
  }

  function off (): Node[] {
    const choice = SIZES.map((mb, i) => {
      const input = h('input', { type: 'radio', name: 'size', value: String(mb), checked: i === 0, onchange: () => { label() } })
      return { input, row: h('label', { className: 'check' }, input, `${mb} МБ`) }
    })
    const size = (): number => Number(choice.find(c => c.input.checked)!.input.value)
    const go = h('button', { className: 'button main', type: 'button' })
    const label = (): void => { go.textContent = `Погоджуюся тримати копії, до ${size()} МБ` }
    label()
    go.onclick = () => {
      void act(go, error, async () => {
        draw(await native('copies.on', { limit: size() * MB }))
        await keepAll(client, title)
        draw(await native('copies.status', {}))
      })
    }
    return [
      h('p', {}, 'Телефон триматиме повні копії чатів і сайтів, які ви на ньому відкрили. Якщо хост утратить дані, телефон їх йому поверне.'),
      h('h2', {}, 'На що ви погоджуєтеся'),
      h('ul', { className: 'terms' },
        h('li', {}, 'На телефоні лежатимуть усі записи цих чатів, зокрема й інших учасників. Звичайні чати зашифровані. Сайти й відкриті чати не зашифровані.'),
        h('li', {}, 'Копії оновлюються лише на зарядці й через Wi-Fi, навіть коли застосунок закрито. Мобільний інтернет не витрачається.'),
        h('li', {}, 'Хости бачитимуть адресу вашого інтернет-з\'єднання, як і тоді, коли ви відкриваєте чат.'),
        h('li', {}, 'Місця для інших людей телефон поки не дає: чатів і сайтів, яких ви не відкривали, тут не буде.'),
        h('li', {}, '«Збережено» ця копія не підтверджує. Вона додаткова.'),
        h('li', {}, 'Вимкнути це можна будь-коли однією кнопкою.')),
      h('h2', {}, 'Скільки місця віддати'), ...choice.map(c => c.row),
      h('div', { className: 'row' }, go)]
  }

  function on (s: Copies, kept: Record<string, Kept>): Node[] {
    const status = h('p', {})
    status.setAttribute('role', 'status')
    const stop = h('button', { className: 'button', type: 'button' }, 'Вимкнути й стерти копії')
    stop.onclick = () => { void act(stop, error, async () => { draw(await native('copies.off', {})) }) }
    const states = { wait: 'ще не отримано', part: 'звіряється з хостами', full: 'повна копія', skip: 'не вмістилося' }
    const turn = (space: string, off: boolean): HTMLElement => {
      const b = h('button', { className: 'button small', type: 'button' }, off ? 'Не тримати' : 'Тримати')
      b.onclick = () => {
        void act(b, error, async () => {
          const all = load()
          if (all[space] !== undefined) all[space] = { ...all[space], off }
          save(all)
          draw(await push())
        })
      }
      return b
    }
    const rows = Object.entries(kept).filter(([, k]) => k.link !== '').sort(([, a], [, b]) => b.used - a.used).map(([space, k]) => {
      const now = s.spaces.find(x => x.id === space)
      const note = k.off === true ? 'не тримаємо' : now === undefined ? states.wait : states[now.state] + (now.bytes > 0 ? `, ${gigabytes(now.bytes)}` : '')
      return h('li', { className: 'kept' }, h('div', {}, h('b', {}, k.title), h('span', {}, note)), turn(space, k.off !== true))
    })
    return [status, h('div', { className: 'row' }, stop),
      h('h2', {}, 'Що тримаємо'),
      rows.length > 0 ? h('ul', { className: 'list' }, ...rows) : h('p', {}, 'Поки нічого. Відкрийте чат або сайт.'),
      h('p', { className: 'hint' }, 'Якщо місця бракує, лишається те, чим ви користувалися останнім часом.')]
  }

  show(...page('Копії на телефоні', backButton('Назад', home), body, error))
  const refresh = (): void => { native('copies.status', {}).then(draw, err => { error.textContent = explain(err) }) }
  refresh()
  const timer = setInterval(refresh, REFRESH)
  onLeave(() => { clearInterval(timer) })
}

function describe (s: Copies): string {
  const full = s.spaces.filter(x => x.state === 'full').length
  const holds = `Повних копій: ${full} з ${plural(s.spaces.length, 'простору', 'просторів', 'просторів')}, разом ${gigabytes(s.bytes)}.`
  if (s.error === 'no_disk') return 'На телефоні замало вільного місця, тому копії не оновлюються. Звільніть щонайменше 2 ГБ.'
  if (s.error !== undefined) return `Помічник зупинився через помилку: ${s.error}. Він спробує ще раз сам.`
  if (s.running) return `Працює зараз. ${holds}`
  if (s.at === 0) return 'Увімкнено. Копії з\'являться, коли телефон буде на зарядці й у Wi-Fi.'
  return `Працював востаннє ${new Date(s.at).toLocaleString('uk', { day: 'numeric', month: 'long', hour: '2-digit', minute: '2-digit' })}. ${holds}`
}
