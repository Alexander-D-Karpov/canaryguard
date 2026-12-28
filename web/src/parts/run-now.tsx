import { useMutation, useQuery } from '@connectrpc/connect-query'
import { useState } from 'react'
import { useNavigate } from 'react-router'
import { AgentService, RunService } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { useNow } from '../lib/hooks.ts'
import { poolsOf } from '../lib/pools.ts'
import { Button, Dialog, Field, Problem } from './basics.tsx'

export function RunNow({ scenarioId, pool, label = 'Run now', kind = 'primary' }: { scenarioId: string; pool: string | undefined; label?: string; kind?: string }) {
  const start = useMutation(RunService.method.startRun)
  const navigate = useNavigate()
  const [asking, setAsking] = useState(false)
  // Одна и та же строка на все попытки: повтор после обрыва не создаст второй
  // запуск.
  const [requestId, setRequestId] = useState(() => crypto.randomUUID())

  const run = async (chosen: string) => {
    try {
      const { run: started } = await start.mutateAsync({ scenarioId, pool: chosen, requestId })
      setRequestId(crypto.randomUUID())
      if (started) void navigate(`/runs/${started.id}`)
    } catch {
      setAsking(true) // ошибку покажет диалог
    }
  }
  return (
    <>
      <Button kind={kind} icon="play" disabled={start.isPending} onClick={() => (pool ? void run(pool) : setAsking(true))}>
        {label}
      </Button>
      {asking && <AskPool initial={pool} error={start.error} busy={start.isPending} onRun={(p) => void run(p)} onClose={() => setAsking(false)} />}
    </>
  )
}

function AskPool({ initial, error, busy, onRun, onClose }: { initial: string | undefined; error: unknown; busy: boolean; onRun: (pool: string) => void; onClose: () => void }) {
  const { data } = useQuery(AgentService.method.listAgents, {})
  const pools = poolsOf(data?.agents ?? [], useNow(5000))
  const [chosen, setChosen] = useState(initial ?? '')
  const value = chosen || pools[0]?.name || ''
  return (
    <Dialog title="Start a run" onClose={onClose}>
      {error !== null && <Problem error={error} />}
      {data && pools.length === 0 ? (
        <p className="muted">There are no agents yet. Add one on the Agents page, it will take this run.</p>
      ) : (
        <Field label="Pool" hint="An agent from this pool will run the test">
          {(p) => (
            <select {...p} value={value} onChange={(e) => setChosen(e.target.value)}>
              {pools.map((x) => (
                <option key={x.name} value={x.name}>
                  {x.label}
                </option>
              ))}
            </select>
          )}
        </Field>
      )}
      <div className="row">
        <Button onClick={onClose}>Cancel</Button>
        <Button kind="primary" disabled={!value || busy} onClick={() => onRun(value)}>
          Start
        </Button>
      </div>
    </Dialog>
  )
}
