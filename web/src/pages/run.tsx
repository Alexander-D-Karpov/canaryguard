import { useQuery } from '@connectrpc/connect-query'
import { skipToken } from '@tanstack/react-query'
import { useEffect, useMemo } from 'react'
import { Link, useParams } from 'react-router'
import { ScenarioService } from '../gen/canaryguard/v1/control_pb.ts'
import { HistoryService } from '../gen/canaryguard/v1/history_pb.ts'
import { type Run, RunService, RunStatus } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { bytes, clock, DAY, day, duration, full, ms, sentence } from '../lib/format.ts'
import { useNow, useTitle } from '../lib/hooks.ts'
import { useProjects } from '../lib/project.tsx'
import { type FileView, fromStored, newest, settle, type StepView } from '../lib/run-state.ts'
import { isFinal, look, word } from '../lib/status.ts'
import { useRunStream } from '../lib/use-run-stream.ts'
import { Answer, Problem } from '../parts/basics.tsx'
import { Icon, Mark } from '../parts/icon.tsx'
import { Log } from '../parts/log.tsx'
import { RunNow } from '../parts/run-now.tsx'
import { Waterfall } from '../parts/waterfall.tsx'

// Столько платформа хранит события и файлы. Шаги и итог живут 90 дней.
const EVENTS_LIVE = 14 * DAY

export function RunPage() {
  const { id = '' } = useParams()
  return <OneRun key={id} id={id} />
}

function OneRun({ id }: { id: string }) {
  const stream = useRunStream(id)
  const found = useQuery(RunService.method.getRun, { id }, { refetchInterval: (q) => (stream.finished || (q.state.data?.run && isFinal(q.state.data.run.status)) ? 15_000 : 2000) })
  // Итог приходит и по потоку, и запросом: верим более новой версии.
  const run = newest(found.data?.run, stream.finished)
  const running = run !== undefined && !isFinal(run.status)
  const now = useNow(running ? 200 : 5000)

  const scenario = useQuery(ScenarioService.method.getScenario, run ? { id: run.scenarioId } : skipToken)
  const { list, current, select } = useProjects()
  const projectId = run?.projectId
  useEffect(() => {
    if (projectId && projectId !== current?.id && list.some((p) => p.id === projectId)) select(projectId)
  }, [projectId, current?.id, list, select])

  const startedAt = ms(run?.startedAt)
  const old = run !== undefined && isFinal(run.status) && now - (ms(run.finishedAt) ?? now) > EVENTS_LIVE - DAY
  const stored = useQuery(HistoryService.method.listSteps, { runId: id }, { enabled: old })
  const steps = useMemo(
    () => (stream.steps.length > 0 || !old ? settle(stream.steps, run) : (stored.data?.steps ?? []).map(fromStored)),
    [stream.steps, old, run, stored.data],
  )
  const name = scenario.data?.scenario?.name ?? (scenario.error ? 'Deleted scenario' : ' ')
  useTitle(run ? `${name}, ${word(run.status)}` : 'Run')

  if (!run) return <Answer query={found}>{() => null}</Answer>
  const at = startedAt ?? ms(run.scheduledAt) ?? now
  // Часы теста и страницы могут расходиться, а шаг должен расти ровно.
  const testNow = now - Math.max(stream.skew, 0)
  const failed = steps.find((s) => s.status === 'failed')
  const waiting = run.status === RunStatus.QUEUED

  return (
    <>
      <div className="head">
        <div>
          <Link className="back" to={scenario.data ? `/scenarios/${run.scenarioId}` : '/runs'}>
            <Icon name="back" size={16} />
            {scenario.data ? name : 'Runs'}
          </Link>
          <div className="row">
            <h1 title={full(at)}>Run at {new Date(at).toDateString() === new Date(now).toDateString() ? clock(at) : `${clock(at)}, ${day(at, now)}`}</h1>
            <span className="big" role="status">
              <Mark look={look(run.status)}>{word(run.status)}</Mark>
            </span>
          </div>
          <p className="muted">{describe(run, now)}</p>
        </div>
        <div className="row">{!running && scenario.data && <RunNow scenarioId={run.scenarioId} pool={run.pool} label="Run again" kind="" />}</div>
      </div>
      {stream.refused !== undefined && !old && !waiting && <Problem error={stream.refused} />}
      {!stream.live && running && stream.position > 0n && (
        <p className="note muted" role="status">
          Connection lost, reconnecting. Nothing will be missed.
        </p>
      )}
      <Verdict run={run} failed={failed} />
      <section className="panel">
        <header>
          <h2>Steps</h2>
          <span className="muted">{summary(steps)}</span>
        </header>
        <div className="body">
          {steps.length > 0 ? (
            <Waterfall steps={steps} start={startedAt ?? steps[0]?.startedAt ?? 0} now={testNow} />
          ) : (
            <p className="muted">{noSteps(run)}</p>
          )}
        </div>
      </section>
      {!old && (
        <div className="cols">
          <Log lines={stream.logs} running={running} name={`${name.trim() || 'run'}-${run.id}`} />
          <Files files={stream.files} base={`/files/${run.projectId}/${run.id}`} running={running} />
        </div>
      )}
    </>
  )
}

function describe(run: Run, now: number): string {
  const by = run.scheduleId ? 'started by schedule' : 'started by hand'
  const start = ms(run.startedAt)
  if (run.status === RunStatus.QUEUED) return `Waiting for an agent in pool ${run.pool}, ${by}`
  if (start === undefined) return `Did not start, pool ${run.pool}, ${by}`
  if (!isFinal(run.status)) return `${duration(now - start)} so far on ${run.agent}, ${by}`
  return `Took ${duration((ms(run.finishedAt) ?? start) - start)} on ${run.agent}, ${by}`
}

function summary(steps: StepView[]): string {
  const parts = [
    ['passed', steps.filter((s) => s.status === 'passed').length],
    ['failed', steps.filter((s) => s.status === 'failed').length],
    ['running', steps.filter((s) => s.status === 'running').length],
  ] as const
  return parts
    .filter(([, n]) => n > 0)
    .map(([w, n]) => `${n} ${w}`)
    .join(', ')
}

function noSteps(run: Run): string {
  if (run.status === RunStatus.QUEUED) return 'Steps appear here as soon as an agent takes the run.'
  if (!isFinal(run.status)) return 'No steps yet.'
  return run.startedAt ? 'The test reported no steps. The result comes from its exit code.' : 'The test did not run.'
}

function Verdict({ run, failed }: { run: Run; failed: StepView | undefined }) {
  if (!isFinal(run.status) || run.status === RunStatus.PASSED) return null
  if (run.status === RunStatus.FAILED && failed) {
    return (
      <section className="error">
        <h2>{failed.name} failed</h2>
        <p>{sentence(failed.error || run.reason)}</p>
      </section>
    )
  }
  const where = failed && run.status !== RunStatus.FAILED ? `. It stopped at the step “${failed.name}”` : ''
  return (
    <section className="error">
      <h2>{TITLES[run.status] ?? word(run.status)}</h2>
      <p>
        {sentence(run.reason)}
        {where}
      </p>
    </section>
  )
}

const TITLES: Partial<Record<RunStatus, string>> = {
  [RunStatus.FAILED]: 'The test failed',
  [RunStatus.TIMED_OUT]: 'The test took too long',
  [RunStatus.ERROR]: 'The test could not finish',
  [RunStatus.LOST]: 'The agent disappeared',
  [RunStatus.SKIPPED]: 'This run was skipped',
}

function Files({ files, base, running }: { files: FileView[]; base: string; running: boolean }) {
  return (
    <section className="panel">
      <header>
        <h2>Files</h2>
      </header>
      {files.length === 0 ? (
        <div className="body">
          <p className="muted">{running ? 'Screenshots and network logs appear here as the test saves them.' : 'The test saved no files. Files are kept for 14 days.'}</p>
        </div>
      ) : (
        <ul className="files">
          {files.flatMap((f) => {
            const image = f.type.startsWith('image/')
            const url = `${base}/${f.id}`
            return [
              <li key={f.id}>
                <Icon name={image ? 'image' : 'file'} size={20} />
                <div>
                  <a href={url} target="_blank" rel="noreferrer">
                    {f.name}
                  </a>
                  <span className="muted">
                    {kindOf(f)}, {bytes(f.size)}
                  </span>
                </div>
              </li>,
              image && (
                <li key={`${f.id}-shot`} className="shot">
                  <a href={url} target="_blank" rel="noreferrer">
                    <img src={url} alt={f.name} loading="lazy" />
                  </a>
                </li>
              ),
            ]
          })}
        </ul>
      )}
    </section>
  )
}

function kindOf(f: FileView): string {
  if (f.type.startsWith('image/')) return 'Image'
  if (f.name.endsWith('.har')) return 'Network log'
  if (f.name.endsWith('.json')) return 'JSON'
  if (f.type.startsWith('text/')) return 'Text'
  return 'File'
}
