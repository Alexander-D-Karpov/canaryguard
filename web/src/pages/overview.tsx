import { useQuery } from '@connectrpc/connect-query'
import { keepPreviousData } from '@tanstack/react-query'
import { Link } from 'react-router'
import { type Project, ScenarioService, type Scenario } from '../gen/canaryguard/v1/control_pb.ts'
import { HistoryService, type ScenarioHealth } from '../gen/canaryguard/v1/history_pb.ts'
import { RunStatus, type Schedule, ScheduleService } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { duration, ms, plural, ratio } from '../lib/format.ts'
import { useNow, useTitle } from '../lib/hooks.ts'
import { useProjects } from '../lib/project.tsx'
import { describeSchedules } from '../lib/schedules.ts'
import { look, word } from '../lib/status.ts'
import { useWindow } from '../lib/window.ts'
import { Ago, Answer, Empty, Loading, Problem } from '../parts/basics.tsx'
import { Icon, Mark } from '../parts/icon.tsx'
import { Strip, StripKey } from '../parts/strip.tsx'
import { TimeRange } from '../parts/time-range.tsx'

interface Row {
  scenario: Scenario
  health: ScenarioHealth | undefined
  schedules: Schedule[]
}

const latest = (h: ScenarioHealth) => h.recent.findLast((r) => r.status !== RunStatus.SKIPPED) ?? h.recent.at(-1)

export function Overview() {
  const { current, loading, error } = useProjects()
  useTitle(current?.name ?? 'Overview')
  if (error) return <Problem error={error} />
  if (loading) return <Loading />
  if (!current) {
    return (
      <>
        <div className="head">
          <div>
            <h1>Overview</h1>
          </div>
        </div>
        <section className="panel">
          <Empty>
            <p>No projects yet. A project holds the scenarios, secrets and alerts of one service.</p>
            <Link className="btn primary" to="/settings/projects">
              <Icon name="plus" />
              New project
            </Link>
          </Empty>
        </section>
      </>
    )
  }
  return <ProjectOverview key={current.id} project={current} />
}

function ProjectOverview({ project }: { project: Project }) {
  const projectId = project.id
  const window = useWindow()
  const scenarios = useQuery(ScenarioService.method.listScenarios, { projectId }, { refetchInterval: 30_000 })
  const overview = useQuery(HistoryService.method.getOverview, { projectId, window }, { refetchInterval: 10_000, placeholderData: keepPreviousData })
  const schedules = useQuery(ScheduleService.method.listSchedules, { projectId }, { refetchInterval: 30_000 })
  const rows: Row[] = (scenarios.data?.scenarios ?? []).map((scenario) => ({
    scenario,
    health: overview.data?.scenarios.find((h) => h.scenarioId === scenario.id),
    schedules: (schedules.data?.schedules ?? []).filter((s) => s.scenarioId === scenario.id),
  }))
  const last = (r: Row) => (r.health ? latest(r.health) : undefined)
  const quiet = rows.filter((r) => !last(r))
  const healthy = rows.filter((r) => last(r)?.status === RunStatus.PASSED)
  const attention = rows.filter((r) => last(r) && last(r)?.status !== RunStatus.PASSED)
  const summary = attention.length ? `${attention.length} of ${plural(rows.length, 'scenario')} need${attention.length === 1 ? 's' : ''} attention` : healthy.length ? 'Everything works' : ''

  return (
    <>
      <div className="head">
        <div>
          <h1>{project.name}</h1>
          <p className="muted">{overview.data && scenarios.data ? summary : ' '}</p>
        </div>
        <div className="row">
          <TimeRange />
          <Link className="btn primary" to="/scenarios/new">
            <Icon name="plus" />
            New scenario
          </Link>
        </div>
      </div>
      {overview.error && <Problem error={overview.error} retry={overview.refetch} />}
      <Answer query={scenarios}>
        {() =>
          rows.length === 0 ? (
            <section className="panel">
              <Empty>
                <p>No scenarios yet. Create one to start checking your service.</p>
              </Empty>
            </section>
          ) : (
            overview.data && (
              <>
                <Group title="Need attention" rows={attention} />
                <Group title="Healthy" rows={healthy} />
                <Group title="No runs yet" rows={quiet} />
                {quiet.length < rows.length && <StripKey />}
              </>
            )
          )
        }
      </Answer>
    </>
  )
}

function Group({ title, rows }: { title: string; rows: Row[] }) {
  const now = useNow(5000)
  if (rows.length === 0) return null
  return (
    <section className="group">
      <h2>{title}</h2>
      <ul className="scen">
        {rows.map(({ scenario, health, schedules }) => {
          const last = health && latest(health)
          const off = schedules.length > 0 && schedules.every((s) => !s.enabled)
          return (
            <li key={scenario.id}>
              <div className="name">
                <Link to={`/scenarios/${scenario.id}`}>{scenario.name}</Link>
                <span className="muted">{describeSchedules(schedules)}</span>
              </div>
              {health && last ? (
                <>
                  <Strip runs={health.recent} now={now} />
                  <div className="num">
                    <b>{ratio(health.ratio)}</b>
                    <span>passed</span>
                  </div>
                  <div className="num">
                    <b>{health.p95Ms === undefined ? 'No data' : duration(health.p95Ms)}</b>
                    <span>p95</span>
                  </div>
                  <div className="last">
                    <Mark look={look(last.status)}>{word(last.status)}</Mark>
                    <span>
                      <Ago at={ms(last.finishedAt) ?? now} now={now} />
                    </span>
                  </div>
                </>
              ) : (
                <p className="muted">{schedules.length > 0 && !off ? 'The first run is on its way.' : 'Add a schedule or start a run by hand.'}</p>
              )}
            </li>
          )
        })}
      </ul>
    </section>
  )
}

