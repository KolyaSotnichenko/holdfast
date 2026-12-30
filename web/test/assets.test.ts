import assert from 'node:assert/strict'
import { test } from 'node:test'
import { hashOf, pageOf, parseHash, resolve, rewriteCss, rewriteModule, rewriteSrcset } from '../src/assets.ts'
import { readFrame } from '../src/site-protocol.ts'

test('T-SITE-6: посилання всередині сайту', () => {
  const path = (ref: string, from = 'blog/post.html'): string | undefined => resolve(ref, from)?.path
  assert.equal(path('a.css'), 'blog/a.css')
  assert.equal(path('../img/я.png?v=2'), 'img/я.png')
  assert.equal(path('/img/%D1%8F.png'), 'img/я.png')
  assert.equal(path('../../../a'), 'a')
  assert.equal(path('/'), '')
  assert.equal(path('x', 'дивна тека#1/a.html'), 'дивна тека#1/x')
  for (const out of ['https://example.com/', '//example.com/a', 'mailto:a@b', 'data:,x', 'javascript:1', 'https://site.invalid.evil/']) assert.equal(path(out), undefined, out)
  assert.deepEqual(resolve('b.html#%D1%8F', 'a.html'), { path: 'b.html', fragment: 'я' })
})

test('сторінка теки це її index.html', () => {
  const files = new Set(['index.html', 'blog/index.html', 'about.html'])
  const page = (p: string): string | undefined => pageOf(p, x => files.has(x))
  assert.deepEqual(['', 'blog', 'blog/', 'about', 'about.html', 'none'].map(page),
    ['index.html', 'blog/index.html', 'blog/index.html', 'about.html', 'about.html', undefined])
})

test('адреса сторінки в рядку браузера', () => {
  for (const target of [{ path: '', fragment: '' }, { path: 'блог/a b.html', fragment: 'розділ 1' }, { path: 'x', fragment: '' }]) {
    assert.deepEqual(parseHash(hashOf('hfspace1.a-_b', target)), { invite: 'hfspace1.a-_b', target })
  }
  assert.equal(hashOf('i', { path: 'index.html', fragment: '' }), '#i')
  assert.equal(parseHash('').invite, '')
})

test('адреси у стилях, модулях і srcset', () => {
  const swap = (ref: string): string | undefined => ref.includes('mine') ? 'blob:1' : undefined
  assert.equal(rewriteCss('@import "mine.css";a{b:url(mine.png) url( \'x.png\' ) url("mine")}/* url(mine) */', swap),
    '@import url("blob:1");a{b:url("blob:1") url( \'x.png\' ) url("blob:1")}/* url(mine) */')
  assert.equal(rewriteModule('import{a}from"./mine.js";import "./mine.js";export * from \'/mine.js\';import("./mine.js");from("mine");import x from "react"', swap),
    'import{a}from"blob:1";import "blob:1";export * from \'blob:1\';import("blob:1");from("mine");import x from "react"')
  assert.equal(rewriteSrcset('mine.png 1x, other.png 2x,mine3.png 3x', swap), 'blob:1 1x, other.png 2x,blob:1 3x')
})

test('від сайту приймаємо лише відомі повідомлення', () => {
  for (const bad of [null, 'go', {}, { go: 'x' }, { go: { path: 1, fragment: '' } }, { title: {} }, { shown: 1 }]) assert.equal(readFrame(bad), undefined)
  assert.deepEqual(readFrame({ go: { path: 'a', fragment: '', extra: 1 } }), { go: { path: 'a', fragment: '' } })
})
