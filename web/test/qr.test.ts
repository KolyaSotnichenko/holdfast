// T-JOIN-5. Еталони перевірено поза репозиторієм: матриці побайтово збіглися з бібліотекою
// qrcode (Python), а zxing прочитав той самий текст.
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { test } from 'node:test'
import { qr } from '../src/qr.ts'

const letters = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'
const invite = (n: number): string => 'https://kolyasotnichenko.github.io/holdfast/#hfinvite1.' +
  Array.from({ length: n }, (_, i) => letters[(i * i * 7 + i * 13) % 64]).join('')

test('T-JOIN-5: QR-код збігається з еталоном', () => {
  for (const [text, size, sum] of [
    ['a', 21, '56bb324cb2e8'], ['привіт', 21, '2fe9205b9474'], [invite(40), 37, 'ba527fe78676'],
    [invite(430), 77, '3f839669bd8c'], [invite(980), 109, 'ea48801e6b44'], [invite(2740), 173, 'cb1a081b5a9d']
  ] as const) {
    const g = qr(text)
    assert.equal(g.length, size)
    assert.equal(createHash('sha256').update(g.map(row => row.map(d => d ? 1 : 0).join('')).join('\n')).digest('hex').slice(0, 12), sum, text)
  }
})

test('задовгий текст у QR-код не вміщується', () => {
  assert.equal(qr('x'.repeat(2953)).length, 177)
  assert.throws(() => qr('x'.repeat(2954)), RangeError)
})
