export const toHex = (b: Uint8Array): string => Array.from(b, x => x.toString(16).padStart(2, '0')).join('')

export function fromHex (s: string): Uint8Array {
  if (!/^([0-9a-f]{2})*$/i.test(s)) throw new Error('not a hex string')
  return Uint8Array.from(s.match(/../g) ?? [], x => parseInt(x, 16))
}
