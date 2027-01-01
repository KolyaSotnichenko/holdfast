import assert from 'node:assert/strict'
import { test } from 'node:test'
import { appIntent, insideApp } from '../src/browser.ts'

const ios = 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko)'
const android = (more: string): string => `Mozilla/5.0 (Linux; Android 15; Pixel 7${more}) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36`

test('вбудований браузер відрізняємо від звичайного', () => {
  assert.equal(insideApp({ TelegramWebviewProxy: {} }, `${ios} Version/18.5 Mobile/15E148 Safari/604.1`, false), true)
  assert.equal(insideApp({}, `${ios} Mobile/15E148`, false), true)
  assert.equal(insideApp({}, android('; wv'), false), true)
  assert.equal(insideApp({}, `${ios} Version/18.5 Mobile/15E148 Safari/604.1`, false), false)
  assert.equal(insideApp({}, `${ios} CriOS/140.0 Mobile/15E148 Safari/604.1`, false), false)
  assert.equal(insideApp({}, `${ios} Mobile/15E148`, true), false, 'сторінка з головного екрана')
  assert.equal(insideApp({}, android(''), false), false)
})

test('посилання в застосунок для Android повертає на сторінку, коли застосунку немає', () => {
  const intent = appIntent('hfinvite1.AbC-_9', 'https://example.org/holdfast/')
  // Android бере за параметри все після останнього «#Intent;», а решту вважає адресою.
  const [address, rest] = intent.split('#Intent;')
  assert.equal(address, 'intent://chat#hfinvite1.AbC-_9')
  const fields = Object.fromEntries(rest!.split(';').filter(f => f.includes('=')).map(f => [f.slice(0, f.indexOf('=')), f.slice(f.indexOf('=') + 1)]))
  assert.equal(fields.scheme, 'holdfast')
  assert.equal(fields.package, 'com.github.kolyasotnichenko.holdfast')
  assert.equal(decodeURIComponent(fields['S.browser_fallback_url']!), 'https://example.org/holdfast/?app=none#hfinvite1.AbC-_9')
  assert.ok(intent.endsWith(';end'))
})
