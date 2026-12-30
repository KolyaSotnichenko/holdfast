// Повідомлення між переглядачем і рамкою, у якій живе сайт (SITE-6). Код сайту може
// надіслати будь-що, тому переглядач перевіряє кожне поле.
import type { Target } from './assets.ts'

/** page це файл із files. */
export interface ToFrame { files: Map<string, Blob>, page: string, fragment: string }

export type FromFrame = { go: Target } | { title: string } | { shown: true }

export function readFrame (data: unknown): FromFrame | undefined {
  if (typeof data !== 'object' || data === null) return undefined
  const { go, title, shown } = data as { go?: Partial<Target> | null, title?: unknown, shown?: unknown }
  if (typeof go?.path === 'string' && typeof go.fragment === 'string') return { go: { path: go.path, fragment: go.fragment } }
  if (typeof title === 'string') return { title: title.slice(0, 80) }
  return shown === true ? { shown } : undefined
}
