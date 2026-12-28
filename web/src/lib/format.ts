import { timestampMs, type Timestamp } from '@bufbuild/protobuf/wkt'

export const SECOND = 1000
export const MINUTE = 60 * SECOND
export const HOUR = 60 * MINUTE
export const DAY = 24 * HOUR

export function ms(t: Timestamp | undefined): number | undefined {
  return t ? timestampMs(t) : undefined
}

export function duration(value: number): string {
  if (value < 0) return '0 ms'
  if (value < 999.5) return `${Math.round(value)} ms`
  if (value < 99.95 * SECOND) return `${(value / SECOND).toFixed(1)} s`
  const minutes = Math.floor(value / MINUTE)
  if (minutes < 60) {
    const rest = Math.round((value % MINUTE) / SECOND)
    return rest && rest < 60 ? `${minutes} min ${rest} s` : `${rest === 60 ? minutes + 1 : minutes} min`
  }
  return `${Math.floor(minutes / 60)} h ${minutes % 60} min`
}

export function ago(at: number, now: number): string {
  const passed = now - at
  if (passed < 3 * SECOND) return 'Just now'
  if (passed < MINUTE) return `${Math.floor(passed / SECOND)} s ago`
  if (passed < HOUR) return `${Math.floor(passed / MINUTE)} min ago`
  if (passed < DAY) return `${Math.floor(passed / HOUR)} h ago`
  if (passed < 2 * DAY) return 'Yesterday'
  return day(at, now)
}

export function until(at: number, now: number): string {
  const left = at - now
  if (left < SECOND) return 'now'
  if (left < MINUTE) return `in ${Math.ceil(left / SECOND)} s`
  if (left < HOUR) return `in ${Math.round(left / MINUTE)} min`
  if (left < DAY) return `in ${Math.round(left / HOUR)} h`
  return `on ${day(at, now)}`
}

const clockFormat = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit' })
const secondsFormat = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', second: '2-digit' })
const dayFormat = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short' })
const yearFormat = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', year: 'numeric' })
const fullFormat = new Intl.DateTimeFormat('en-GB', { dateStyle: 'medium', timeStyle: 'medium' })

export const clock = (at: number): string => clockFormat.format(at)
export const full = (at: number): string => fullFormat.format(at)

export function precise(at: number): string {
  return `${secondsFormat.format(at)}.${String(Math.floor((at % SECOND) / 10)).padStart(2, '0')}`
}

export function day(at: number, now: number): string {
  const same = new Date(at).getFullYear() === new Date(now).getFullYear()
  return (same ? dayFormat : yearFormat).format(at)
}

export function moment(at: number, now: number): string {
  return new Date(at).toDateString() === new Date(now).toDateString() ? clock(at) : `${dayFormat.format(at)}, ${clock(at)}`
}

/** 99.1%, но никогда не 100%, если был хоть один сбой */
export function ratio(value: number | undefined): string {
  if (value === undefined) return 'No data'
  if (value === 1) return '100%'
  return `${Math.min(value * 100, 99.9).toFixed(1)}%`
}

export function bytes(size: number): string {
  if (size < 1024) return `${size} B`
  if (size < 1024 * 1024) return `${Math.round(size / 1024)} KB`
  return `${(size / 1024 / 1024).toFixed(1)} MB`
}

const countFormat = new Intl.NumberFormat('en-US')
export const count = (n: number): string => countFormat.format(n)

export function plural(n: number, one: string, many = `${one}s`): string {
  return `${count(n)} ${n === 1 ? one : many}`
}

/** 90, 90 s, 2 min, 1m30s. undefined, если не разобрать */
export function parseDuration(text: string): number | undefined {
  const source = text.trim().toLowerCase()
  if (/^\d+(\.\d+)?$/.test(source)) return Number(source) * SECOND
  let total = 0
  const rest = source.replace(/(\d+(?:\.\d+)?)\s*(hours?|h|minutes?|mins?|m|seconds?|secs?|s)\b\s*|(\d+(?:\.\d+)?)([hms])/g, (_, a, au, b, bu) => {
    const unit = String(au ?? bu)[0]
    total += Number(a ?? b) * (unit === 'h' ? HOUR : unit === 'm' ? MINUTE : SECOND)
    return ''
  })
  return rest.trim() === '' && total > 0 ? total : undefined
}

export function writeDuration(value: number): string {
  if (value >= 2 * MINUTE && value % MINUTE === 0) return `${value / MINUTE} min`
  return `${value / SECOND} s`
}

export const sentence = (text: string): string => text.charAt(0).toUpperCase() + text.slice(1)
