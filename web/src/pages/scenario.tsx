import { useQuery } from '@connectrpc/connect-query'
import { keepPreviousData, skipToken } from '@tanstack/react-query'
import { useEffect } from 'react'
import { Link, useParams } from 'react-router'
import { ScenarioService } from '../gen/canaryguard/v1/control_pb.ts'
import { type GetStepStatsResponse, HistoryService } from '../gen/canaryguard/v1/history_pb.ts'
import { RunService, ScheduleService } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { count, duration, ratio } from '../lib/format.ts'
import { useNow, useTitle } from '../lib/hooks.ts'
import { useProjects } from '../lib/project.tsx'
import { describeSchedules, nextRun } from '../lib/schedules.ts'
import { isFinal } from '../lib/status.ts'
import { useWindow } from '../lib/window.ts'
import { Answer, Empty, Problem } from '../parts/basics.tsx'
import { Icon } from '../parts/icon.tsx'
import { ResponseTime } from '../parts/response-time.tsx'
import { RunNow } from '../parts/run-now.tsx'
import { RunTable } from '../parts/run-table.tsx'
import { TimeRange } from '../parts/time-range.tsx'

const LATEST = 9

export function ScenarioPage() {
  const { id = '' } = useParams()
  return <OneScenario key={id} id={id} />
}

function OneScenario({ id }: { id: string }) {
  const now = useNow()
  const window = useWindow()
  const { list, current, select } = useProjects()
  const found = useQuery(ScenarioService.method.getScenario, { id })
  const scenario = found.data?.scenario
  const projectId = scenario?.projectId
  useTitle(scenario?.name ?? 'Scenario')
  // Ссылку могли открыть на сценарий другого проекта.
  useEffect(() => {
    if (projectId && projectId !== current?.id && list.some((p) => p.id === projectId)) select(projectId)
  }, [projectId, current?.id, list, select])

  const schedules = useQuery(ScheduleService.method.listSchedules, projectId ? { projectId, scenarioId: id } : skipToken, { refetchInterval: 10_000 })
  const runs = useQuery(RunService.method.listRuns, projectId ? { projectId, scenarioId: id, pageSize: LATEST } : skipToken, {
    refetchInterval: (q) => (q.state.data?.runs.some((r) => !isFinal(r.status)) ? 2000 : 10_000),
  })
  const sla = useQuery(HistoryService.method.getSla, { scenarioId: id, window }, { refetchInterval: 30_000, placeholderData: keepPreviousData })
  const stats = useQuery(HistoryService.method.getStepStats, { scenarioId: id, window }, { refetchInterval: 30_000, placeholderData: keepPreviousData })

  if (!scenario) return <Answer query={found}>{() => null}</Answer>
  const plans = schedules.data?.schedules ?? []
  const next = nextRun(plans, now)
  const total = sla.data?.total
  const counted = total ? total.passed + total.failed + total.timedOut : 0
  const project = list.find((p) => p.id === projectId)
  const everRan = counted > 0 || (total?.excluded ?? 0) > 0 || (runs.data?.runs.length ?? 0) > 0

  return (
    <>
      <div className="head">
        <div>
          <Link className="back" to="/">
            <Icon name="back" size={16} />
            {project?.name ?? 'Overview'}
          </Link>
          <h1>{scenario.name}</h1>
          <p className="muted">{schedules.data ? `${describeSchedules(plans)}${next ? `, ${next}` : ''}` : ' '}</p>
        </div>
        <div className="row">
          <TimeRange />
          <Link className="btn" to={`/scenarios/${id}/edit`}>
            <Icon name="edit" />
            Edit
          </Link>
          <RunNow scenarioId={id} pool={plans.find((s) => s.enabled)?.pool ?? plans[0]?.pool} />
        </div>
      </div>
      {sla.error && <Problem error={sla.error} retry={sla.refetch} />}
      {total && everRan && (
        <dl className="facts">
          <Fact name="Passed">{ratio(sla.data?.ratio)}</Fact>
          <Fact name="Typical run, p50">{latency(stats.data, 'p50Ms')}</Fact>
          <Fact name="Slow run, p95">{latency(stats.data, 'p95Ms')}</Fact>
          <Fact name="Failed or timed out">{`${count(total.failed + total.timedOut)} of ${count(counted)}`}</Fact>
          <Fact name="Not counted">{count(total.excluded)}</Fact>
        </dl>
      )}
      {stats.error && <Problem error={stats.error} retry={stats.refetch} />}
      {stats.data && counted > 0 && <ResponseTime stats={stats.data} now={now} />}
      <div className={stats.data?.steps.length ? 'half' : undefined}>
        {stats.data && stats.data.steps.length > 0 && <StepTable stats={stats.data} />}
        <section className="panel">
          <header>
            <h2>Latest runs</h2>
            {everRan && <Link to={`/runs?scenario=${id}`}>All runs</Link>}
          </header>
          <Answer query={runs}>
            {({ runs: latest }) =>
              latest.length ? (
                <RunTable runs={latest} now={now} />
              ) : (
                <Empty>
                  <p>{plans.some((s) => s.enabled) ? 'The first run is on its way.' : 'This scenario has not run yet. Start a run or add a schedule.'}</p>
                </Empty>
              )
            }
          </Answer>
        </section>
      </div>
    </>
  )
}

function Fact({ name, children }: { name: string; children: string }) {
  return (
    <div>
      <dt>{name}</dt>
      <dd>{children}</dd>
    </div>
  )
}

function latency(stats: GetStepStatsResponse | undefined, key: 'p50Ms' | 'p95Ms'): string {
  const value = stats?.run?.latency?.[key]
  return value === undefined ? 'No data' : duration(value)
}

function StepTable({ stats }: { stats: GetStepStatsResponse }) {
  return (
    <section className="panel">
      <header>
        <h2>Steps in detail</h2>
      </header>
      <table className="tbl">
        <thead>
          <tr>
            <th scope="col" style={{ width: '40%' }}>
              Step
            </th>
            <th scope="col" className="r">
              p50
            </th>
            <th scope="col" className="r">
              p95
            </th>
            <th scope="col" className="r wide">
              p99
            </th>
            <th scope="col" className="r">
              Failed
            </th>
          </tr>
        </thead>
        <tbody>
          {stats.steps.map((s) => (
            <tr key={`${s.milestone}/${s.step}`}>
              <th scope="row">
                {s.step}
                {s.milestone && <span className="muted under">{s.milestone}</span>}
              </th>
              <td className="r">{s.latency ? duration(s.latency.p50Ms) : ''}</td>
              <td className="r">{s.latency ? duration(s.latency.p95Ms) : ''}</td>
              <td className="r wide">{s.latency ? duration(s.latency.p99Ms) : ''}</td>
              <td className="r">{count(s.failed)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}
