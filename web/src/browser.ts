// Де відкрито сторінку. Лише для підказок: ознаки ненадійні, і від них нічого не залежить.

export const isApple = (ua: string): boolean => /iPhone|iPad|iPod/.test(ua)

const PACKAGE = 'com.github.kolyasotnichenko.holdfast'

export const isAndroid = (ua: string): boolean => /Android/.test(ua)

/**
 * Посилання, яке Android відкриває в застосунку Holdfast (GUI-4a). Якщо застосунку немає, браузер
 * іде на page з параметром app=none.
 */
export const appIntent = (code: string, page: string): string =>
  `intent://chat#${code}#Intent;scheme=holdfast;package=${PACKAGE};S.browser_fallback_url=${encodeURIComponent(`${page}?app=none#${code}`)};end`

/**
 * Вбудований браузер іншого застосунку, наприклад Telegram. Сховище в нього своє, тож у
 * звичайному браузері людина була б уже іншою (OPS-5b).
 */
export function insideApp (win: object, ua: string, standalone: boolean): boolean {
  if ('TelegramWebview' in win || 'TelegramWebviewProxy' in win) return true
  if (/; wv\)|FBAN|FBAV|Instagram/.test(ua)) return true
  // На iOS «Safari/» пишуть усі справжні браузери, а сторінка з головного екрана ні.
  return isApple(ua) && !standalone && !ua.includes('Safari/')
}
