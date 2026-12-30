// Повідомлення між сторінкою і воркером.

import type { Book } from './network.ts'

export interface OpenResult { nodeSeed: Uint8Array, book: Book }

export type ToWorker =
  | { call: number, method: string, args: unknown[] }
  | { from: string, protocol: string, raw: Uint8Array }

export type FromWorker =
  | { result: number, value: unknown }
  | { result: number, error: string, code: string }
  | { send: string, protocol: string, raw: Uint8Array }
  | { event: string, space: string, op: string, node: string, reason: string }
  | { waiting: true }
  | { crashed: string }
