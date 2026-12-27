/** Делит строку как оболочка: пробелы, кавычки, обратная черта. */
export function splitCommand(text: string): string[] {
  const out: string[] = []
  let current = ''
  let started = false
  let quote = ''
  for (let i = 0; i < text.length; i++) {
    const c = text[i] as string
    if (quote) {
      if (c === quote) quote = ''
      else if (c === '\\' && quote === '"' && i + 1 < text.length) current += text[++i]
      else current += c
    } else if (c === '"' || c === "'") {
      quote = c
      started = true
    } else if (c === '\\' && i + 1 < text.length) {
      current += text[++i]
      started = true
    } else if (/\s/.test(c)) {
      if (started) out.push(current)
      current = ''
      started = false
    } else {
      current += c
      started = true
    }
  }
  if (quote) throw new Error('A quote is not closed')
  if (started) out.push(current)
  return out
}

export function joinCommand(args: string[]): string {
  return args.map((a) => (/^[\w./:=@%+,-]+$/.test(a) ? a : `'${a.replaceAll("'", `'\\''`)}'`)).join(' ')
}
