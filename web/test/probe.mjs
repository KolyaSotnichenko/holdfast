// Тимчасова проба: чи доходить миша до сторінки після посилання _blank у рамці.
import { createServer } from 'node:http'
import { createRequire } from 'node:module'
import { spawn } from 'node:child_process'
const frame = b => `<!doctype html><a id=out href="/other" target=_blank rel="noopener noreferrer">out</a><button id=in>in</button>`
const srv = createServer((q, r) => {
  r.writeHead(200, { 'content-type': 'text/html' })
  if (q.url === '/other') return r.end('<link rel=icon href="data:,">other')
  const how = new URL(q.url, 'http://x').searchParams.get('how')
  const body = frame()
  r.end(`<!doctype html><script>seen=[];for(const t of ['touchstart','mousedown','mouseup','click'])addEventListener(t,()=>seen.push(t),true)</script><button id=top>top</button>` +
    (how === 'none' ? body.slice(15) : `<iframe id=f ${how === 'sandbox' ? 'sandbox="allow-scripts allow-popups allow-popups-to-escape-sandbox"' : ''} srcdoc='${body}'></iframe>`))
}).listen(0, '127.0.0.1', async () => {
  const url = `http://localhost:${srv.address().port}/?how=`
  try { await viaPlaywright(url) } catch (e) { console.log(e) }
  if (process.env.GECKO) try { await viaGecko(url) } catch (e) { console.log(e) }
  process.exit(0)
})
async function viaPlaywright (url) {
  const pw = createRequire(import.meta.url)('playwright')
  const b = await pw[process.env.BROWSER ?? 'chromium'].launch()
  for (const how of ['none', 'plain', 'sandbox']) for (const act of ['tap', 'click']) for (const closing of ['at once', 'after load', 'inside only']) {
    const p = await (await b.newContext({ hasTouch: true })).newPage()
    await p.goto(url + how)
    const at = how === 'none' ? p : p.frameLocator('iframe')
    if (closing === 'inside only') await at.locator('#in')[act]()
    else {
      const w = p.waitForEvent('popup')
      await at.locator('#out')[act]()
      const o = await w
      if (closing === 'after load') { await o.waitForLoadState(); await p.waitForTimeout(500) }
      await o.close()
    }
    await p.waitForTimeout(300)
    await p.evaluate(() => { seen = [] })
    await p.locator('#top').click()
    await p.waitForTimeout(300)
    console.log(`PROBE playwright ${how} ${act} ${closing}: ${await p.evaluate(() => seen.join())}`)
    await p.close()
  }
  await b.close()
}
async function viaGecko (url) {
  const g = spawn(process.env.GECKO, ['--port', '4455'], { stdio: 'ignore' })
  await new Promise(r => setTimeout(r, 2000))
  const call = async (m, path, body) => {
    const r = await (await fetch(`http://127.0.0.1:4455${path}`, { method: m, headers: { 'content-type': 'application/json' }, body: body && JSON.stringify(body) })).json()
    if (r.value?.error) throw new Error(JSON.stringify(r.value).slice(0, 300))
    return r.value
  }
  const s = await call('POST', '/session', { capabilities: { alwaysMatch: { 'moz:firefoxOptions': { args: ['-headless'] } } } })
  const S = `/session/${s.sessionId}`
  const id = e => Object.values(e)[0]
  const find = async q => id(await call('POST', `${S}/element`, { using: 'css selector', value: q }))
  const click = async q => call('POST', `${S}/element/${await find(q)}/click`, {})
  const run = script => call('POST', `${S}/execute/sync`, { script, args: [] })
  const home = await call('GET', `${S}/window`)
  for (const how of ['none', 'plain', 'sandbox']) {
    await call('POST', `${S}/url`, { url: url + how })
    if (how !== 'none') await call('POST', `${S}/frame`, { id: 0 })
    await click('#out')
    await new Promise(r => setTimeout(r, 1000))
    const all = await call('GET', `${S}/window/handles`)
    for (const h of all.filter(h => h !== home)) { await call('POST', `${S}/window`, { handle: h }); await call('DELETE', `${S}/window`) }
    await call('POST', `${S}/window`, { handle: home })
    await call('POST', `${S}/frame`, { id: null })
    await run('seen.length = 0')
    await click('#top')
    console.log(`PROBE firefox ${s.capabilities.browserVersion} ${how}: tabs ${all.length}, ${await run('return seen.join()')}`)
  }
  await call('DELETE', S); g.kill()
}
