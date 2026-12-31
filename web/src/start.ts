// Перший хост для людини, яка ще не відкривала жодного чату чи сайту (HOST-7e).
import { type CreateOptions, type Holdfast, HoldfastError } from 'holdfast-sdk'

/** Створює простір. Якщо знайомих хостів немає або вони не дають місця, питає той, який назвала сторінка. */
export async function create (client: Holdfast, options: CreateOptions = {}): Promise<string> {
  try {
    return await client.create(options)
  } catch (err) {
    if (!(err instanceof HoldfastError) || !['no_hosts', 'no_space'].includes(err.code) || !await meetStart(client)) throw err
    return await client.create(options)
  }
}

async function meetStart (client: Holdfast): Promise<boolean> {
  try {
    const answer = await fetch('./start.txt', { cache: 'no-cache' })
    if (!answer.ok) return false // сторінку виклали без першого хоста
    return (await client.meet((await answer.text()).trim())).length > 0
  } catch {
    return false
  }
}
