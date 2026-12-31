// Чого бракує браузерам, для яких збираємо (web/build.mjs), а libp2p на це розраховує. Без цього
// Chrome до 119 і Safari до 17.4 не з'єднувалися з жодним хостом.

if (typeof Promise.withResolvers !== 'function') {
  Object.defineProperty(Promise, 'withResolvers', {
    configurable: true,
    writable: true,
    value: function <T> (this: PromiseConstructor) {
      let resolve!: (value: T | PromiseLike<T>) => void
      let reject!: (reason?: unknown) => void
      const promise = new this<T>((yes, no) => { resolve = yes; reject = no })
      return { promise, resolve, reject }
    }
  })
}

export {}
