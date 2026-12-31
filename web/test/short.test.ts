import assert from 'node:assert/strict'
import { test } from 'node:test'
import { inviteOf, shortPage } from '../short.ts'

test('коротка сторінка веде на повне посилання', () => {
  for (const link of ['hfspace1.Ab_-9', ' https://example.org/holdfast/site.html#hfspace1.Ab_-9\n']) {
    assert.equal(inviteOf(link), 'hfspace1.Ab_-9')
    assert.match(shortPage(link), /content="0; url=\.\/site\.html#hfspace1\.Ab_-9"/)
  }
})

test('зіпсоване посилання не потрапляє ні на сторінку, ні в журнал', () => {
  for (const link of ['', 'secret', 'hfspace1.x"><script>', 'https://example.org/#hfgrant1.abc']) {
    assert.throws(() => shortPage(link), (e: Error) => link === '' || !e.message.includes(link))
  }
})
