// Человеческие названия частых расписаний. Сроки считает только сервер.

export const PRESETS = [
  { cron: '* * * * *', name: 'Every minute' },
  { cron: '*/5 * * * *', name: 'Every 5 minutes' },
  { cron: '*/15 * * * *', name: 'Every 15 minutes' },
  { cron: '0 * * * *', name: 'Every hour' },
  { cron: '0 9 * * *', name: 'Every day at 09:00' },
]

export function describeCron(cron: string): string {
  const fields = cron.trim().split(/\s+/)
  const [minute, hour, ...rest] = fields
  if (fields.length !== 5 || minute === undefined || hour === undefined || rest.join(' ') !== '* * *') return cron
  const step = /^\*\/(\d+)$/.exec(minute)?.[1]
  if (hour === '*') {
    if (minute === '*' || step === '1') return 'Every minute'
    if (step) return `Every ${step} minutes`
    if (minute === '0') return 'Every hour'
    if (/^\d+$/.test(minute)) return `Every hour at :${minute.padStart(2, '0')}`
  }
  if (/^\d+$/.test(minute) && /^\d+$/.test(hour)) return `Every day at ${hour.padStart(2, '0')}:${minute.padStart(2, '0')}`
  return cron
}
