import { create } from '@bufbuild/protobuf'
import { durationFromMs, type Timestamp, timestampFromMs, timestampMs } from '@bufbuild/protobuf/wkt'
import { type Scenario, ScenarioSchema } from '../gen/canaryguard/v1/control_pb.ts'
import { type Percentiles, PercentilesSchema, StepBucketSchema, StepStatsSchema } from '../gen/canaryguard/v1/history_pb.ts'
import { type Run, RunSchema, RunStatus, type Schedule, ScheduleSchema } from '../gen/canaryguard/v1/scheduler_pb.ts'

export const MINUTE = 60_000
export const stamp = (t: Timestamp | undefined): number => (t ? timestampMs(t) : 0)
export const NOW = Date.now()

/** Повторяемый случайный ряд: снимки экранов не меняются от запуска к запуску. */
export function random(seed: number): () => number {
  let a = seed
  return () => {
    a = (a + 0x6d2b79f5) | 0
    let t = Math.imul(a ^ (a >>> 15), 1 | a)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

export const STEPS: [milestone: string, name: string, ms: number][] = [
  ['Storefront', 'Open home page', 620],
  ['Storefront', 'Search product', 480],
  ['Cart', 'Add to cart', 350],
  ['Cart', 'Open cart', 410],
  ['Payment', 'Enter card', 530],
  ['Payment', 'Pay', 1500],
  ['Payment', 'See receipt', 460],
]

export interface MockRun {
  run: Run
  steps: { milestone: string; name: string; ms: number; ok: boolean }[]
}

const uuid = (group: number, n: number) => `0199${group.toString(16).padStart(4, '0')}-0000-7000-8000-${n.toString(16).padStart(12, '0')}`
export const SHOP = uuid(1, 1)
export const BLOG = uuid(1, 2)

interface Plan {
  name: string
  cron: string
  every: number
  pool: string
  steps: number // сколько шагов из STEPS
  scale: number
  outcome: (index: number, last: number) => [RunStatus, number, string] | undefined
}

const lost: [RunStatus, number, string] = [RunStatus.LOST, 3, 'agent stopped responding']
const PLANS: Plan[] = [
  {
    name: 'Checkout', cron: '* * * * *', every: 1, pool: 'fog', steps: 7, scale: 1,
    outcome: (i, last) => {
      const back = last - i
      if (back < 6 || back === 8 || back === 10) return [RunStatus.FAILED, 5, 'Pay: payment service answered 502']
      if (i >= 322 && i <= 333) return lost
      if (i >= 688 && i <= 690) return [RunStatus.FAILED, 1, "Search product: search for 'lamp' found nothing"]
      if (i === 1058 || i === 1059) return [RunStatus.TIMED_OUT, 4, 'no activity for 60 s']
      return undefined
    },
  },
  { name: 'Delivery quotes', cron: '* * * * *', every: 1, pool: 'cloud', steps: 2, scale: 0.6, outcome: (i, last) => ([0, 2, 21, 40].includes(last - i) ? [RunStatus.TIMED_OUT, 1, 'no activity for 60 s'] : undefined) },
  { name: 'Sign in', cron: '*/5 * * * *', every: 5, pool: 'cloud', steps: 4, scale: 0.8, outcome: () => undefined },
  { name: 'Product search', cron: '* * * * *', every: 1, pool: 'fog', steps: 2, scale: 0.45, outcome: (i, last) => (last - i === 17 ? [RunStatus.FAILED, 1, 'Search product: expected 200, got 500'] : undefined) },
  { name: 'Order status', cron: '*/5 * * * *', every: 5, pool: 'cloud', steps: 1, scale: 0.5, outcome: (i, last) => (last - i === 30 ? [RunStatus.FAILED, 0, 'Open home page: expected 200, got 503'] : undefined) },
  { name: 'Refunds API', cron: '*/15 * * * *', every: 15, pool: 'cloud', steps: 3, scale: 0.6, outcome: () => undefined },
]

export const scenarios: Scenario[] = [...PLANS.map((p) => p.name), 'Gift cards'].map((name, i) =>
  create(ScenarioSchema, {
    id: uuid(2, i + 1),
    projectId: SHOP,
    name,
    createdAt: timestampFromMs(NOW - 20 * 86_400_000),
    spec: {
      image: 'canaryguard/canary-http:local',
      command: [],
      env: { TARGET_URL: 'https://shop.example.com', SHOP_PASSWORD: '${secret:SHOP_PASSWORD}' },
      limits: { cpuMillis: 500, memoryMb: 256, pids: 64 },
      timeout: durationFromMs(120_000),
      silenceTimeout: durationFromMs(60_000),
    },
  }),
)

export const schedules: Schedule[] = PLANS.map((p, i) =>
  create(ScheduleSchema, {
    id: uuid(3, i + 1),
    projectId: SHOP,
    scenarioId: uuid(2, i + 1),
    cron: p.cron,
    timezone: 'Europe/Moscow',
    pool: p.pool,
    enabled: true,
    nextRunAt: timestampFromMs(NOW + p.every * MINUTE - 40_000),
  }),
)

function simulate(plan: Plan, index: number): MockRun[] {
  const next = random(index + 7)
  const count = Math.floor((24 * 60) / plan.every)
  return Array.from({ length: count }, (_, i) => {
    const at = NOW - (count - 1 - i) * plan.every * MINUTE - 40_000 - index * 3000
    const wave = 1 + 0.18 * Math.sin(((new Date(at).getHours() - 9) / 24) * 2 * Math.PI)
    const slowPay = plan.name === 'Checkout' ? 1 + 1.7 * Math.min(Math.max(0, (i - (count - 90)) / 80), 1) : 1
    const bad = plan.outcome(i, count - 1)
    const steps = STEPS.slice(0, plan.steps).map(([milestone, name, base]) => ({
      milestone,
      name,
      ok: true,
      ms: Math.round(base * plan.scale * wave * (0.75 + 0.5 * next() + (next() > 0.96 ? 0.8 : 0)) * (name === 'Pay' ? slowPay : 1)),
    }))
    const status = bad?.[0] ?? RunStatus.PASSED
    if (bad) {
      steps.length = Math.min(bad[1] + 1, steps.length)
      const last = steps.at(-1)
      if (last) Object.assign(last, { ok: false, ms: status === RunStatus.FAILED ? 5010 + Math.round(next() * 60) : 60_000 })
    }
    const took = steps.reduce((sum, s) => sum + s.ms, 240)
    return {
      steps,
      run: create(RunSchema, {
        id: uuid(16 + index, i + 1),
        projectId: SHOP,
        scenarioId: uuid(2, index + 1),
        scheduleId: uuid(3, index + 1),
        pool: plan.pool,
        status,
        reason: bad?.[2] ?? '',
        scheduledAt: timestampFromMs(at),
        startedAt: timestampFromMs(at + 200),
        finishedAt: timestampFromMs(at + 200 + took),
        agent: plan.pool === 'fog' ? 'fog-laptop' : `cloud-${1 + (i % 2)}`,
        revision: 3,
      }),
    }
  })
}

export const runs: MockRun[] = PLANS.flatMap(simulate).sort((a, b) => stamp(a.run.scheduledAt) - stamp(b.run.scheduledAt))

function percentiles(values: number[]): Percentiles | undefined {
  if (values.length === 0) return undefined
  const v = values.toSorted((a, b) => a - b)
  const at = (q: number) => {
    const p = (v.length - 1) * q
    const low = v[Math.floor(p)] ?? 0
    return low + ((v[Math.ceil(p)] ?? low) - low) * (p % 1)
  }
  return create(PercentilesSchema, { p50Ms: at(0.5), p95Ms: at(0.95), p99Ms: at(0.99) })
}

export interface Sample {
  at: number
  ms: number
  ok: boolean
}

const BUCKETS = 48

export function stats(milestone: string, step: string, samples: Sample[], start: number, length: number) {
  const describe = (list: Sample[]) => {
    const latency = percentiles(list.filter((s) => s.ok).map((s) => s.ms))
    return { ...(latency ? { latency } : {}), passed: list.filter((s) => s.ok).length, failed: list.filter((s) => !s.ok).length }
  }
  const size = length / BUCKETS
  const buckets = Array.from({ length: BUCKETS }, (_, i) =>
    create(StepBucketSchema, { start: timestampFromMs(start + i * size), ...describe(samples.filter((s) => Math.floor((s.at - start) / size) === i)) }),
  )
  return create(StepStatsSchema, { milestone, step, ...describe(samples), buckets })
}
