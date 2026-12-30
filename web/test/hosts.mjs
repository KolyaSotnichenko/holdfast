// Справжні процеси holdfastd і вебсервер для приймальних тестів. Час у хостів стиснуто у
// 20 разів (D-29).
import { execFileSync, spawn } from 'node:child_process'
import { createSocket } from 'node:dgram'
import { mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { createServer } from 'node:http'
import os from 'node:os'
import path from 'node:path'

export const root = path.join(import.meta.dirname, '../..')
export const work = mkdtempSync(path.join(os.tmpdir(), 'holdfast-e2e-'))
const daemon = path.join(work, 'holdfastd.test')
const env = { ...process.env, HOLDFAST_TEST_DAEMON: '1' }
const children = new Set()
const started = Date.now()

// Хости слухають на адресі в локальній мережі, як справжні: Firefox не з'єднується через
// WebRTC з адресою самого комп'ютера.
export const address = Object.values(os.networkInterfaces()).flat().find(i => i.family === 'IPv4' && !i.internal)?.address ?? '127.0.0.1'

export const log = text => { console.log(`${((Date.now() - started) / 1000).toFixed(1).padStart(6)} с  ${text}`) }
export const buildDaemon = () => { execFileSync('go', ['test', '-c', '-o', daemon, './cmd/holdfastd'], { cwd: root, stdio: 'inherit' }) }
export const call = (...args) => execFileSync(daemon, args, { env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim()

export async function until (what, limit, check) {
  for (const end = Date.now() + limit; Date.now() < end;) {
    const got = await check()
    if (got) return got
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error(`${what}: not in ${limit} ms`)
}

export function launch (...args) {
  const p = spawn(daemon, args, { env })
  p.text = ''
  for (const s of [p.stdout, p.stderr]) s.on('data', d => { p.text += d })
  p.say = line => p.stdin.write(line + '\n')
  p.gone = new Promise(resolve => p.on('exit', (code, signal) => {
    if (code !== 0 && signal !== 'SIGKILL') console.error(`--- ${args.slice(0, 3).join(' ')}: exit ${code ?? signal}\n${p.text.slice(-3000)}`)
    children.delete(p)
    resolve()
  }))
  children.add(p)
  return p
}

export function dump () {
  for (const c of children) console.error(`--- ${c.spawnargs.slice(1, 4).join(' ')}\n${c.text.split('\n').slice(-12).join('\n')}`)
}

export function cleanup () {
  for (const c of children) c.kill('SIGKILL')
  rmSync(work, { recursive: true, force: true })
}

// Порти, з яких система роздає тимчасові, починаються в Linux із 32768. Беремо нижчі: інакше,
// доки хост вимкнено, його порт може зайняти браузер, і хост не підніметься.
let nextPort = 20_000 + Math.floor(Math.random() * 10_000)
async function freePort (ip) {
  for (let tries = 0; tries < 100; tries++) {
    const port = nextPort++
    const socket = createSocket('udp4')
    const free = await new Promise(resolve => {
      socket.once('error', () => resolve(false))
      socket.bind(port, ip, () => resolve(true))
    })
    socket.close()
    if (free) return port
  }
  throw new Error('no free UDP port')
}

export class Host {
  constructor (n, ip = address, extra = []) { this.dir = path.join(work, `host${n}`); this.ip = ip; this.extra = extra }

  async start () {
    // Порт сталий: після перезапуску адреса має лишитися тією самою.
    this.port ??= await freePort()
    const udp = `/ip4/${this.ip}/udp/${this.port}`
    this.proc = launch('run', '--dir', this.dir, '--listen', `${udp}/quic-v1`, '--listen', `${udp}/webrtc-direct`, ...this.extra)
    this.status = await until('host started', 20_000, () => {
      if (this.proc.exitCode !== null) throw new Error(`host exited on start: ${this.proc.text}`)
      try { return this.read() } catch { return undefined }
    })
  }

  read () { return JSON.parse(call('status', '--json', '--dir', this.dir)) }
  holds () { return this.read().spaces?.length > 0 }
  async kill () { this.proc.kill('SIGKILL'); await this.proc.gone }
  allow (owner, quota = '1MiB') { return call('allow', '--dir', this.dir, '--owner', owner, '--quota', quota) }
}

const types = { html: 'text/html', js: 'text/javascript', css: 'text/css', svg: 'image/svg+xml', png: 'image/png', webmanifest: 'application/manifest+json' }

/** Віддає теку, як це робить хостинг статичних файлів. */
export function serve (dir) {
  return createServer((req, res) => {
    const name = path.basename(new URL(req.url, 'http://x').pathname) || 'index.html'
    try {
      const body = readFileSync(path.join(dir, name))
      res.setHeader('content-type', types[name.split('.').at(-1)] ?? 'application/octet-stream')
      res.end(body)
    } catch { res.statusCode = 404; res.end() }
  })
}
