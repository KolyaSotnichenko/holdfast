// Кеш, черга й ключі в IndexedDB (LC-7).

const OPS = 'ops' // простір (32 байти) і операція, за порядком запису
const DONE = 'done' // власні операції, які вже не треба надсилати
const META = 'meta' // ключі й адресна книга

/** Ключі не з бази: дані ззовні або нові щоразу. */
export type Seeds = Record<'user' | 'node', Uint8Array> | 'temporary'

export class Store {
  readonly #db: IDBDatabase
  readonly #readonly: boolean
  /** Ключі, які на диск не потрапляють: вкладки, що лише читає, або дані ззовні. */
  readonly #temporary: Map<string, Uint8Array> | undefined

  private constructor (db: IDBDatabase, readonly: boolean, seeds?: Seeds) {
    this.#db = db
    this.#readonly = readonly
    if (seeds !== undefined || readonly) this.#temporary = new Map(seeds === undefined || seeds === 'temporary' ? [] : Object.entries(seeds))
  }

  /** readonly: базу зайняла інша вкладка. Читаємо записане й нічого не пишемо (SITE-9). */
  static async open (name: string, readonly = false, seeds?: Seeds): Promise<Store> {
    const request = indexedDB.open(name, 1)
    request.onupgradeneeded = () => {
      request.result.createObjectStore(OPS, { autoIncrement: true })
      request.result.createObjectStore(DONE)
      request.result.createObjectStore(META)
    }
    return new Store(await wait(request), readonly, seeds)
  }

  async load (): Promise<{ records: Uint8Array[], done: Uint8Array[] }> {
    const tx = this.#db.transaction([OPS, DONE])
    const [records, done] = await Promise.all([
      wait<Uint8Array[]>(tx.objectStore(OPS).getAll()),
      wait<Uint8Array[]>(tx.objectStore(DONE).getAll())
    ])
    return { records, done }
  }

  /** Записує все або нічого й чекає, доки дані опиняться на диску. */
  async commit (records: Uint8Array[], done: Uint8Array[]): Promise<void> {
    if (this.#readonly) return
    const tx = this.#db.transaction([OPS, DONE], 'readwrite', { durability: 'strict' })
    for (const r of records) tx.objectStore(OPS).add(r)
    for (const id of done) tx.objectStore(DONE).put(id, id as BufferSource)
    await finished(tx)
  }

  async get<T> (key: string): Promise<T | undefined> {
    return await wait<T | undefined>(this.#db.transaction(META).objectStore(META).get(key))
  }

  async set (key: string, value: unknown): Promise<void> {
    if (this.#readonly) return
    const tx = this.#db.transaction(META, 'readwrite', { durability: 'strict' })
    tx.objectStore(META).put(value, key)
    await finished(tx)
  }

  /** Повертає ключ із 32 байтів, а якщо його ще немає, створює. */
  async seed (name: string): Promise<Uint8Array> {
    const saved = this.#temporary !== undefined ? this.#temporary.get(name) : await this.get<Uint8Array>(name)
    if (saved !== undefined) return saved
    const fresh = crypto.getRandomValues(new Uint8Array(32))
    if (this.#temporary !== undefined) this.#temporary.set(name, fresh)
    else await this.set(name, fresh)
    return fresh
  }
}

async function wait<T> (request: IDBRequest): Promise<T> {
  return await new Promise((resolve, reject) => {
    request.onsuccess = () => { resolve(request.result as T) }
    request.onerror = () => { reject(request.error) }
  })
}

async function finished (tx: IDBTransaction): Promise<void> {
  await new Promise<void>((resolve, reject) => {
    tx.oncomplete = () => { resolve() }
    tx.onabort = () => { reject(tx.error ?? new Error('transaction aborted')) }
  })
}
