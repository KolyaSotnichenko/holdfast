// Ядро на Go, скомпільоване у WebAssembly (cmd/holdfast-web).

export interface CoreHooks {
  send: (to: string, protocol: string, raw: Uint8Array) => void
  event: (kind: string, space: string, op: string, node: string, reason: string) => void
  commit: (records: Uint8Array[], done: Uint8Array[], finish: (error: string | null) => void) => void
  hasRules: (id: string) => boolean
  compileRules: (id: string, metered: Uint8Array) => string
  runRules: (id: string, input: Uint8Array) => number
}

export interface CoreConfig {
  nodeSeed: Uint8Array
  userSeed: Uint8Array
  records: Uint8Array[]
  done: Uint8Array[]
}

export type CoreResult<T = unknown> = { value: T } | { error: string, code: string }

/** Методи запущеного клієнта. Викликати їх можна лише по черзі. */
export interface CoreApi {
  user: string
  [method: string]: string | ((...args: unknown[]) => CoreResult)
}

export interface Core {
  start: (config: CoreConfig, hooks: CoreHooks) => CoreResult<CoreApi>
  verify: (raw: Uint8Array) => CoreResult<string>
}

interface GoRuntime {
  importObject: WebAssembly.Imports
  run: (instance: WebAssembly.Instance) => Promise<void>
}

/**
 * Запускає ядро. Перед цим має бути виконано wasm_exec.js. crashed викликається, якщо ядро
 * зупинилося: працювати далі не можна.
 */
export async function loadCore (wasm: Response, crashed: () => void): Promise<Core> {
  const scope = globalThis as unknown as { Go: new () => GoRuntime, holdfastCore?: Core }
  const go = new scope.Go()
  const { instance } = await WebAssembly.instantiateStreaming(wasm, go.importObject)
  go.run(instance).then(crashed, crashed)
  if (scope.holdfastCore === undefined) throw new Error('the core did not start')
  return scope.holdfastCore
}

/** Помилка ядра. code це стала назва, message пояснення для розробника. */
export class HoldfastError extends Error {
  readonly code: string

  constructor (message: string, code: string) {
    super(message)
    this.name = 'HoldfastError'
    this.code = code
  }
}

export function unwrap<T> (result: CoreResult<T>): T {
  if ('error' in result) throw new HoldfastError(result.error, result.code)
  return result.value
}
