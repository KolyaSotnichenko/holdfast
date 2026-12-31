// Спільне для перевірок застосунку на справжніх macOS і Android: хости, чужий сайт, який
// намагається вилізти з рамки, і адреси, які застосунок має прийняти.
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import { buildDaemon, call, Host, work } from '../../web/test/hosts.mjs'

export const HOME = 'https://kolyasotnichenko.github.io/holdfast/'

/** Чужий сайт (T-GUI-4). Пише у свою сторінку, що йому вдалося. Усе має закінчитися «ні». */
const attack = `
const say = (what, ok) => { const p = document.createElement('p'); p.textContent = what + ': ' + (ok ? 'ТАК' : 'ні'); document.body.append(p) }
const soon = p => Promise.race([p.then(() => true, () => false), new Promise(r => setTimeout(r, 3000, false))])
;(async () => {
  const mac = window.webkit?.messageHandlers?.holdfast
  say('міст', mac !== undefined && await soon(mac.postMessage({ method: 'seeds', args: '{}' })))
  let heard = false
  addEventListener('message', e => { if (e.ports.length > 0) heard = true })
  const { port1, port2 } = new MessageChannel()
  port1.onmessage = () => { heard = true }
  parent.postMessage('', '*', [port2])
  port1.postMessage(JSON.stringify({ id: 1, method: 'seeds', args: '{}' }))
  await new Promise(r => setTimeout(r, 1500))
  say('порт', heard)
  say('інтернет', await soon(fetch('https://example.com/', { mode: 'no-cors' })))
  let store = false
  try { store = localStorage !== null } catch {}
  say('сховище', store)
  let page = false
  try { page = parent.document !== null } catch {}
  say('сторінка', page)
  try { top.location.href = 'https://example.com/' } catch {}
  open('https://example.com/')
  await new Promise(r => setTimeout(r, 500))
  say('кінець', false)
})()
`
export const DENIED = ['міст', 'порт', 'інтернет', 'сховище', 'сторінка', 'кінець'].map(w => `${w}: ні`)

/** Два хости, які дають місце, і сайт на них. Повертає хости й адресу сайту. */
export async function network () {
  buildDaemon()
  const hosts = [new Host(1), new Host(2)]
  await Promise.all(hosts.map(h => h.start()))
  for (const h of hosts) call('offer', '--dir', h.dir, '--quota', '16MiB', '--total', '256MiB')
  const content = path.join(work, 'site')
  mkdirSync(content)
  writeFileSync(path.join(content, 'index.html'), '<!doctype html><title>Чужий</title><h1>Чужий сайт</h1><script src="attack.js"></script>')
  writeFileSync(path.join(content, 'attack.js'), attack)
  const me = path.join(work, 'me')
  const key = call('site', 'key', '--dir', me)
  const url = call('site', 'create', content, '--dir', me, '--viewer', `${HOME}site.html`, ...hosts.flatMap(h => ['--host', h.allow(key, '64MiB')]))
    .split(/\s+/).find(w => w.startsWith(HOME))
  return { hosts, url, code: url.split('#')[1] }
}
