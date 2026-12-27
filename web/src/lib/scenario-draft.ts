import { create } from '@bufbuild/protobuf'
import { durationFromMs, durationMs } from '@bufbuild/protobuf/wkt'
import { LimitsSchema, type Scenario, type ScenarioSpec, ScenarioSpecSchema } from '../gen/canaryguard/v1/control_pb.ts'
import type { Schedule } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { joinCommand, splitCommand } from './command.ts'
import { parseDuration, writeDuration } from './format.ts'

export interface Variable {
  key: number
  name: string
  value: string
}

export interface ScheduleDraft {
  key: number
  /** Пусто у расписания, которого на сервере ещё нет. */
  id: string
  cron: string
  timezone: string
  pool: string
  enabled: boolean
}

export interface Draft {
  name: string
  image: string
  command: string
  env: Variable[]
  cpu: string
  memory: string
  pids: string
  timeout: string
  silence: string
  schedules: ScheduleDraft[]
}

export type Errors = Record<string, string>

let lastKey = 0
export const newKey = (): number => ++lastKey

export function newDraft(): Draft {
  return {
    name: '',
    image: '',
    command: '',
    env: [{ key: newKey(), name: 'TARGET_URL', value: '' }],
    cpu: '0.5',
    memory: '512',
    pids: '128',
    timeout: '2 min',
    silence: '60 s',
    schedules: [newSchedule('')],
  }
}

export function newSchedule(pool: string): ScheduleDraft {
  return { key: newKey(), id: '', cron: '*/5 * * * *', timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC', pool, enabled: true }
}

export function toDraft(scenario: Scenario, schedules: Schedule[]): Draft {
  const { spec } = scenario
  return {
    name: scenario.name,
    image: spec?.image ?? '',
    command: joinCommand(spec?.command ?? []),
    env: Object.entries(spec?.env ?? {})
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([name, value]) => ({ key: newKey(), name, value })),
    cpu: String((spec?.limits?.cpuMillis ?? 500) / 1000),
    memory: String(spec?.limits?.memoryMb ?? 512),
    pids: String(spec?.limits?.pids ?? 128),
    timeout: writeDuration(spec?.timeout ? durationMs(spec.timeout) : 120_000),
    silence: writeDuration(spec?.silenceTimeout ? durationMs(spec.silenceTimeout) : 60_000),
    schedules: schedules.map((s) => ({ key: newKey(), id: s.id, cron: s.cron, timezone: s.timezone, pool: s.pool, enabled: s.enabled })),
  }
}

/** Проверяет то, что сервер не смог бы связать с полем: числа, кавычки и
 * повторы. Границы значений знает сервер. */
export function toSpec(d: Draft): { spec: ScenarioSpec; errors: Errors } {
  const errors: Errors = {}
  const number = (key: 'cpu' | 'memory' | 'pids', whole: boolean): number => {
    const n = Number(d[key].trim().replace(',', '.'))
    if (d[key].trim() === '' || !Number.isFinite(n) || n <= 0 || (whole && !Number.isInteger(n))) {
      errors[key] = whole ? 'Enter a whole number' : 'Enter a number, for example 0.5'
      return 0
    }
    return n
  }
  const time = (key: 'timeout' | 'silence'): number => {
    const value = parseDuration(d[key])
    if (!value) errors[key] = 'Enter a time, for example 90 s or 2 min'
    return value ?? 0
  }
  if (!d.name.trim()) errors.name = 'Give the scenario a name'
  if (!d.image.trim()) errors.image = 'Enter the image to run'
  let command: string[] = []
  try {
    command = splitCommand(d.command)
  } catch (e) {
    errors.command = (e as Error).message
  }
  const env: Record<string, string> = {}
  for (const v of d.env) {
    const name = v.name.trim()
    if (!name && !v.value) continue
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) errors[`env${v.key}`] = 'Use letters, digits and underscore'
    else if (name in env) errors[`env${v.key}`] = `${name} is set twice`
    else env[name] = v.value
  }
  const timeout = time('timeout')
  const silence = time('silence')
  if (timeout && silence > timeout) errors.silence = 'Must not be longer than the whole run'
  for (const s of d.schedules) {
    if (!s.pool.trim()) errors[`pool${s.key}`] = 'Choose where to run'
  }
  const spec = create(ScenarioSpecSchema, {
    image: d.image.trim(),
    command,
    env,
    limits: create(LimitsSchema, { cpuMillis: Math.round(number('cpu', false) * 1000), memoryMb: number('memory', true), pids: number('pids', true) }),
    timeout: durationFromMs(timeout),
    silenceTimeout: durationFromMs(silence),
  })
  return { spec, errors }
}
