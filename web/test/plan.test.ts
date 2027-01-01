// T-HELP-6, частина сторінки: порядок копій і простори, які людина прибрала.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { order } from '../src/plan.ts'

test('спершу те, чим користувалися останнім часом', () => {
  const k = (used: number, more = {}): any => ({ link: 'hfspace1.x', title: 't', used, ...more })
  assert.deepEqual(order({ a: k(1), b: k(3), c: k(2), off: k(9, { off: true }), unknown: k(8, { link: '' }) }).map(([id]) => id), ['b', 'c', 'a'])
})
