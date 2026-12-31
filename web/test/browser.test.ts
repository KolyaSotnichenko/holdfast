import assert from 'node:assert/strict'
import { test } from 'node:test'
import { insideApp } from '../src/browser.ts'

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
