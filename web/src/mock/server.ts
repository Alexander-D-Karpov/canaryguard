import { create } from '@bufbuild/protobuf'
import { durationMs, timestampFromMs } from '@bufbuild/protobuf/wkt'
import { Code, ConnectError, createRouterTransport, type Interceptor, type Transport } from '@connectrpc/connect'
import { type ApiKey, ApiKeySchema, AuthService, KeyService } from '../gen/canaryguard/v1/auth_pb.ts'
import { type Project, ProjectSchema, ProjectService, ScenarioSchema, ScenarioService, type Secret, SecretSchema, SecretService } from '../gen/canaryguard/v1/control_pb.ts'
import { HistoryService, RunPointSchema, ScenarioHealthSchema, StepStatus, TallySchema, type WatchRunResponse, WatchRunResponseSchema } from '../gen/canaryguard/v1/history_pb.ts'
import { AlertKind, type Channel, ChannelSchema, ChannelService, type Delivery, DeliverySchema, DeliveryStatus } from '../gen/canaryguard/v1/notifier_pb.ts'
import { AgentSchema, AgentService, type Run, RunSchema, RunService, RunStatus, ScheduleSchema, ScheduleService } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { type Event, LogLevel } from '../gen/canaryguard/v1/telemetry_pb.ts'
import { signedOut } from '../lib/api.ts'
import { BLOG, MINUTE, NOW, type MockRun, runs, type Sample, scenarios, schedules, SHOP, stamp, stats, STEPS } from './data.ts'

const now = () => Date.now()
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))
let serial = 1000
const newId = () => `0199ffff-0000-7000-8000-${(++serial).toString(16).padStart(12, '0')}`
const at = (ms: number) => timestampFromMs(Math.round(ms))
const missing = (what: string) => new ConnectError(`${what} not found`, Code.NotFound)

function find<T>(list: T[], match: (x: T) => boolean, what: string): T {
  const found = list.find(match)
  if (!found) throw missing(what)
  return found
}

const projects: Project[] = [
  create(ProjectSchema, { id: SHOP, name: 'Shop', description: 'Storefront, cart and payments', createdAt: at(NOW - 40 * 86_400_000) }),
  create(ProjectSchema, { id: BLOG, name: 'Blog', createdAt: at(NOW - 5 * 86_400_000) }),
]
const secrets = new Map<string, Secret[]>([[SHOP, [create(SecretSchema, { name: 'SHOP_PASSWORD', updatedAt: at(NOW - 3 * 86_400_000) })]]])
const keys: ApiKey[] = [
  create(ApiKeySchema, { id: 'k1', name: 'GitHub Actions', prefix: 'cg_9xKd', grant: { scopes: ['runs:read', 'runs:start'], projectIds: [SHOP] }, expiresAt: at(NOW + 75 * 86_400_000), lastUsedAt: at(NOW - 4 * MINUTE) }),
  create(ApiKeySchema, { id: 'k2', name: 'fog-laptop', prefix: 'cg_7fQ2', grant: { scopes: ['jobs:execute'], pools: ['fog'] }, lastUsedAt: at(NOW) }),
  create(ApiKeySchema, { id: 'k3', name: 'Grafana export', prefix: 'cg_2mBw', grant: { scopes: ['runs:read'], projectIds: [SHOP, BLOG] }, expiresAt: at(NOW + 36 * 86_400_000), lastUsedAt: at(NOW - 30 * 60 * MINUTE) }),
]
const channels: Channel[] = [
  create(ChannelSchema, { id: 'c1', projectId: SHOP, name: 'On-call chat', enabled: true, failureThreshold: 2, target: { kind: { case: 'telegram', value: { chatId: '-1002223334445' } } } }),
  create(ChannelSchema, { id: 'c2', projectId: SHOP, name: '#shop-alerts', enabled: true, failureThreshold: 1, target: { kind: { case: 'slack', value: {} } } }),
  create(ChannelSchema, { id: 'c3', projectId: SHOP, name: 'Incident bot', enabled: false, failureThreshold: 5, target: { kind: { case: 'webhook', value: { url: 'https://bot.example.com/hook' } } } }),
]
const deliveries: Delivery[] = (
  [
    [6, AlertKind.FAILURE, 'c1', DeliveryStatus.SENT, 1, ''],
    [7, AlertKind.FAILURE, 'c2', DeliveryStatus.PENDING, 4, 'HTTP 503'],
    [11, AlertKind.FAILURE, 'c2', DeliveryStatus.SENT, 2, ''],
    [380, AlertKind.RECOVERY, 'c1', DeliveryStatus.SENT, 1, ''],
    [382, AlertKind.FAILURE, 'c1', DeliveryStatus.SENT, 1, ''],
    [750, AlertKind.RECOVERY, 'c2', DeliveryStatus.FAILED, 1, 'HTTP 404: no_service'],
  ] as const
).map(([ago, kind, channelId, status, attempts, lastError], i) =>
  create(DeliverySchema, {
    id: `d${i}`, kind, channelId, status, attempts, lastError, scenarioId: scenarios[0]?.id ?? '', scenarioName: 'Checkout',
    runId: runs.findLast((r) => r.run.scenarioId === scenarios[0]?.id && stamp(r.run.finishedAt) < NOW - ago * MINUTE)?.run.id ?? '',
    createdAt: at(NOW - ago * MINUTE), nextAttemptAt: at(NOW + 3 * MINUTE),
  }),
)

const signedIn = () => sessionStorage.getItem('mock') !== 'out'
const session: Interceptor = (next) => async (req) => {
  await sleep(30)
  if (!signedIn() && req.service.typeName !== AuthService.typeName) {
    signedOut.dispatchEvent(new Event('out'))
    throw new ConnectError('credentials are missing', Code.Unauthenticated)
  }
  return next(req)
}

const windowStart = (length: number) => Math.ceil(now() / MINUTE) * MINUTE - length
const counted = (s: RunStatus) => s === RunStatus.PASSED || s === RunStatus.FAILED || s === RunStatus.TIMED_OUT

function tally(list: Run[]) {
  const n = (s: RunStatus) => list.filter((r) => r.status === s).length
  const t = { passed: n(RunStatus.PASSED), failed: n(RunStatus.FAILED), timedOut: n(RunStatus.TIMED_OUT) }
  const all = t.passed + t.failed + t.timedOut
  return { tally: create(TallySchema, { ...t, excluded: list.filter((r) => r.finishedAt && !counted(r.status)).length }), ...(all ? { ratio: t.passed / all } : {}) }
}

const took = (r: Run) => stamp(r.finishedAt) - stamp(r.startedAt)

const live = new Map<string, { events: WatchRunResponse[]; wake: Set<() => void> }>()

function message(position: number, time: number, kind: Event['kind']): WatchRunResponse {
  return create(WatchRunResponseSchema, { update: { case: 'event', value: { position: BigInt(position), event: { id: `e${position}`, time: at(time), kind } } } })
}
const chunk = (text: string, level = LogLevel.INFO): Event['kind'] => ({ case: 'logChunk', value: { $typeName: 'canaryguard.v1.LogChunk', text, level, step: '', milestone: '' } })

function* story(m: MockRun): Generator<[delay: number, kind: Event['kind']]> {
  const lines: Record<string, string> = {
    'Open home page': 'GET / 200', 'Search product': 'GET /api/products?q=lamp 200, found 2 products', 'Add to cart': 'POST /api/carts/items 201',
    'Open cart': 'GET /api/carts/7f3a 200, total $39.00', 'Enter card': 'POST /api/cards 201', Pay: 'POST /api/orders 201', 'See receipt': 'GET /api/orders/91c2 200',
  }
  yield [0, chunk('checking https://shop.example.com')]
  for (const s of m.steps) {
    const step = { step: s.name, milestone: s.milestone }
    yield [0, { case: 'stepStart', value: { $typeName: 'canaryguard.v1.StepStart', ...step } }]
    yield [s.ms * 0.8, chunk(s.ok ? (lines[s.name] ?? '') : `POST /api/orders ${m.run.status === RunStatus.FAILED ? '502' : 'sent, no answer yet'}`)]
    if (s.ok) yield [s.ms * 0.2, { case: 'stepPass', value: { $typeName: 'canaryguard.v1.StepPass', ...step, durationMs: s.ms } }]
    else if (m.run.status === RunStatus.FAILED) {
      const error = m.run.reason.replace(/^[^:]+: /, '')
      yield [s.ms * 0.2, chunk(`Traceback (most recent call last):\n  File "/app/canary.py", line 112, in payment\n    order = api("POST", "/api/orders", body, want=201)\nAssertionError: ${error}`, LogLevel.ERROR)]
      yield [0, { case: 'fileAttached', value: { $typeName: 'canaryguard.v1.FileAttached', fileId: 'f1', name: 'Pay.png', contentType: 'image/png', size: 184_320, step: s.name, milestone: s.milestone } }]
      yield [0, { case: 'fileAttached', value: { $typeName: 'canaryguard.v1.FileAttached', fileId: 'f2', name: 'network.har', contentType: 'text/plain; charset=utf-8', size: 1_258_291, step: s.name, milestone: s.milestone } }]
      yield [0, { case: 'stepFail', value: { $typeName: 'canaryguard.v1.StepFail', ...step, durationMs: s.ms, error } }]
    }
  }
}

function past(m: MockRun): WatchRunResponse[] {
  const out: WatchRunResponse[] = []
  let time = stamp(m.run.startedAt) + 200
  let position = 10
  for (const [delay, kind] of story(m)) {
    time += delay
    out.push(message((position += 3), time, kind))
  }
  out.push(create(WatchRunResponseSchema, { update: { case: 'finished', value: m.run } }))
  return out
}

async function perform(m: MockRun): Promise<void> {
  const log = live.get(m.run.id)
  if (!log) return
  const say = (r: WatchRunResponse) => {
    log.events.push(r)
    for (const w of log.wake) w()
  }
  await sleep(900)
  Object.assign(m.run, { status: RunStatus.RUNNING, agent: 'fog-laptop', startedAt: at(now()), revision: 2 })
  let position = 10
  for (const [delay, kind] of story(m)) {
    await sleep(delay)
    say(message((position += 3), now(), kind))
  }
  Object.assign(m.run, { status: RunStatus.PASSED, finishedAt: at(now()), revision: 3 })
  say(create(WatchRunResponseSchema, { update: { case: 'finished', value: m.run } }))
}

/** 50 000 строк для проверки прокрутки: /runs/big. */
function bigRun(): WatchRunResponse[] {
  const start = NOW - 10 * MINUTE
  const out = Array.from({ length: 50_000 }, (_, i) => message(i + 1, start + i * 10, chunk(`line ${i} ${'item '.repeat(i % 40)}`, i % 97 === 0 ? LogLevel.WARN : LogLevel.INFO)))
  out.push(create(WatchRunResponseSchema, { update: { case: 'finished', value: big } }))
  return out
}
const big = create(RunSchema, {
  id: 'big', projectId: SHOP, scenarioId: scenarios[0]?.id ?? '', pool: 'fog', status: RunStatus.PASSED, agent: 'fog-laptop', revision: 3,
  scheduledAt: at(NOW - 10 * MINUTE), startedAt: at(NOW - 10 * MINUTE), finishedAt: at(NOW - MINUTE),
})

const runOf = (id: string): MockRun => (id === 'big' ? { run: big, steps: [] } : find(runs, (r) => r.run.id === id, `run ${id}`))

export function mockTransport(): Transport {
  return createRouterTransport(
    ({ service }) => {
      service(AuthService, {
        login: ({ login, password }) => {
          if (login !== 'demo' || password !== 'demo') throw new ConnectError('wrong login or password', Code.Unauthenticated)
          sessionStorage.removeItem('mock')
          return { user: { id: 'u1', login } }
        },
        logout: () => {
          sessionStorage.setItem('mock', 'out')
          return {}
        },
        getMe: () => ({ user: { id: 'u1', login: 'demo' } }),
      })
      service(ProjectService, {
        listProjects: () => ({ projects }),
        createProject: ({ name, description }) => {
          if (projects.some((p) => p.name === name)) throw new ConnectError(`project "${name}" already exists`, Code.AlreadyExists)
          const project = create(ProjectSchema, { id: newId(), name, description, createdAt: at(now()) })
          projects.push(project)
          return { project }
        },
        updateProject: ({ id, name, description }) => ({ project: Object.assign(find(projects, (p) => p.id === id, 'project'), { name, description }) }),
        deleteProject: ({ id }) => {
          projects.splice(projects.findIndex((p) => p.id === id), 1)
          return {}
        },
      })
      service(ScenarioService, {
        listScenarios: ({ projectId }) => ({ scenarios: scenarios.filter((s) => s.projectId === projectId) }),
        getScenario: ({ id }) => ({ scenario: find(scenarios, (s) => s.id === id, `scenario ${id}`) }),
        createScenario: ({ projectId, name, spec }) => {
          if (scenarios.some((s) => s.name === name && s.projectId === projectId)) throw new ConnectError(`scenario "${name}" already exists in this project`, Code.AlreadyExists)
          const scenario = create(ScenarioSchema, { id: newId(), projectId, name, ...(spec ? { spec } : {}), createdAt: at(now()) })
          scenarios.push(scenario)
          return { scenario }
        },
        updateScenario: ({ id, name, spec }) => ({ scenario: Object.assign(find(scenarios, (s) => s.id === id, 'scenario'), { name, spec }) }),
        deleteScenario: ({ id }) => {
          scenarios.splice(scenarios.findIndex((s) => s.id === id), 1)
          return {}
        },
      })
      service(SecretService, {
        listSecrets: ({ projectId }) => ({ secrets: secrets.get(projectId) ?? [] }),
        putSecret: ({ projectId, name }) => {
          if (!/^[A-Z][A-Z0-9_]*$/.test(name)) throw new ConnectError(`name "${name}" must be 1 to 64 characters A-Z, 0-9 and underscore, starting with a letter`, Code.InvalidArgument)
          const secret = create(SecretSchema, { name, updatedAt: at(now()) })
          secrets.set(projectId, [...(secrets.get(projectId) ?? []).filter((s) => s.name !== name), secret])
          return { secret }
        },
        deleteSecret: ({ projectId, name }) => {
          secrets.set(projectId, (secrets.get(projectId) ?? []).filter((s) => s.name !== name))
          return {}
        },
      })
      service(KeyService, {
        listKeys: () => ({ keys }),
        createKey: ({ name, grant, expiresAt }) => {
          const key = create(ApiKeySchema, { id: newId(), name, prefix: 'cg_N3wK', createdAt: at(now()), ...(grant ? { grant } : {}), ...(expiresAt ? { expiresAt } : {}) })
          keys.unshift(key)
          return { key, secret: 'cg_N3wK4pQ7_9sVb2mXc8LdRt5YhJ1fGwZ6eUaKo' }
        },
        revokeKey: ({ id }) => {
          keys.splice(keys.findIndex((k) => k.id === id), 1)
          return {}
        },
      })
      service(ScheduleService, {
        listSchedules: ({ projectId, scenarioId }) => ({ schedules: schedules.filter((s) => s.projectId === projectId && (!scenarioId || s.scenarioId === scenarioId)) }),
        createSchedule: ({ scenarioId, cron, timezone, pool }) => {
          const { projectId } = find(scenarios, (s) => s.id === scenarioId, 'scenario')
          const schedule = create(ScheduleSchema, { id: newId(), projectId, scenarioId, cron, timezone, pool, enabled: true, nextRunAt: at(now() + 40_000) })
          schedules.push(schedule)
          return { schedule }
        },
        updateSchedule: ({ id, cron, timezone, pool, enabled }) => ({ schedule: Object.assign(find(schedules, (s) => s.id === id, 'schedule'), { cron, timezone, pool, enabled }) }),
        deleteSchedule: ({ id }) => {
          schedules.splice(schedules.findIndex((s) => s.id === id), 1)
          return {}
        },
        previewSchedule: ({ cron }) => {
          if (cron.trim().split(/\s+/).length !== 5) throw new ConnectError(`cron "${cron}" must have 5 fields`, Code.InvalidArgument)
          const step = Number(/^\*\/(\d+)/.exec(cron)?.[1] ?? (cron.startsWith('* ') ? 1 : 60)) * MINUTE
          const first = Math.ceil(now() / step) * step
          return { nextRuns: [first, first + step, first + 2 * step].map(at) }
        },
      })
      service(RunService, {
        startRun: ({ scenarioId, pool }) => {
          const { projectId } = find(scenarios, (s) => s.id === scenarioId, 'scenario')
          const run = create(RunSchema, { id: newId(), projectId, scenarioId, pool, status: RunStatus.QUEUED, scheduledAt: at(now()), revision: 1 })
          const m: MockRun = { run, steps: STEPS.map(([milestone, name, ms]) => ({ milestone, name, ms, ok: true })) }
          runs.push(m)
          live.set(run.id, { events: [], wake: new Set() })
          void perform(m)
          return { run }
        },
        getRun: ({ id }) => ({ run: runOf(id).run }),
        listRuns: ({ projectId, scenarioId, statuses, pageSize, pageToken }) => {
          const all = runs.map((r) => r.run).filter((r) => r.projectId === projectId && (!scenarioId || r.scenarioId === scenarioId) && (statuses.length === 0 || statuses.includes(r.status))).toReversed()
          const from = Number(pageToken || 0)
          const size = pageSize || 50
          return { runs: all.slice(from, from + size), nextPageToken: from + size < all.length ? String(from + size) : '' }
        },
      })
      service(AgentService, {
        listAgents: () => ({
          agents: [
            create(AgentSchema, { name: 'cloud-1', pool: 'cloud', running: 1, lastSeenAt: at(now() - 1000) }),
            create(AgentSchema, { name: 'cloud-2', pool: 'cloud', running: 0, lastSeenAt: at(now() - 4000) }),
            create(AgentSchema, { name: 'fog-laptop', pool: 'fog', running: 2, lastSeenAt: at(now()) }),
            create(AgentSchema, { name: 'fog-office', pool: 'fog', running: 0, lastSeenAt: at(NOW - 43 * MINUTE) }),
          ],
        }),
      })
      service(HistoryService, {
        getOverview: ({ projectId, window }) => {
          const start = windowStart(window ? durationMs(window) : 0)
          return {
            scenarios: scenarios
              .filter((s) => s.projectId === projectId)
              .flatMap((s) => {
                const all = runs.map((r) => r.run).filter((r) => r.scenarioId === s.id && r.finishedAt)
                if (all.length === 0) return []
                const inside = all.filter((r) => stamp(r.finishedAt) >= start)
                const good = inside.filter((r) => r.status === RunStatus.PASSED).map((r) => ({ at: 0, ms: took(r), ok: true }))
                const p95Ms = stats('', '', good, 0, 48).latency?.p95Ms
                return create(ScenarioHealthSchema, {
                  scenarioId: s.id, ...tally(inside), ...(p95Ms === undefined ? {} : { p95Ms }),
                  recent: all.slice(-60).map((r) => create(RunPointSchema, { runId: r.id, status: r.status, durationMs: took(r), reason: r.reason, ...(r.finishedAt ? { finishedAt: r.finishedAt } : {}) })),
                })
              }),
          }
        },
        getSla: ({ scenarioId, window }) => {
          const start = windowStart(window ? durationMs(window) : 0)
          const { tally: total, ...ratio } = tally(runs.map((r) => r.run).filter((r) => r.scenarioId === scenarioId && r.finishedAt && stamp(r.finishedAt) >= start))
          return { total, ...ratio }
        },
        getStepStats: ({ scenarioId, window }) => {
          const length = window ? durationMs(window) : 0
          const start = windowStart(length)
          const list = runs.filter((r) => r.run.scenarioId === scenarioId && counted(r.run.status) && stamp(r.run.finishedAt) >= start)
          const steps = new Map<string, Sample[]>()
          for (const r of list) for (const s of r.steps) steps.set(`${s.milestone}/${s.name}`, [...(steps.get(`${s.milestone}/${s.name}`) ?? []), { at: stamp(r.run.finishedAt), ms: s.ms, ok: s.ok }])
          return {
            run: stats('', '', list.map((r) => ({ at: stamp(r.run.finishedAt), ms: took(r.run), ok: r.run.status === RunStatus.PASSED })), start, length),
            steps: [...steps].map(([key, samples]) => stats(key.split('/')[0] ?? '', key.split('/')[1] ?? '', samples, start, length)),
          }
        },
        listSteps: ({ runId }) => {
          const m = runOf(runId)
          let time = stamp(m.run.startedAt)
          return {
            steps: m.steps.map((s) => {
              time += s.ms
              return { milestone: s.milestone, name: s.name, status: s.ok ? StepStatus.PASSED : StepStatus.FAILED, durationMs: s.ms, startedAt: at(time - s.ms), error: s.ok ? '' : m.run.reason }
            }),
          }
        },
        async *watchRun(requests, context) {
          for await (const { runId, after } of requests) {
            const m = runOf(runId)
            const log = live.get(runId)
            const events = log?.events ?? (runId === 'big' ? bigRun() : past(m))
            // Связь рвётся посреди запуска: страница должна это пережить.
            let budget = sessionStorage.getItem('mock-drops') ? 6 : Infinity
            for (let i = 0; !context.signal.aborted; i++) {
              const next = events[i]
              if (!next) {
                await new Promise<void>((done) => {
                  const wake = () => {
                    log?.wake.delete(wake)
                    done()
                  }
                  log?.wake.add(wake)
                  context.signal.addEventListener('abort', wake)
                })
                i--
                continue
              }
              if (next.update.case === 'event' && next.update.value.position <= after) continue
              if (budget-- <= 0) throw new ConnectError('connection lost', Code.Unavailable)
              yield next
            }
          }
        },
      })
      service(ChannelService, {
        listChannels: ({ projectId }) => ({ channels: channels.filter((c) => c.projectId === projectId) }),
        createChannel: ({ projectId, name, target, failureThreshold }) => {
          if (target?.kind.case === 'telegram' && !target.kind.value.botToken.includes(':')) throw new ConnectError('bot token must look like 123456789:AbC, take it from @BotFather', Code.InvalidArgument)
          const channel = create(ChannelSchema, { id: newId(), projectId, name, failureThreshold, enabled: true, ...(target ? { target } : {}) })
          channels.push(channel)
          return { channel }
        },
        updateChannel: ({ id, name, target, failureThreshold, enabled }) => ({ channel: Object.assign(find(channels, (c) => c.id === id, 'channel'), { name, target, failureThreshold, enabled }) }),
        deleteChannel: ({ id }) => {
          channels.splice(channels.findIndex((c) => c.id === id), 1)
          return {}
        },
        testChannel: async ({ id }) => {
          await sleep(300)
          return id === 'c2' ? { ok: false, detail: 'HTTP 404: no_service' } : { ok: true, detail: 'HTTP 200' }
        },
        listDeliveries: ({ projectId }) => ({ deliveries: projectId === SHOP ? deliveries : [] }),
      })
    },
    { transport: { interceptors: [session] } },
  )
}
