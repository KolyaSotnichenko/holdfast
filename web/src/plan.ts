// Що саме тримає помічник на телефоні (GUI-13). Без DOM, щоб перевіряти в Node.

export interface Kept {
  link: string
  title: string
  /** Коли людина відкривала простір востаннє. */
  used: number
  /** Людина попросила його не тримати. */
  off?: boolean
  /** Потрібне лише приватному простору. */
  proof?: { key: string, sig: string }
}

/** Простори від найпотрібнішого. Без посилання помічник не знає, де шукати. */
export const order = (all: Record<string, Kept>): Array<[string, Kept]> =>
  Object.entries(all).filter(([, k]) => k.link !== '' && k.off !== true).sort(([, a], [, b]) => b.used - a.used)
