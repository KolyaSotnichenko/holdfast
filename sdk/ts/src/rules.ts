// Запуск правил рушієм браузера (розділ 7 SPEC). Модулі приходять уже з лічильниками:
// їх вставляє ядро, те саме, що й на хості. Тому результат збігається з wazero.

/** Експорт, який каже, що пам'яті забракло самому пристрою (RULE-4b). */
const OOM = 'holdfast.oom'

const TRAP = -1

export class RulesRunner {
  readonly #modules = new Map<string, WebAssembly.Module>()

  has (id: string): boolean {
    return this.#modules.has(id)
  }

  /** Повертає причину, чому модуль не годиться, або порожній рядок. */
  compile (id: string, metered: Uint8Array): string {
    try {
      this.#modules.set(id, new WebAssembly.Module(metered as BufferSource))
      return ''
    } catch (err) {
      if (err instanceof WebAssembly.CompileError) return err.message
      throw err
    }
  }

  /** Повертає код модуля (0 означає «прийняти») або -1, якщо модуль зупинився. */
  run (id: string, input: Uint8Array): number {
    const module = this.#modules.get(id)
    if (module === undefined) throw new Error(`rules ${id} are not compiled`)
    let oom: WebAssembly.Global | undefined
    try {
      const { exports } = new WebAssembly.Instance(module)
      oom = exports[OOM] as WebAssembly.Global
      const alloc = exports['alloc'] as (n: number) => number
      const validate = exports['validate'] as (at: number, n: number) => number
      const at = alloc(input.length) >>> 0
      const memory = new Uint8Array((exports['memory'] as WebAssembly.Memory).buffer)
      if (at + input.length > memory.length) return TRAP
      memory.set(input, at)
      return validate(at, input.length) >>> 0
    } catch (err) {
      // Решта помилок, наприклад нестача пам'яті, це збій пристрою, а не вердикт.
      if (err instanceof WebAssembly.RuntimeError && !oom?.value) return TRAP
      throw err
    }
  }
}
