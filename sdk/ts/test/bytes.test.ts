import assert from 'node:assert/strict'
import { test } from 'node:test'
import { type Cbor, decode, encode } from '../src/cbor.ts'
import { frame, FrameReader } from '../src/frame.ts'
import { fromHex, toHex } from '../src/hex.ts'

test('CBOR: запис детермінований і читається назад (OP-2)', () => {
  const cases: Array<[Cbor, string]> = [
    [0, '00'], [23, '17'], [24, '1818'], [255, '18ff'], [256, '190100'], [65536, '1a00010000'],
    [2 ** 32, '1b0000000100000000'], [Number.MAX_SAFE_INTEGER, '1b001fffffffffffff'],
    [true, 'f5'], ['і', '62d196'], [Uint8Array.of(1, 2), '420102'], [[1, [2]], '82018102'],
    [new Map<string, Cbor>([['time', 1], ['b', 2], ['a', 3]]), 'a36161036162026474696d6501']
  ]
  for (const [value, hex] of cases) {
    assert.equal(toHex(encode(value)), hex)
    assert.equal(toHex(encode(decode(fromHex(hex)))), hex)
  }
})

test('CBOR: інші записи й обірвані дані відхиляються', () => {
  for (const hex of ['', '1817', '190001', '1b0020000000000000', '5f4100ff', '62ff', '61ff', 'a2616202616103', 'a2616101616102',
    'a10102', '0000', '9bffffffffffffffff', 'f6', '20', 'fb3ff0000000000000', '81'.repeat(20) + '00']) {
    assert.throws(() => decode(fromHex(hex)), hex)
  }
})

test('кадри збираються з будь-яких шматків (NET-2a)', () => {
  const messages = [0, 1, 127, 128, 300, 20_000].map(n => new Uint8Array(n).fill(n % 251))
  const stream = Buffer.concat(messages.map(frame))
  for (const step of [1, 7, 1000, stream.length]) {
    const reader = new FrameReader(20_000)
    const got: Uint8Array[] = []
    for (let i = 0; i < stream.length; i += step) got.push(...reader.push(new Uint8Array(stream.subarray(i, i + step))))
    assert.deepEqual(got, messages)
  }
  assert.throws(() => new FrameReader(100).push(frame(new Uint8Array(101))))
  assert.throws(() => new FrameReader(100).push(new Uint8Array(20).fill(0x80)))
})
