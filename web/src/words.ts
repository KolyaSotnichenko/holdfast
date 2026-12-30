// Українська форма слова за числом.
export function plural (n: number, one: string, few: string, many: string): string {
  const rest = n % 100
  if (rest > 10 && rest < 20) return `${n} ${many}`
  return `${n} ${n % 10 === 1 ? one : n % 10 > 1 && n % 10 < 5 ? few : many}`
}

export const copiesText = (n: number): string => plural(n, 'копія', 'копії', 'копій')
