import { useInfiniteQuery, useQuery } from '@connectrpc/connect-query'
import { skipToken } from '@tanstack/react-query'
import { useMemo } from 'react'
import { useSearchParams } from 'react-router'
import { ScenarioService } from '../gen/canaryguard/v1/control_pb.ts'
import { RunService, RunStatus } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { useNow, useTitle } from '../lib/hooks.ts'
import { useProjects } from '../lib/project.tsx'
import { isFinal, NOT_COUNTED } from '../lib/status.ts'
import { Answer, Button, Empty, Segments } from '../parts/basics.tsx'
import { RunTable } from '../parts/run-table.tsx'

const FILTERS: Record<string, RunStatus[]> = {
  all: [],
  failed: [RunStatus.FAILED],
  late: [RunStatus.TIMED_OUT],
  passed: [RunStatus.PASSED],
  none: NOT_COUNTED,
}

export function Runs() {
  useTitle('Runs')
  const now = useNow()
  const { current, list, loading } = useProjects()
  const [params, setParams] = useSearchParams()
  const result = params.get('result') ?? 'all'
  const scenarioId = params.get('scenario') ?? ''
  const projectId = current?.id
  const scenarios = useQuery(ScenarioService.method.listScenarios, projectId ? { projectId } : skipToken)
  const names = useMemo(() => new Map(scenarios.data?.scenarios.map((s) => [s.id, s.name])), [scenarios.data])
  const statuses = FILTERS[result] ?? []
  const runs = useInfiniteQuery(RunService.method.listRuns, projectId ? { projectId, scenarioId, statuses, pageSize: 50, pageToken: '' } : skipToken, {
    pageParamKey: 'pageToken',
    getNextPageParam: (last) => last.nextPageToken || undefined,
    refetchInterval: (q) => {
      // Пока человек листает вглубь, список под ним не двигаем.
      if ((q.state.data?.pages.length ?? 0) > 1) return false
      return q.state.data?.pages[0]?.runs.some((r) => !isFinal(r.status)) ? 2000 : 10_000
    },
  })
  const set = (key: string, value: string) => {
    const next = new URLSearchParams(params)
    if (value) next.set(key, value)
    else next.delete(key)
    setParams(next, { replace: true })
  }
  const filtered = result !== 'all' || scenarioId !== ''

  return (
    <>
      <div className="head">
        <div>
          <h1>Runs</h1>
          <p className="muted">{current ? `${current.name}, newest first` : ' '}</p>
        </div>
      </div>
      <div className="row filters">
        <Segments
          label="Result"
          value={result}
          options={[
            ['all', 'All'],
            ['failed', 'Failed'],
            ['late', 'Timed out'],
            ['passed', 'Passed'],
            ['none', 'Not counted'],
          ]}
          onChange={(v) => set('result', v === 'all' ? '' : v)}
        />
        <label className="pick">
          <span>Scenario</span>
          <select value={scenarioId} onChange={(e) => set('scenario', e.target.value)}>
            <option value="">All scenarios</option>
            {scenarios.data?.scenarios.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </label>
      </div>
      <section className="panel">
        {!loading && list.length === 0 ? (
          <Empty>
            <p>No projects yet. Create one in Settings first.</p>
          </Empty>
        ) : (
          <Answer query={runs}>
            {({ pages }) => {
              const all = pages.flatMap((p) => p.runs)
              if (all.length === 0) {
                return (
                  <Empty>
                    <p>{filtered ? 'No runs match these filters.' : 'Nothing has run yet. Runs appear here as soon as a schedule fires.'}</p>
                  </Empty>
                )
              }
              return (
                <>
                  <RunTable runs={all} names={names} now={now} />
                  {runs.hasNextPage && (
                    <div className="body foot">
                      <Button disabled={runs.isFetchingNextPage} onClick={() => void runs.fetchNextPage()}>
                        Show older runs
                      </Button>
                    </div>
                  )}
                </>
              )
            }}
          </Answer>
        )}
      </section>
    </>
  )
}
