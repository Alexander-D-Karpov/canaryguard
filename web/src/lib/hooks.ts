import { useEffect, useState, useSyncExternalStore } from 'react'

export function useNow(interval = 1000): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), interval)
    return () => clearInterval(t)
  }, [interval])
  return now
}

export function useTitle(title: string): void {
  useEffect(() => {
    document.title = `${title} | CanaryGuard`
  }, [title])
}

export function useSettled<T>(value: T, delay = 300): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setSettled(value), delay)
    return () => clearTimeout(t)
  }, [value, delay])
  return settled
}

function read(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

export function save(key: string, value: string): void {
  try {
    localStorage.setItem(key, value)
  } catch {
    // Хранилище закрыто: выбор проживёт до перезагрузки.
  }
}

export const stored = read

const listeners = new Set<() => void>()

/** Тема страницы. До загрузки её ставит public/theme.js. */
export function useTheme(): [string, () => void] {
  const theme = useSyncExternalStore(
    (changed) => {
      listeners.add(changed)
      return () => listeners.delete(changed)
    },
    () => document.documentElement.dataset.theme ?? 'dark',
  )
  const toggle = () => {
    const next = theme === 'dark' ? 'light' : 'dark'
    document.documentElement.dataset.theme = next
    save('theme', next)
    for (const l of listeners) l()
  }
  return [theme, toggle]
}
