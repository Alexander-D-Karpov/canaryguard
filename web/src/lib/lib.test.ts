import { create } from '@bufbuild/protobuf'
import { timestampFromMs } from '@bufbuild/protobuf/wkt'
import { describe, expect, it } from 'vitest'
import { WatchRunResponseSchema, type WatchRunResponse } from '../gen/canaryguard/v1/history_pb.ts'
import { RunStatus, RunSchema } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { EventSchema, type Event } from '../gen/canaryguard/v1/telemetry_pb.ts'
import { joinCommand, splitCommand } from './command.ts'
import { describeCron } from './cron.ts'
import { ago, bytes, DAY, duration, HOUR, MINUTE, parseDuration, plural, ratio, until, writeDuration } from './format.ts'
import { EMPTY, newest, reduce, settle } from './run-state.ts'
import { axis, barHeight, linePath, ticks } from './scale.ts'

const T = Date.UTC(2026, 11, 27, 12)

function event(position: number, at: number, kind: Event['kind']): WatchRunResponse {
  return create(WatchRunResponseSchema, {
    update: { case: 'event', value: { position: BigInt(position), event: create(EventSchema, { id: `e${position}`, time: timestampFromMs(T + at), kind }) } },
  })
}
const start = (position: number, at: number, step: string) => event(position, at, { case: 'stepStart', value: { $typeName: 'canaryguard.v1.StepStart', step, milestone: 'M' } })
const pass = (position: number, at: number, step: string, durationMs: number) =>
  event(position, at, { case: 'stepPass', value: { $typeName: 'canaryguard.v1.StepPass', step, milestone: 'M', durationMs } })
const fail = (position: number, at: number, step: string, error: string) =>
  event(position, at, { case: 'stepFail', value: { $typeName: 'canaryguard.v1.StepFail', step, milestone: 'M', durationMs: 0, error } })
const line = (position: number, text: string) => event(position, position, { case: 'logChunk', value: { $typeName: 'canaryguard.v1.LogChunk', text, level: 2, step: '', milestone: '' } })
const over = (status: RunStatus, revision: number, reason = '') =>
  create(WatchRunResponseSchema, { update: { case: 'finished', value: create(RunSchema, { status, revision, reason, finishedAt: timestampFromMs(T + 9000) }) } })

describe('состояние запуска', () => {
  it('собирает шаги, логи и итог', () => {
    const s = reduce(EMPTY, [start(3, 0, 'Open'), line(4, 'GET /'), pass(7, 900, 'Open', 800), start(9, 1000, 'Pay'), fail(12, 3000, 'Pay', '502'), over(RunStatus.FAILED, 3, 'Pay: 502')])
    expect(s.steps).toEqual([
      { milestone: 'M', name: 'Open', status: 'passed', startedAt: T, duration: 800, error: '' },
      { milestone: 'M', name: 'Pay', status: 'failed', startedAt: T + 1000, duration: 2000, error: '502' },
    ])
    expect(s.logs.map((l) => l.text)).toEqual(['GET /'])
    expect(s.position).toBe(12n)
    expect(s.finished?.reason).toBe('Pay: 502')
  })

  it('после переподключения не повторяет полученное', () => {
    const once = reduce(EMPTY, [start(1, 0, 'Open'), line(2, 'a'), line(5, 'b')])
    const twice = reduce(once, [line(2, 'a'), line(5, 'b'), line(6, 'c')])
    expect(twice.logs.map((l) => l.text)).toEqual(['a', 'b', 'c'])
    expect(once.logs).toHaveLength(2)
  })

  it('конец раньше начала и конец без начала', () => {
    const s = reduce(EMPTY, [pass(1, 900, 'Open', 400), start(2, 500, 'Open'), pass(3, 2000, 'Only end', 300)])
    expect(s.steps.map((x) => [x.name, x.status, x.startedAt - T, x.duration])).toEqual([
      ['Open', 'passed', 500, 400],
      ['Only end', 'passed', 1700, 300],
    ])
  })

  it('берёт более новую версию итога', () => {
    let s = reduce(EMPTY, [start(1, 0, 'Pay'), over(RunStatus.LOST, 3, 'agent stopped responding')])
    expect(settle(s.steps, s.finished)[0]).toMatchObject({ status: 'failed', error: 'agent stopped responding', duration: 9000 })
    s = reduce(s, [pass(2, 700, 'Pay', 700), over(RunStatus.PASSED, 4)])
    s = reduce(s, [over(RunStatus.LOST, 3)])
    expect(s.finished?.status).toBe(RunStatus.PASSED)
    expect(settle(s.steps, s.finished)[0]).toMatchObject({ status: 'passed', duration: 700 })
    expect(newest(create(RunSchema, { revision: 2 }), s.finished)?.revision).toBe(4)
  })
})

describe('текст', () => {
  it('длительность', () => {
    expect([0, 184, 999.4, 999.6, 6200, 99_900, 125_000, 120_000, 3 * HOUR + 5 * MINUTE].map(duration)).toEqual([
      '0 ms', '184 ms', '999 ms', '1.0 s', '6.2 s', '99.9 s', '2 min 5 s', '2 min', '3 h 5 min',
    ])
  })
  it('давно ли и скоро ли', () => {
    expect([1000, 40_000, 2 * MINUTE, 5 * HOUR, 30 * HOUR].map((d) => ago(T - d, T))).toEqual(['Just now', '40 s ago', '2 min ago', '5 h ago', 'Yesterday'])
    expect([20_000, 3 * MINUTE, 5 * HOUR].map((d) => until(T + d, T))).toEqual(['in 20 s', 'in 3 min', 'in 5 h'])
  })
  it('доля никогда не округляется до 100%', () => {
    expect([1, 0.9999, 0.991, 0, undefined].map(ratio)).toEqual(['100%', '99.9%', '99.1%', '0.0%', 'No data'])
  })
  it('размер и число', () => {
    expect([900, 184 * 1024, 1.25 * 1024 * 1024].map(bytes)).toEqual(['900 B', '184 KB', '1.3 MB'])
    expect([plural(1, 'run'), plural(1428, 'run')]).toEqual(['1 run', '1,428 runs'])
  })
  it('длительность в форме', () => {
    expect(['90', '90 s', '2 min', '1m30s', '1 h', '0.5 min', '2 minutes'].map(parseDuration)).toEqual([90_000, 90_000, 120_000, 90_000, HOUR, 30_000, 120_000])
    expect(['', 'x', '0', '-5', '5 parrots', '2 min x'].map(parseDuration)).toEqual([undefined, undefined, 0, undefined, undefined, undefined])
    expect([60_000, 120_000, 90_000].map(writeDuration)).toEqual(['60 s', '2 min', '90 s'])
  })
  it('расписание', () => {
    expect(['* * * * *', '*/5 * * * *', '0 * * * *', '30 * * * *', '5 9 * * *', '0 9 * * 1-5'].map(describeCron)).toEqual([
      'Every minute', 'Every 5 minutes', 'Every hour', 'Every hour at :30', 'Every day at 09:05', '0 9 * * 1-5',
    ])
  })
  it('команда', () => {
    const text = `python canary.py --name 'two words' "a \\"b\\"" ''`
    expect(splitCommand(text)).toEqual(['python', 'canary.py', '--name', 'two words', 'a "b"', ''])
    for (const args of [['sh', '-c', `echo "it's"; ls`], ['a b', ''], []]) expect(splitCommand(joinCommand(args))).toEqual(args)
    expect(() => splitCommand(`echo 'x`)).toThrow('not closed')
  })
})

describe('графики', () => {
  it('деления круглые и накрывают максимум', () => {
    expect(ticks(9800)).toEqual([0, 2000, 4000, 6000, 8000, 10000])
    expect(ticks(430)).toEqual([0, 100, 200, 300, 400, 500])
    expect(ticks(0)).toEqual([0, 1000])
    for (const max of [1, 7, 33, 101, 2499, 12_345, 1e6]) {
      const t = ticks(max)
      expect(t.at(-1)).toBeGreaterThanOrEqual(max)
      expect(t.length).toBeLessThanOrEqual(6)
    }
  })
  it('линия рвётся на пустых отрезках', () => {
    expect(linePath([0, 100, undefined, 50], 100, 400, 200)).toEqual({ line: 'M50.0 200.0L150.0 0.0', dots: 'M350.0 100.0h0.01' })
    expect(linePath([undefined, undefined], 100)).toEqual({ line: '', dots: '' })
  })
  it('подписи времени не выходят за край', () => {
    for (const length of [DAY / 24, DAY, 7 * DAY, 30 * DAY]) {
      const labels = axis(T - length, T)
      expect(labels.length).toBeGreaterThanOrEqual(5)
      expect(labels.length).toBeLessThanOrEqual(8)
      expect(labels.every((l) => l.left >= 2 && l.left <= 98)).toBe(true)
    }
  })
  it('столбик всегда виден', () => {
    expect([barHeight(0, 1000), barHeight(1000, 1000), barHeight(5, 0)]).toEqual([12, 88, 12])
  })
})
