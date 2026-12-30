import assert from 'node:assert/strict'
import { test } from 'node:test'
import { decodeMessage, encodeMessage, fitName, printable, problem } from '../src/message.ts'

test('повідомлення має ті самі байти, що й в internal/chat', () => {
  const m = { name: 'Оля', text: 'Привіт', time: 1_800_000_000 }
  const raw = encodeMessage(m)
  assert.equal(Buffer.from(raw).toString('hex'),
    'a3646e616d6566d09ed0bbd18f64746578746cd09fd180d0b8d0b2d196d1826474696d651a6b49d200')
  assert.deepEqual(decodeMessage(raw), m)
})

test('чужий формат, порожнє й завелике повідомлення не приймаються', () => {
  assert.equal(decodeMessage(Uint8Array.of(1)), undefined)
  assert.equal(decodeMessage(encodeMessage({ name: '', text: ' ', time: 1 })), undefined)
  assert.equal(problem({ name: '', text: 'я'.repeat(2049), time: 1 }), 'long')
  assert.equal(problem({ name: '', text: 'я'.repeat(2048), time: 1 }), '')
})

test('невидимі символи видно, емодзі цілі', () => {
  assert.equal(printable('a\u202eb\u0007'), 'a\ufffdb\ufffd')
  assert.equal(printable('👩\u200d🚀\nx'), '👩\u200d🚀 x')
  assert.equal(printable('a\nb', true), 'a\nb')
})

test('ім\'я обрізається за байтами', () => {
  assert.equal(fitName(' ' + 'я'.repeat(40)), 'я'.repeat(32))
  assert.equal(fitName('a'.repeat(62) + '👩'), 'a'.repeat(62))
})
