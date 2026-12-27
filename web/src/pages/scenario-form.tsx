import { createClient } from '@connectrpc/connect'
import { useQuery, useTransport } from '@connectrpc/connect-query'
import { skipToken, useQueryClient } from '@tanstack/react-query'
import { type FormEvent, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { type Project, type Scenario, ScenarioService, SecretService } from '../gen/canaryguard/v1/control_pb.ts'
import { AgentService, type Schedule, ScheduleService } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { errorText } from '../lib/api.ts'
import { PRESETS } from '../lib/cron.ts'
import { clock, DAY, moment, ms } from '../lib/format.ts'
import { useNow, useSettled, useTitle } from '../lib/hooks.ts'
import { poolsOf, type PoolView } from '../lib/pools.ts'
import { useProjects } from '../lib/project.tsx'
import { type Draft, type Errors, newDraft, newKey, newSchedule, type ScheduleDraft, toDraft, toSpec } from '../lib/scenario-draft.ts'
import { Answer, Button, Confirm, Field, TextField } from '../parts/basics.tsx'
import { Icon } from '../parts/icon.tsx'

export function NewScenario() {
  useTitle('New scenario')
  const { current, loading } = useProjects()
  if (loading) return null
  if (!current) return <p className="muted">Create a project in Settings first.</p>
  return <Form project={current} scenario={undefined} schedules={[]} />
}

export function EditScenario() {
  const { id = '' } = useParams()
  const { list } = useProjects()
  const found = useQuery(ScenarioService.method.getScenario, { id }, { refetchOnWindowFocus: false, staleTime: 0 })
  const scenario = found.data?.scenario
  const schedules = useQuery(ScheduleService.method.listSchedules, scenario ? { projectId: scenario.projectId, scenarioId: id } : skipToken, { refetchOnWindowFocus: false, staleTime: 0 })
  useTitle(`Edit ${scenario?.name ?? 'scenario'}`)
  return (
    <Answer query={found}>
      {() => (
        <Answer query={schedules}>
          {(s) => scenario && !found.isFetching && !schedules.isFetching && <Form key={id} project={list.find((p) => p.id === scenario.projectId)} scenario={scenario} schedules={s.schedules} />}
        </Answer>
      )}
    </Answer>
  )
}

function Form({ project, scenario, schedules }: { project: Project | undefined; scenario: Scenario | undefined; schedules: Schedule[] }) {
  const transport = useTransport()
  const queries = useQueryClient()
  const navigate = useNavigate()
  const [draft, setDraft] = useState<Draft>(() => (scenario ? toDraft(scenario, schedules) : newDraft()))
  const [errors, setErrors] = useState<Errors>({})
  const [problem, setProblem] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [deleting, setDeleting] = useState(false)
  // Что уже есть на сервере. Если расписание не сохранилось, повтор не создаст
  // второй сценарий.
  const saved = useRef({ id: scenario?.id ?? '', schedules: schedules.map((s) => s.id) })

  const projectId = project?.id ?? scenario?.projectId ?? ''
  const agents = useQuery(AgentService.method.listAgents, {})
  const pools = poolsOf(agents.data?.agents ?? [], useNow(10_000))
  const secrets = useQuery(SecretService.method.listSecrets, projectId ? { projectId } : skipToken)
  const back = scenario ? `/scenarios/${scenario.id}` : '/'
  const change = (part: Partial<Draft>) => setDraft((d) => ({ ...d, ...part }))
  const text = (key: 'name' | 'image' | 'command' | 'cpu' | 'memory' | 'pids' | 'timeout' | 'silence') => ({
    value: draft[key],
    error: errors[key],
    onChange: (e: React.ChangeEvent<HTMLInputElement>) => change({ [key]: e.target.value }),
  })
  const filled = useMemo(() => draft.schedules.map((s) => (s.pool ? s : { ...s, pool: pools[0]?.name ?? '' })), [draft.schedules, pools])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const { spec, errors: found } = toSpec({ ...draft, schedules: filled })
    setErrors(found)
    setProblem(undefined)
    if (Object.keys(found).length > 0) return
    setBusy(true)
    try {
      const scenarios = createClient(ScenarioService, transport)
      if (saved.current.id) {
        await scenarios.updateScenario({ id: saved.current.id, name: draft.name, spec })
      } else {
        const { scenario: made } = await scenarios.createScenario({ projectId, name: draft.name, spec })
        saved.current.id = made?.id ?? ''
      }
    } catch (error) {
      setProblem(errorText(error))
      setBusy(false)
      return
    }
    const failed: Errors = {}
    const plans = createClient(ScheduleService, transport)
    for (const s of filled) {
      try {
        const body = { cron: s.cron, timezone: s.timezone, pool: s.pool }
        if (s.id) await plans.updateSchedule({ ...body, id: s.id, enabled: s.enabled })
        else {
          const { schedule } = await plans.createSchedule({ ...body, scenarioId: saved.current.id })
          if (schedule) {
            saved.current.schedules.push(schedule.id)
            setDraft((d) => ({ ...d, schedules: d.schedules.map((x) => (x.key === s.key ? { ...x, id: schedule.id } : x)) }))
            if (!s.enabled) await plans.updateSchedule({ ...body, id: schedule.id, enabled: false })
          }
        }
      } catch (error) {
        failed[`schedule${s.key}`] = errorText(error)
      }
    }
    for (const id of saved.current.schedules.filter((x) => !filled.some((s) => s.id === x) && schedules.some((s) => s.id === x))) {
      try {
        await plans.deleteSchedule({ id })
        saved.current.schedules = saved.current.schedules.filter((x) => x !== id)
      } catch (error) {
        setProblem(errorText(error))
        failed.deleted = 'failed'
      }
    }
    await queries.invalidateQueries()
    if (Object.keys(failed).length === 0) {
      void navigate(`/scenarios/${saved.current.id}`)
      return
    }
    setErrors(failed)
    setProblem((p) => p ?? 'The scenario is saved, but the schedule is not. Fix it and save again.')
    setBusy(false)
  }

  return (
    <>
      <div className="head">
        <div>
          <Link className="back" to={back}>
            <Icon name="back" size={16} />
            {scenario?.name ?? project?.name}
          </Link>
          <h1>{scenario ? 'Edit scenario' : 'New scenario'}</h1>
        </div>
        {scenario && (
          <div className="row">
            <Button kind="danger" icon="trash" onClick={() => setDeleting(true)}>
              Delete
            </Button>
          </div>
        )}
      </div>
      <form className="cols" onSubmit={(e) => void submit(e)} noValidate>
        <div className="stack">
          <section className="panel">
            <header>
              <h2>Test</h2>
            </header>
            <div className="body two">
              <TextField label="Name" {...text('name')} />
              <TextField label="Docker image" mono placeholder="registry.example.com/shop/canary:1.4" {...text('image')} />
              <TextField label="Command" mono hint="Leave empty to use the one from the image" {...text('command')} />
            </div>
          </section>
          <section className="panel">
            <header>
              <h2>Environment</h2>
              <Button icon="plus" onClick={() => change({ env: [...draft.env, { key: newKey(), name: '', value: '' }] })}>
                Add variable
              </Button>
            </header>
            <div className="body">
              <ul className="env">
                {draft.env.map((v) => {
                  const edit = (part: Partial<typeof v>) => change({ env: draft.env.map((x) => (x.key === v.key ? { ...x, ...part } : x)) })
                  const error = errors[`env${v.key}`]
                  return (
                    <li key={v.key}>
                      <input type="text" className="mono" aria-label="Name" spellCheck={false} autoComplete="off" value={v.name} aria-invalid={Boolean(error)} onChange={(e) => edit({ name: e.target.value })} />
                      <input type="text" className="mono" aria-label={`Value of ${v.name || 'the variable'}`} spellCheck={false} autoComplete="off" list="secrets" value={v.value} onChange={(e) => edit({ value: e.target.value })} />
                      <Button kind="quiet icon" icon="trash" aria-label={`Remove ${v.name || 'the variable'}`} onClick={() => change({ env: draft.env.filter((x) => x.key !== v.key) })} />
                      {error && <small className="bad">{error}</small>}
                    </li>
                  )
                })}
              </ul>
              <datalist id="secrets">
                {secrets.data?.secrets.map((s) => (
                  <option key={s.name} value={`\${secret:${s.name}}`} />
                ))}
              </datalist>
              <p className="muted">
                Use {'${secret:NAME}'} to insert a <Link to="/settings/secrets">project secret</Link>. Nobody can read it back here, but the test itself can, so use a test account.
              </p>
            </div>
          </section>
          <section className="panel">
            <header>
              <h2>Limits</h2>
            </header>
            <div className="body three">
              <TextField label="CPU, cores" inputMode="decimal" {...text('cpu')} />
              <TextField label="Memory, MB" inputMode="numeric" {...text('memory')} />
              <TextField label="Processes" inputMode="numeric" {...text('pids')} />
              <TextField label="Longest run" hint="Then the run is stopped" {...text('timeout')} />
              <TextField label="Longest silence" hint="No steps and no output" {...text('silence')} />
            </div>
          </section>
        </div>
        <div className="stack">
          <section className="panel">
            <header>
              <h2>Schedule</h2>
              <Button icon="plus" onClick={() => change({ schedules: [...draft.schedules, newSchedule('')] })}>
                Add
              </Button>
            </header>
            <div className="body stack">
              {filled.length === 0 && <p className="muted">No schedule. The scenario runs only when somebody starts it.</p>}
              {filled.map((s) => (
                <ScheduleFields
                  key={s.key}
                  value={s}
                  pools={pools}
                  poolError={errors[`pool${s.key}`]}
                  error={errors[`schedule${s.key}`]}
                  onChange={(part) => change({ schedules: draft.schedules.map((x) => (x.key === s.key ? { ...x, ...part } : x)) })}
                  onRemove={() => change({ schedules: draft.schedules.filter((x) => x.key !== s.key) })}
                />
              ))}
            </div>
          </section>
          {problem && (
            <p className="note bad" role="alert">
              {problem}
            </p>
          )}
          <div className="row grow">
            <Button kind="primary" type="submit" disabled={busy}>
              {scenario ? 'Save changes' : 'Create scenario'}
            </Button>
            <Link className="btn" to={back}>
              Cancel
            </Link>
          </div>
        </div>
      </form>
      {deleting && scenario && (
        <Confirm
          title={`Delete ${scenario.name}?`}
          text="Its schedules stop right away. Past runs stay in the list until they expire."
          action="Delete scenario"
          onClose={() => setDeleting(false)}
          onConfirm={async () => {
            const plans = createClient(ScheduleService, transport)
            for (const id of saved.current.schedules) await plans.deleteSchedule({ id })
            await createClient(ScenarioService, transport).deleteScenario({ id: scenario.id })
            void navigate('/')
            await queries.invalidateQueries()
          }}
        />
      )}
    </>
  )
}

const ZONES = Intl.supportedValuesOf('timeZone')
const CUSTOM = 'custom'

function ScheduleFields({
  value,
  pools,
  error,
  poolError,
  onChange,
  onRemove,
}: {
  value: ScheduleDraft
  pools: PoolView[]
  error: string | undefined
  poolError: string | undefined
  onChange: (part: Partial<ScheduleDraft>) => void
  onRemove: () => void
}) {
  const known = PRESETS.some((p) => p.cron === value.cron)
  const [custom, setCustom] = useState(!known)
  const [otherPool, setOtherPool] = useState(false)
  const asked = useSettled(`${value.cron}\n${value.timezone}`)
  const [cron = '', timezone = ''] = asked.split('\n')
  const preview = useQuery(ScheduleService.method.previewSchedule, cron.trim() ? { cron, timezone } : skipToken, { retry: false, staleTime: 30_000 })
  const now = useNow(10_000)
  const names = pools.map((p) => p.name)
  const zones = ZONES.includes(value.timezone) ? ZONES : [value.timezone, ...ZONES]
  const listed = names.includes(value.pool) || !value.pool ? pools : [{ name: value.pool, label: `${value.pool}, no agents yet`, online: 0 }, ...pools]

  return (
    <div className="sub">
      <Field label="Run">
        {(p) => (
          <select
            {...p}
            value={custom ? CUSTOM : value.cron}
            onChange={(e) => {
              setCustom(e.target.value === CUSTOM)
              if (e.target.value !== CUSTOM) onChange({ cron: e.target.value })
            }}
          >
            {PRESETS.map((x) => (
              <option key={x.cron} value={x.cron}>
                {x.name}
              </option>
            ))}
            <option value={CUSTOM}>Custom cron</option>
          </select>
        )}
      </Field>
      {custom && (
        <TextField label="Cron" mono hint="Minute, hour, day, month, weekday" error={preview.error ? errorText(preview.error) : undefined} value={value.cron} onChange={(e) => onChange({ cron: e.target.value })} />
      )}
      <Field label="Time zone">
        {(p) => (
          <select {...p} value={value.timezone} onChange={(e) => onChange({ timezone: e.target.value })}>
            {!zones.includes('UTC') && <option value="UTC">UTC</option>}
            {zones.map((z) => (
              <option key={z} value={z}>
                {z.replaceAll('_', ' ')}
              </option>
            ))}
          </select>
        )}
      </Field>
      {otherPool || pools.length === 0 ? (
        <TextField label="Pool" mono hint="Agents with the same pool name will run it" error={poolError} value={value.pool} onChange={(e) => onChange({ pool: e.target.value })} />
      ) : (
        <Field label="Pool" error={poolError}>
          {(p) => (
            <select {...p} value={value.pool} onChange={(e) => (e.target.value ? onChange({ pool: e.target.value }) : setOtherPool(true))}>
              {listed.map((x) => (
                <option key={x.name} value={x.name}>
                  {x.label}
                </option>
              ))}
              <option value="">Another pool</option>
            </select>
          )}
        </Field>
      )}
      <div className="nexts" aria-live="polite">
        <h3>Next runs</h3>
        <p>
          {preview.data
            ? preview.data.nextRuns
                .map((t) => ms(t) ?? 0)
                .map((t) => (t - now < DAY / 2 ? clock(t) : moment(t, now)))
                .join(', ')
            : ' '}
        </p>
      </div>
      {error && (
        <p className="bad" role="alert">
          {error}
        </p>
      )}
      <div className="row">
        <label className="check">
          <input type="checkbox" checked={value.enabled} onChange={(e) => onChange({ enabled: e.target.checked })} />
          Active
        </label>
        <Button kind="quiet" icon="trash" onClick={onRemove}>
          Remove
        </Button>
      </div>
    </div>
  )
}
