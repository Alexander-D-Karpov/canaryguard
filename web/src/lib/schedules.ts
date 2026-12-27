import type { Schedule } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { describeCron } from './cron.ts'
import { ms, until } from './format.ts'

export function describeSchedules(schedules: Schedule[]): string {
  const [first, ...others] = [...schedules.filter((s) => s.enabled), ...schedules.filter((s) => !s.enabled)]
  if (!first) return 'No schedule'
  if (!first.enabled) return first.disabledReason ? `Schedule is off: ${first.disabledReason}` : 'Schedule is off'
  return `${describeCron(first.cron)}, ${first.pool}${others.length ? ` and ${others.length} more` : ''}`
}

export function nextRun(schedules: Schedule[], now: number): string {
  const times = schedules.filter((s) => s.enabled).map((s) => ms(s.nextRunAt) ?? Infinity)
  const soonest = Math.min(...times)
  return Number.isFinite(soonest) ? `next run ${until(soonest, now)}` : ''
}
