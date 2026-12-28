import { type Run, RunStatus } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { type Step, StepStatus, type WatchRunResponse } from '../gen/canaryguard/v1/history_pb.ts'
import { LogLevel } from '../gen/canaryguard/v1/telemetry_pb.ts'
import { ms } from './format.ts'

export interface StepView {
  milestone: string
  name: string
  status: 'running' | 'passed' | 'failed'
  startedAt: number
  duration: number
  error: string
}

export interface LogView {
  position: bigint
  time: number
  level: 'debug' | 'info' | 'warn' | 'error'
  text: string
}

export interface FileView {
  id: string
  name: string
  type: string
  size: number
}

export interface RunState {
  /** Последняя полученная позиция. С неё продолжаем после обрыва. */
  position: bigint
  steps: StepView[]
  logs: LogView[]
  files: FileView[]
  finished?: Run
  firstEventAt?: number
}

export const EMPTY: RunState = { position: 0n, steps: [], logs: [], files: [] }

const LEVELS: Record<LogLevel, LogView['level']> = {
  [LogLevel.UNSPECIFIED]: 'info',
  [LogLevel.DEBUG]: 'debug',
  [LogLevel.INFO]: 'info',
  [LogLevel.WARN]: 'warn',
  [LogLevel.ERROR]: 'error',
}

/** Добавляет пачку сообщений потока. Повтор уже полученного ничего не меняет. */
export function reduce(state: RunState, updates: WatchRunResponse[]): RunState {
  const next: RunState = { ...state, steps: [...state.steps], logs: state.logs, files: state.files }
  const logs: LogView[] = []
  for (const { update } of updates) {
    if (update.case === 'finished') {
      if (!next.finished || update.value.revision >= next.finished.revision) next.finished = update.value
      continue
    }
    if (update.case !== 'event' || update.value.position <= next.position) continue
    const { position, event } = update.value
    next.position = position
    if (!event) continue
    const time = ms(event.time) ?? 0
    next.firstEventAt ??= time
    const { kind } = event
    switch (kind.case) {
      case 'logChunk':
        logs.push({ position, time, level: LEVELS[kind.value.level], text: kind.value.text })
        break
      case 'fileAttached': {
        const { fileId, name, contentType, size } = kind.value
        next.files = [...next.files, { id: fileId, name, type: contentType, size }]
        break
      }
      case 'stepStart':
      case 'stepPass':
      case 'stepFail': {
        const { step, milestone } = kind.value
        const i = next.steps.findIndex((s) => s.name === step && s.milestone === milestone)
        const seen = next.steps[i]
        const shown: StepView =
          kind.case === 'stepStart'
            ? started(seen, milestone, step, time)
            : ended(seen, milestone, step, time, kind.value.durationMs, kind.case === 'stepFail' ? kind.value.error : undefined)
        if (seen) next.steps[i] = shown
        else next.steps.push(shown)
        break
      }
    }
  }
  if (logs.length > 0) next.logs = state.logs.concat(logs)
  return next
}

function started(seen: StepView | undefined, milestone: string, name: string, time: number): StepView {
  // Начало может прийти позже конца: события шлют из разных потоков.
  if (seen && seen.status !== 'running') return seen
  return { milestone, name, status: 'running', startedAt: time, duration: 0, error: '' }
}

function ended(seen: StepView | undefined, milestone: string, name: string, time: number, took: number, error?: string): StepView {
  const startedAt = seen?.status === 'running' ? seen.startedAt : time - took
  return {
    milestone,
    name,
    status: error === undefined ? 'passed' : 'failed',
    startedAt,
    duration: took || Math.max(time - startedAt, 0),
    error: error ?? '',
  }
}

export function settle(steps: StepView[], run: Run | undefined): StepView[] {
  if (!run || run.status === RunStatus.PASSED || !isOver(run.status)) return steps
  const end = ms(run.finishedAt) ?? 0
  return steps.map((s) => (s.status === 'running' ? { ...s, status: 'failed', duration: Math.max(end - s.startedAt, 0), error: run.reason } : s))
}

const isOver = (s: RunStatus) => s >= RunStatus.PASSED

/** Для старых запусков, у которых остались только шаги. */
export function fromStored(step: Step): StepView {
  return {
    milestone: step.milestone,
    name: step.name,
    status: step.status === StepStatus.PASSED ? 'passed' : step.status === StepStatus.FAILED ? 'failed' : 'running',
    startedAt: ms(step.startedAt) ?? 0,
    duration: step.durationMs,
    error: step.error,
  }
}

/** Из двух версий запуска верна та, у которой больше revision. */
export function newest(a: Run | undefined, b: Run | undefined): Run | undefined {
  if (!a || !b) return a ?? b
  return b.revision > a.revision ? b : a
}
