// Перший хост для людини, яка ще не відкривала жодного чату чи сайту (HOST-7e).
import { canShare, native, startUrl } from './native.ts'
import { type CreateOptions, type Holdfast, HoldfastError } from 'holdfast-sdk'

/** Створює простір. Якщо знайомих хостів немає або вони не дають місця, питає той, який назвала сторінка. */
export async function create (client: Holdfast, options: CreateOptions = {}): Promise<string> {
  if (options.hosts === undefined) options = { ...options, extra: await own(client) }
  try {
    return await client.create(options)
  } catch (err) {
    if (!(err instanceof HoldfastError) || !['no_hosts', 'no_space'].includes(err.code) || !await meetStart(client)) throw err
    return await client.create(options)
  }
}

/** Доки людина ділиться місцем, її нові дані мають копію і на її комп'ютері (GUI-9). */
async function own (client: Holdfast): Promise<string[]> {
  if (!canShare || !(await native('share.status', {})).on) return []
  return [await native('share.code', { owner: client.user })]
}

async function meetStart (client: Holdfast): Promise<boolean> {
  try {
    const answer = await fetch(startUrl, { cache: 'no-cache' })
    if (!answer.ok) return false // сторінку виклали без першого хоста
    return (await client.meet((await answer.text()).trim())).length > 0
  } catch {
    return false
  }
}
