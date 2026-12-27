import { useInfiniteQuery, useMutation, useQuery } from '@connectrpc/connect-query'
import { skipToken, useQueryClient } from '@tanstack/react-query'
import { type FormEvent, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { ScenarioService } from '../gen/canaryguard/v1/control_pb.ts'
import { AlertKind, type Channel, ChannelService, type Delivery, DeliveryStatus } from '../gen/canaryguard/v1/notifier_pb.ts'
import { full, moment, ms, until } from '../lib/format.ts'
import { useNow, useTitle } from '../lib/hooks.ts'
import { useProjects } from '../lib/project.tsx'
import { Answer, Button, Confirm, Dialog, Empty, Field, Problem, TextField } from '../parts/basics.tsx'
import { Mark } from '../parts/icon.tsx'

type Kind = 'telegram' | 'slack' | 'webhook'
const NAMES: Record<Kind, string> = { telegram: 'Telegram', slack: 'Slack', webhook: 'Webhook' }
const TRIES = 6

const kindOf = (c: Channel): Kind => c.target?.kind.case ?? 'webhook'
const when = (threshold: number) => (threshold <= 1 ? 'After the first failure' : `After ${threshold} failures in a row`)

export function Alerts() {
  useTitle('Alerts')
  const { current } = useProjects()
  const projectId = current?.id
  const channels = useQuery(ChannelService.method.listChannels, projectId ? { projectId } : skipToken)
  const [editing, setEditing] = useState<Channel | 'new'>()
  const list = channels.data?.channels ?? []
  return (
    <>
      <div className="head">
        <div>
          <h1>Alerts</h1>
          <p className="muted">Where to send a message when a scenario breaks and when it works again</p>
        </div>
        {projectId && (
          <div className="row">
            <Button kind="primary" icon="plus" onClick={() => setEditing('new')}>
              Add channel
            </Button>
          </div>
        )}
      </div>
      <section className="panel">
        <header>
          <h2>Channels</h2>
        </header>
        <Answer query={channels}>
          {() =>
            list.length === 0 ? (
              <Empty>
                <p>No channels yet. Without one, you learn about a failure only when you open this site.</p>
              </Empty>
            ) : (
              <table className="tbl">
                <thead>
                  <tr>
                    <th scope="col" style={{ width: '32%' }}>
                      Channel
                    </th>
                    <th scope="col" style={{ width: '30%' }}>
                      When
                    </th>
                    <th scope="col" style={{ width: '14%' }}>
                      State
                    </th>
                    <th scope="col" className="r">
                      Actions
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((c) => (
                    <ChannelRow key={c.id} channel={c} onEdit={() => setEditing(c)} />
                  ))}
                </tbody>
              </table>
            )
          }
        </Answer>
      </section>
      {projectId && <Sent projectId={projectId} channels={list} />}
      {editing && projectId && <ChannelForm projectId={projectId} channel={editing === 'new' ? undefined : editing} onClose={() => setEditing(undefined)} />}
    </>
  )
}

function ChannelRow({ channel, onEdit }: { channel: Channel; onEdit: () => void }) {
  const test = useMutation(ChannelService.method.testChannel)
  return (
    <tr>
      <th scope="row">
        {channel.name}
        <span className="muted under">{NAMES[kindOf(channel)]}</span>
      </th>
      <td>
        {when(channel.failureThreshold)}
        <span className="under" role="status">
          {test.isPending && <span className="muted">Sending</span>}
          {test.data?.ok && <Mark look="pass">Test message sent</Mark>}
          {test.data && !test.data.ok && <Mark look="fail">{test.data.detail}</Mark>}
          {test.error && <Mark look="fail">Could not send</Mark>}
        </span>
      </td>
      <td>{channel.enabled ? <Mark look="pass">On</Mark> : <Mark look="none">Off</Mark>}</td>
      <td className="r">
        <span className="actions">
          <Button icon="send" disabled={test.isPending} aria-label={`Send a test message to ${channel.name}`} onClick={() => test.mutate({ id: channel.id })}>
            Test
          </Button>
          <Button icon="edit" kind="quiet icon" aria-label={`Edit ${channel.name}`} onClick={onEdit} />
        </span>
      </td>
    </tr>
  )
}

function ChannelForm({ projectId, channel, onClose }: { projectId: string; channel: Channel | undefined; onClose: () => void }) {
  const queries = useQueryClient()
  const create = useMutation(ChannelService.method.createChannel)
  const update = useMutation(ChannelService.method.updateChannel)
  const remove = useMutation(ChannelService.method.deleteChannel)
  const [deleting, setDeleting] = useState(false)
  const [kind, setKind] = useState<Kind>(channel ? kindOf(channel) : 'telegram')
  const target = channel?.target?.kind
  const [form, setForm] = useState({
    name: channel?.name ?? '',
    threshold: String(channel?.failureThreshold ?? 2),
    enabled: channel?.enabled ?? true,
    chat: target?.case === 'telegram' ? target.value.chatId : '',
    url: target?.case === 'webhook' ? target.value.url : '',
    secret: '',
  })
  const set = (part: Partial<typeof form>) => setForm((f) => ({ ...f, ...part }))
  const kept = channel && kindOf(channel) === kind ? 'Leave empty to keep the current one' : undefined
  const error = create.error ?? update.error

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const body = {
      name: form.name,
      failureThreshold: Number(form.threshold),
      target: {
        kind:
          kind === 'telegram'
            ? { case: kind, value: { botToken: form.secret, chatId: form.chat.trim() } }
            : kind === 'slack'
              ? { case: kind, value: { webhookUrl: form.secret } }
              : { case: kind, value: { url: form.url.trim(), signingKey: form.secret } },
      },
    } as const
    try {
      if (channel) await update.mutateAsync({ ...body, id: channel.id, enabled: form.enabled })
      else await create.mutateAsync({ ...body, projectId })
    } catch {
      return
    }
    await queries.invalidateQueries()
    onClose()
  }

  if (deleting && channel) {
    return (
      <Confirm
        title={`Delete ${channel.name}?`}
        text="Alerts stop going there, and its messages disappear from the list."
        action="Delete channel"
        onClose={() => setDeleting(false)}
        onConfirm={async () => {
          await remove.mutateAsync({ id: channel.id })
          await queries.invalidateQueries()
          onClose()
        }}
      />
    )
  }
  return (
    <Dialog title={channel ? 'Edit channel' : 'Add channel'} onClose={onClose}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        {error && <Problem error={error} />}
        <TextField label="Name" required value={form.name} onChange={(e) => set({ name: e.target.value })} />
        <Field label="Send to">
          {(p) => (
            <select {...p} value={kind} onChange={(e) => setKind(e.target.value as Kind)}>
              {Object.entries(NAMES).map(([k, name]) => (
                <option key={k} value={k}>
                  {name}
                </option>
              ))}
            </select>
          )}
        </Field>
        {kind === 'telegram' && (
          <>
            <TextField label="Bot token" mono type="password" autoComplete="new-password" hint={kept ?? 'Create a bot with @BotFather and add it to the chat'} value={form.secret} onChange={(e) => set({ secret: e.target.value })} />
            <TextField label="Chat ID" mono hint="A number, or @name for a public channel" value={form.chat} onChange={(e) => set({ chat: e.target.value })} />
          </>
        )}
        {kind === 'slack' && (
          <TextField label="Webhook address" mono type="password" autoComplete="new-password" hint={kept ?? 'Slack gives it when you add an incoming webhook'} value={form.secret} onChange={(e) => set({ secret: e.target.value })} />
        )}
        {kind === 'webhook' && (
          <>
            <TextField label="Address" mono placeholder="https://example.com/hook" value={form.url} onChange={(e) => set({ url: e.target.value })} />
            <TextField label="Signing key" mono type="password" autoComplete="new-password" hint={kept ?? 'Optional. The body is signed with it, see X-CanaryGuard-Signature'} value={form.secret} onChange={(e) => set({ secret: e.target.value })} />
          </>
        )}
        <Field label="When">
          {(p) => (
            <select {...p} value={form.threshold} onChange={(e) => set({ threshold: e.target.value })}>
              {[...new Set([1, 2, 3, 5, 10, Number(form.threshold)])]
                .sort((a, b) => a - b)
                .map((n) => (
                  <option key={n} value={n}>
                    {when(n)}
                  </option>
                ))}
            </select>
          )}
        </Field>
        {channel && (
          <label className="check">
            <input type="checkbox" checked={form.enabled} onChange={(e) => set({ enabled: e.target.checked })} />
            Send alerts to this channel
          </label>
        )}
        <div className="row">
          {channel && (
            <Button kind="danger" icon="trash" onClick={() => setDeleting(true)}>
              Delete
            </Button>
          )}
          <Button onClick={onClose}>Cancel</Button>
          <Button kind="primary" type="submit" disabled={create.isPending || update.isPending}>
            {channel ? 'Save changes' : 'Add channel'}
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

function Sent({ projectId, channels }: { projectId: string; channels: Channel[] }) {
  const now = useNow(1000)
  const sent = useInfiniteQuery(ChannelService.method.listDeliveries, { projectId, pageSize: 20, pageToken: '' }, {
    pageParamKey: 'pageToken',
    getNextPageParam: (last) => last.nextPageToken || undefined,
    refetchInterval: (q) => ((q.state.data?.pages.length ?? 0) > 1 ? false : 5000),
  })
  const scenarios = useQuery(ScenarioService.method.listScenarios, { projectId })
  const names = useMemo(() => new Map(scenarios.data?.scenarios.map((s) => [s.id, s.name])), [scenarios.data])
  const channelName = (id: string) => channels.find((c) => c.id === id)?.name ?? ''
  return (
    <section className="panel">
      <header>
        <h2>Sent messages</h2>
      </header>
      <Answer query={sent}>
        {({ pages }) => {
          const all = pages.flatMap((p) => p.deliveries)
          if (all.length === 0) {
            return (
              <Empty>
                <p>Nothing sent yet. Only runs started by a schedule send alerts.</p>
              </Empty>
            )
          }
          return (
            <>
              <table className="tbl">
                <thead>
                  <tr>
                    <th scope="col" style={{ width: '38%' }}>
                      Delivery
                    </th>
                    <th scope="col" style={{ width: '30%' }}>
                      Message
                    </th>
                    <th scope="col" className="wide" style={{ width: '18%' }}>
                      Channel
                    </th>
                    <th scope="col" className="r">
                      Time
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {all.map((d) => {
                    const at = ms(d.createdAt) ?? now
                    const scenario = names.get(d.scenarioId) ?? (d.scenarioName || 'Scenario')
                    return (
                      <tr key={d.id}>
                        <td>
                          <DeliveryMark status={d.status} />
                          <span className="muted under">{progress(d, now)}</span>
                        </td>
                        <td>
                          <Link to={`/runs/${d.runId}`}>
                            {scenario} {d.kind === AlertKind.RECOVERY ? 'works again' : 'is failing'}
                          </Link>
                          <span className="muted under phone">{channelName(d.channelId)}</span>
                        </td>
                        <td className="wide">{channelName(d.channelId)}</td>
                        <td className="r">
                          <time dateTime={new Date(at).toISOString()} title={full(at)}>
                            {moment(at, now)}
                          </time>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
              {sent.hasNextPage && (
                <div className="body foot">
                  <Button disabled={sent.isFetchingNextPage} onClick={() => void sent.fetchNextPage()}>
                    Show older messages
                  </Button>
                </div>
              )}
            </>
          )
        }}
      </Answer>
    </section>
  )
}

function DeliveryMark({ status }: { status: DeliveryStatus }) {
  if (status === DeliveryStatus.SENT) return <Mark look="pass">Sent</Mark>
  if (status === DeliveryStatus.FAILED) return <Mark look="fail">Not sent</Mark>
  return <Mark look="live">Sending</Mark>
}

const ORDINALS = ['', 'First', 'Second', 'Third', 'Fourth', 'Fifth', 'Sixth']

function progress(d: Delivery, now: number): string {
  if (d.status === DeliveryStatus.SENT) return `${ORDINALS[d.attempts] ?? d.attempts} try`
  if (d.status === DeliveryStatus.FAILED) return `${d.lastError}, gave up`
  if (d.attempts === 0) return 'Waiting for its turn'
  const next = ms(d.nextAttemptAt)
  const soon = next === undefined ? '' : `, next ${until(next, now)}`
  return `${d.lastError ? `${d.lastError}. ` : ''}Try ${d.attempts} of ${TRIES}${soon}`
}
