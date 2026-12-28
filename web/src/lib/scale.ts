/** Круглые деления от нуля: не больше шести и последнее не ниже max. */
export function ticks(max: number): number[] {
  if (!(max > 0)) return [0, 1000]
  const rough = max / 5
  const power = 10 ** Math.floor(Math.log10(rough))
  const step = [1, 2, 2.5, 5, 10].map((m) => m * power).find((s) => s * 5 >= max - 1e-9) ?? 10 * power
  const out = [0]
  while ((out.at(-1) as number) < max - 1e-9) out.push(out.length * step)
  return out
}

/** Ломаная для SVG с разрывами там, где данных нет. Одинокие точки линией не
 * нарисовать, они идут отдельно: отрезки нулевой длины с круглыми концами. */
export function linePath(values: (number | undefined)[], top: number, width = 1000, height = 200): { line: string; dots: string } {
  const cell = width / values.length
  let path = ''
  let dots = ''
  let open = false
  values.forEach((v, i) => {
    if (v === undefined) {
      open = false
      return
    }
    const x = (i + 0.5) * cell
    const y = height - (Math.min(v, top) / top) * height
    if (open) path += `L${x.toFixed(1)} ${y.toFixed(1)}`
    else if (values[i + 1] === undefined) dots += `M${x.toFixed(1)} ${y.toFixed(1)}h0.01`
    else path += `M${x.toFixed(1)} ${y.toFixed(1)}`
    open = true
  })
  return { line: path, dots }
}

export interface AxisLabel {
  left: number
  at: number
}

export function axis(start: number, end: number): AxisLabel[] {
  const length = end - start
  const hour = 3_600_000
  const at = new Date(start)
  let next: () => void
  if (length <= 2 * hour) {
    at.setMinutes(Math.floor(at.getMinutes() / 10) * 10, 0, 0)
    next = () => at.setMinutes(at.getMinutes() + 10)
  } else if (length <= 25 * hour) {
    at.setHours(Math.floor(at.getHours() / 3) * 3, 0, 0, 0)
    next = () => at.setHours(at.getHours() + 3)
  } else {
    const days = length <= 8 * 24 * hour ? 1 : 5
    at.setHours(0, 0, 0, 0)
    next = () => at.setDate(at.getDate() + days)
  }
  const out: AxisLabel[] = []
  for (; at.getTime() <= end; next()) {
    const left = ((at.getTime() - start) / length) * 100
    if (left >= 2 && left <= 98) out.push({ left, at: at.getTime() })
  }
  return out
}

/** Высота столбика в процентах. Самый быстрый запуск тоже должен быть виден. */
export function barHeight(value: number, max: number): number {
  return max > 0 ? Math.max(12, Math.round((value / max) * 88)) : 12
}
