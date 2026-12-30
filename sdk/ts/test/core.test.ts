// Ядро, скомпільоване у WebAssembly, на рушії V8 дає ті самі відповіді, що й Go.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { test } from 'node:test'
import { gunzipSync } from 'node:zlib'
import '../dist/wasm_exec.js'
import { type Core, type CoreHooks, type CoreResult, loadCore, unwrap } from '../src/core.ts'
import { RulesRunner } from '../src/rules.ts'

const root = path.join(import.meta.dirname, '../../..')
const json = (file: string): any => JSON.parse(readFileSync(path.join(root, file), 'utf8'))
const base64 = (s: string | null): Uint8Array => new Uint8Array(Buffer.from(s ?? '', 'base64'))

const wasm = gunzipSync(readFileSync(path.join(import.meta.dirname, '../dist/core.wasm.gz')))
const core = await loadCore(new Response(new Uint8Array(wasm), { headers: { 'content-type': 'application/wasm' } }),
  () => { throw new Error('the core stopped') }) as Core & {
  judge: (module: Uint8Array, input: Uint8Array, hooks: Partial<CoreHooks>) => CoreResult<string>
}

test('T-ID-2: операції зі слабкими ключами й підписами відхиляються', () => {
  const vectors = json('internal/core/testdata/ops.json') as Array<{ Name: string, Op: string, ID: string }>
  assert.ok(vectors.length > 10)
  for (const v of vectors) {
    const got = core.verify(base64(v.Op))
    if (v.ID !== '') assert.equal(unwrap(got), v.ID, v.Name)
    else assert.ok('error' in got && got.error.includes('signature'), v.Name)
  }
})

test('T-RULE-3: правила дають той самий результат', () => {
  const v = json('internal/rules/testdata/vectors.json') as {
    Modules: string[], Input: string, Cases: Array<{ Module: number, Edits: Array<[number, number]> | null, Verdict: string }>
  }
  const input = base64(v.Input)
  assert.ok(v.Cases.length > 1000)
  for (const [i, c] of v.Cases.entries()) {
    const module = base64(v.Modules[c.Module]!)
    for (const [at, b] of c.Edits ?? []) module[at] = b
    const rules = new RulesRunner()
    const got = unwrap(core.judge(module, input, {
      hasRules: id => rules.has(id),
      compileRules: (id, metered) => rules.compile(id, metered),
      runRules: (id, raw) => rules.run(id, raw)
    }))
    assert.equal(got, c.Verdict, `case ${i}`)
  }
})
process.on('beforeExit', () => process.exit())
