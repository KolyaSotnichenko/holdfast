import assert from 'node:assert/strict'
import { test } from 'node:test'
import { MAX_BYTES, plan, typeOf } from '../src/files.ts'

const file = (path: string, size = 1): { name: string, size: number, webkitRelativePath: string } =>
  ({ name: path.split('/').at(-1)!, size, webkitRelativePath: path.includes('/') ? path : '' })
const paths = (...list: string[]): unknown => {
  const p = plan(list.map(f => file(f)))
  return 'problem' in p ? p.problem : p.files.map(f => f.path)
}

test('назва вибраної теки в адреси сайту не потрапляє', () => {
  assert.deepEqual(paths('сайт/index.html', 'сайт/css/main.css'), ['index.html', 'css/main.css'])
})

test('приховані файли не публікуються', () => {
  const p = plan(['s/index.html', 's/.env', 's/.git/config', 's/img/.DS_Store'].map(f => file(f)))
  assert.ok('files' in p)
  assert.deepEqual([p.files.map(f => f.path), p.hidden], [['index.html'], 3])
  assert.equal(paths('s/.env'), 'empty')
})

test('єдина сторінка стає головною', () => {
  assert.deepEqual(paths('Запрошення.HTML', 'pic.png'), ['index.html', 'pic.png'])
  assert.equal(paths('a.html', 'b.html'), 'no_index')
  assert.equal(paths('s/sub/page.html'), 'no_index')
  assert.equal(paths('pic.png'), 'no_index')
})

test('межі SITE-5', () => {
  assert.ok('files' in plan([file('index.html', MAX_BYTES)]))
  assert.deepEqual(plan([file('index.html', MAX_BYTES), file('a')]), { problem: 'large' })
  assert.deepEqual(plan(['index.html', ...Array.from({ length: 2000 }, (_, i) => `f${i}`)].map(f => file(f))), { problem: 'many' })
})

test('тип визначає розширення', () => {
  assert.equal(typeOf('a/b.min.JS'), 'text/javascript')
  assert.equal(typeOf('a.b/readme'), 'application/octet-stream')
  assert.equal(typeOf('constructor'), 'application/octet-stream')
  assert.equal(typeOf('x.constructor'), 'application/octet-stream')
})
