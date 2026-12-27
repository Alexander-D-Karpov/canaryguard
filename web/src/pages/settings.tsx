import { timestampFromMs } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@connectrpc/connect-query'
import { skipToken, useQueryClient } from '@tanstack/react-query'
import { type FormEvent, useState } from 'react'
import { Navigate, useNavigate, useParams, useSearchParams } from 'react-router'
import { type ApiKey, KeyService } from '../gen/canaryguard/v1/auth_pb.ts'
import { type Project, ProjectService, SecretService } from '../gen/canaryguard/v1/control_pb.ts'
import { AgentService } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { DAY, day, ms } from '../lib/format.ts'
import { useNow, useTitle } from '../lib/hooks.ts'
import { poolsOf } from '../lib/pools.ts'
import { useProjects } from '../lib/project.tsx'
import { describeScopes, type Preset, SCOPE_PRESETS, SCOPE_ROWS } from '../lib/scopes.ts'
import { Ago, Answer, Button, Confirm, CopyButton, Dialog, Empty, Field, Problem, Segments, TextField } from '../parts/basics.tsx'

const SECTIONS: [string, string][] = [
  ['keys', 'API keys'],
  ['secrets', 'Secrets'],
  ['projects', 'Projects'],
]

export function Settings() {
  const { section = '' } = useParams()
  const navigate = useNavigate()
  const title = SECTIONS.find(([id]) => id === section)?.[1]
  useTitle(title ?? 'Settings')
  if (!title) return <Navigate to="/settings/keys" replace />
  return (
    <>
      <div className="head">
        <div>
          <h1>Settings</h1>
        </div>
        <Segments label="Section" value={section} options={SECTIONS} onChange={(s) => void navigate(`/settings/${s}`)} />
      </div>
      {section === 'keys' && <Keys />}
      {section === 'secrets' && <Secrets />}
      {section === 'projects' && <Projects />}
    </>
  )
}

function Keys() {
  const now = useNow(5000)
  const queries = useQueryClient()
  const keys = useQuery(KeyService.method.listKeys, {}, { refetchInterval: 15_000 })
  const revoke = useMutation(KeyService.method.revokeKey)
  const { list: projects } = useProjects()
  const [revoking, setRevoking] = useState<ApiKey>()
  const where = (k: ApiKey) => {
    const ids = k.grant?.projectIds ?? []
    return ids.length ? ids.map((id) => projects.find((p) => p.id === id)?.name ?? 'Deleted project').join(', ') : 'Any project'
  }
  return (
    <>
      <section className="panel">
        <header>
          <h2>API keys</h2>
        </header>
        <Answer query={keys}>
          {({ keys: list }) =>
            list.length === 0 ? (
              <Empty>
                <p>No keys yet. An agent or a CI job needs one to talk to this platform.</p>
              </Empty>
            ) : (
              <table className="tbl">
                <thead>
                  <tr>
                    <th scope="col" style={{ width: '26%' }}>
                      Key
                    </th>
                    <th scope="col" style={{ width: '32%' }}>
                      Can do
                    </th>
                    <th scope="col" className="wide" style={{ width: '14%' }}>
                      Expires
                    </th>
                    <th scope="col" className="wide" style={{ width: '14%' }}>
                      Last used
                    </th>
                    <th scope="col" className="r">
                      Actions
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((k) => {
                    const expires = ms(k.expiresAt)
                    const used = ms(k.lastUsedAt)
                    return (
                      <tr key={k.id}>
                        <th scope="row">
                          {k.name}
                          <span className="mono muted under">{k.prefix}</span>
                        </th>
                        <td>
                          {describeScopes(k.grant?.scopes ?? [], k.grant?.pools ?? [])}
                          <span className="muted under">{where(k)}</span>
                        </td>
                        <td className="wide">{expires === undefined ? 'Never' : expires < now ? 'Expired' : day(expires, now)}</td>
                        <td className="wide">{used === undefined ? 'Never' : <Ago at={used} now={now} />}</td>
                        <td className="r">
                          <Button icon="trash" aria-label={`Revoke ${k.name}`} onClick={() => setRevoking(k)}>
                            Revoke
                          </Button>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            )
          }
        </Answer>
      </section>
      <NewKey />
      {revoking && (
        <Confirm
          title={`Revoke ${revoking.name}?`}
          text="Everything that uses this key stops working within a minute. Keys created with it are revoked too."
          action="Revoke key"
          onClose={() => setRevoking(undefined)}
          onConfirm={async () => {
            await revoke.mutateAsync({ id: revoking.id })
            await queries.invalidateQueries()
          }}
        />
      )}
    </>
  )
}

const TERMS: [string, number][] = [
  ['In 30 days', 30],
  ['In 90 days', 90],
  ['In a year', 365],
  ['Never', 0],
]

function NewKey() {
  const [params] = useSearchParams()
  const queries = useQueryClient()
  const { list: projects, current } = useProjects()
  const agents = useQuery(AgentService.method.listAgents, {})
  const now = useNow(60_000)
  const pools = poolsOf(agents.data?.agents ?? [], now)
  const create = useMutation(KeyService.method.createKey)
  const [preset, setPreset] = useState<Preset | ''>(params.get('preset') === 'agent' ? 'agent' : 'ci')
  const [scopes, setScopes] = useState<Set<string>>(() => new Set(SCOPE_PRESETS[preset || 'ci']))
  const [name, setName] = useState('')
  const [term, setTerm] = useState(90)
  const [projectId, setProjectId] = useState<string>()
  const [pool, setPool] = useState('')
  const [secret, setSecret] = useState<string>()
  const runsJobs = scopes.has('jobs:execute')
  // Узлы общие для всех проектов, а ключу для CI хватает одного.
  const project = projectId ?? (runsJobs ? '' : (current?.id ?? ''))
  const soon = new Date(now + term * DAY)

  const choose = (p: Preset) => {
    setPreset(p)
    setScopes(new Set(SCOPE_PRESETS[p]))
    setTerm(p === 'agent' ? 0 : 90)
  }
  const toggle = (scope: string) => {
    setPreset('')
    setScopes((old) => {
      const next = new Set(old)
      if (!next.delete(scope)) next.add(scope)
      return next
    })
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    try {
      const made = await create.mutateAsync({
        name,
        grant: { scopes: [...scopes], projectIds: project ? [project] : [], pools: runsJobs && pool.trim() ? [pool.trim()] : [] },
        ...(term ? { expiresAt: timestampFromMs(soon.getTime()) } : {}),
      })
      setSecret(made.secret)
      setName('')
    } catch {
      return
    }
    await queries.invalidateQueries()
  }
  const box = (scope: string, short: string) => (
    <label className="check">
      <input type="checkbox" aria-label={scope} checked={scopes.has(scope)} onChange={() => toggle(scope)} />
      <span className="mono wide">{scope}</span>
      <span className="phone">{short}</span>
    </label>
  )

  return (
    <form className="panel" onSubmit={(e) => void submit(e)}>
      <header>
        <h2>New key</h2>
        <div className="row">
          <span className="muted">Start from</span>
          <Segments
            label="Preset"
            value={preset}
            options={[
              ['read', 'Read only'],
              ['ci', 'CI'],
              ['agent', 'Agent'],
            ]}
            onChange={(p) => p && choose(p)}
          />
        </div>
      </header>
      <div className="body two">
        <TextField label="Name" required placeholder={runsJobs ? 'fog-laptop' : 'Release pipeline'} value={name} onChange={(e) => setName(e.target.value)} />
        <Field label="Expires">
          {(p) => (
            <select {...p} value={term} onChange={(e) => setTerm(Number(e.target.value))}>
              {TERMS.map(([label, days]) => (
                <option key={days} value={days}>
                  {days && days === term ? `${label}, ${day(soon.getTime(), 0)}` : label}
                </option>
              ))}
            </select>
          )}
        </Field>
        <Field label="Projects">
          {(p) => (
            <select {...p} value={project} onChange={(e) => setProjectId(e.target.value)}>
              <option value="">Any project</option>
              {projects.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.name}
                </option>
              ))}
            </select>
          )}
        </Field>
        <TextField label="Pool" disabled={!runsJobs} list="pools" placeholder={runsJobs ? 'Any pool' : 'Not needed'} hint="Only for keys that run jobs" value={runsJobs ? pool : ''} onChange={(e) => setPool(e.target.value)} />
        <datalist id="pools">
          {pools.map((p) => (
            <option key={p.name} value={p.name} />
          ))}
        </datalist>
      </div>
      <table className="tbl">
        <thead>
          <tr>
            <th scope="col" style={{ width: '34%' }}>
              Permission
            </th>
            <th scope="col" style={{ width: '33%' }}>
              Read
            </th>
            <th scope="col" style={{ width: '33%' }}>
              Change
            </th>
          </tr>
        </thead>
        <tbody>
          {SCOPE_ROWS.map(([title, read, write]) => (
            <tr key={title}>
              <th scope="row">{title}</th>
              <td>{read && box(read, 'Read')}</td>
              <td>{box(write, write === 'runs:start' ? 'Start' : write === 'jobs:execute' ? 'Execute' : 'Write')}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <div className="body foot">
        {create.error && <Problem error={create.error} />}
        <Button kind="primary" type="submit" disabled={create.isPending || scopes.size === 0}>
          Create key
        </Button>
        <span className="muted">You will see the key once, right after creating it.</span>
      </div>
      {secret && (
        <Dialog title="Copy the key now" onClose={() => setSecret(undefined)}>
          <p className="muted">It is not stored here and cannot be shown again. If you lose it, revoke it and create another.</p>
          <div className="secret">
            <code className="mono code">{secret}</code>
            <CopyButton text={secret} />
          </div>
          <div className="row">
            <Button kind="primary" onClick={() => setSecret(undefined)}>
              Done
            </Button>
          </div>
        </Dialog>
      )}
    </form>
  )
}

function Secrets() {
  const now = useNow(30_000)
  const { current } = useProjects()
  const queries = useQueryClient()
  const projectId = current?.id
  const secrets = useQuery(SecretService.method.listSecrets, projectId ? { projectId } : skipToken)
  const put = useMutation(SecretService.method.putSecret)
  const remove = useMutation(SecretService.method.deleteSecret)
  const [form, setForm] = useState({ name: '', value: '' })
  const [deleting, setDeleting] = useState<string>()
  if (!projectId) return <p className="muted">Create a project first.</p>
  const exists = secrets.data?.secrets.some((s) => s.name === form.name)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    try {
      await put.mutateAsync({ projectId, ...form })
    } catch {
      return
    }
    setForm({ name: '', value: '' })
    await queries.invalidateQueries()
  }
  return (
    <>
      <section className="panel">
        <header>
          <h2>Secrets of {current.name}</h2>
        </header>
        <Answer query={secrets}>
          {({ secrets: list }) =>
            list.length === 0 ? (
              <Empty>
                <p>No secrets yet. Store a test password here and use it in a scenario as {'${secret:NAME}'}.</p>
              </Empty>
            ) : (
              <table className="tbl">
                <thead>
                  <tr>
                    <th scope="col" style={{ width: '50%' }}>
                      Name
                    </th>
                    <th scope="col">Changed</th>
                    <th scope="col" className="r">
                      Actions
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((s) => (
                    <tr key={s.name}>
                      <th scope="row" className="mono">
                        {s.name}
                      </th>
                      <td>
                        <Ago at={ms(s.updatedAt) ?? now} now={now} />
                      </td>
                      <td className="r">
                        <span className="actions">
                          <Button icon="edit" kind="quiet icon" aria-label={`Replace ${s.name}`} onClick={() => setForm({ name: s.name, value: '' })} />
                          <Button icon="trash" kind="quiet icon" aria-label={`Delete ${s.name}`} onClick={() => setDeleting(s.name)} />
                        </span>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )
          }
        </Answer>
      </section>
      <form className="panel" onSubmit={(e) => void submit(e)}>
        <header>
          <h2>{exists ? `Replace ${form.name}` : 'New secret'}</h2>
        </header>
        <div className="body two">
          <TextField label="Name" mono required placeholder="SHOP_PASSWORD" hint="Capital letters, digits and underscore" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value.toUpperCase() })} />
          <TextField label="Value" mono type="password" autoComplete="new-password" required hint="Nobody can read it back here" value={form.value} onChange={(e) => setForm({ ...form, value: e.target.value })} />
        </div>
        <div className="body foot">
          {put.error && <Problem error={put.error} />}
          <Button kind="primary" type="submit" disabled={put.isPending}>
            {exists ? 'Replace secret' : 'Save secret'}
          </Button>
        </div>
      </form>
      {deleting && (
        <Confirm
          title={`Delete ${deleting}?`}
          text="Scenarios that use it stop starting until you set it again."
          action="Delete secret"
          onClose={() => setDeleting(undefined)}
          onConfirm={async () => {
            await remove.mutateAsync({ projectId, name: deleting })
            await queries.invalidateQueries()
          }}
        />
      )}
    </>
  )
}

function Projects() {
  const now = useNow(60_000)
  const queries = useQueryClient()
  const { list, loading, error, select } = useProjects()
  const create = useMutation(ProjectService.method.createProject)
  const update = useMutation(ProjectService.method.updateProject)
  const remove = useMutation(ProjectService.method.deleteProject)
  const [editing, setEditing] = useState<Project>()
  const [deleting, setDeleting] = useState<Project>()
  const [form, setForm] = useState({ name: '', description: '' })
  const problem = create.error ?? update.error

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    try {
      if (editing) await update.mutateAsync({ id: editing.id, ...form })
      else {
        const { project } = await create.mutateAsync(form)
        if (project) select(project.id)
      }
    } catch {
      return
    }
    setEditing(undefined)
    setForm({ name: '', description: '' })
    await queries.invalidateQueries()
  }
  return (
    <>
      <section className="panel">
        <header>
          <h2>Projects</h2>
        </header>
        {error ? <Problem error={error} /> : null}
        {!loading && list.length === 0 && (
          <Empty>
            <p>No projects yet. A project holds the scenarios, secrets and alerts of one service.</p>
          </Empty>
        )}
        {list.length > 0 && (
          <table className="tbl">
            <thead>
              <tr>
                <th scope="col" style={{ width: '50%' }}>
                  Name
                </th>
                <th scope="col">Created</th>
                <th scope="col" className="r">
                  Actions
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((p) => (
                <tr key={p.id}>
                  <th scope="row">
                    {p.name}
                    {p.description && <span className="muted under">{p.description}</span>}
                  </th>
                  <td>{day(ms(p.createdAt) ?? now, now)}</td>
                  <td className="r">
                    <span className="actions">
                      <Button
                        icon="edit"
                        kind="quiet icon"
                        aria-label={`Rename ${p.name}`}
                        onClick={() => {
                          setEditing(p)
                          setForm({ name: p.name, description: p.description })
                        }}
                      />
                      <Button icon="trash" kind="quiet icon" aria-label={`Delete ${p.name}`} onClick={() => setDeleting(p)} />
                    </span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
      <form className="panel" onSubmit={(e) => void submit(e)}>
        <header>
          <h2>{editing ? `Rename ${editing.name}` : 'New project'}</h2>
        </header>
        <div className="body two">
          <TextField label="Name" required value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          <TextField label="Description" value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} />
        </div>
        <div className="body foot">
          {problem && <Problem error={problem} />}
          <Button kind="primary" type="submit" disabled={create.isPending || update.isPending}>
            {editing ? 'Save changes' : 'Create project'}
          </Button>
          {editing && (
            <Button
              onClick={() => {
                setEditing(undefined)
                setForm({ name: '', description: '' })
              }}
            >
              Cancel
            </Button>
          )}
        </div>
      </form>
      {deleting && (
        <Confirm
          title={`Delete ${deleting.name}?`}
          text="Its scenarios and secrets disappear and its schedules stop. Past runs expire on their own."
          action="Delete project"
          onClose={() => setDeleting(undefined)}
          onConfirm={async () => {
            await remove.mutateAsync({ id: deleting.id })
            await queries.invalidateQueries()
          }}
        />
      )}
    </>
  )
}
