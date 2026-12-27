import { useQuery } from '@connectrpc/connect-query'
import { Link } from 'react-router'
import { AgentService } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { count, ms } from '../lib/format.ts'
import { useNow, useTitle } from '../lib/hooks.ts'
import { isOnline } from '../lib/pools.ts'
import { Ago, Answer, CopyButton, Empty } from '../parts/basics.tsx'
import { Mark } from '../parts/icon.tsx'

const install = () => `git clone https://github.com/Alexander-D-Karpov/canaryguard
cd canaryguard
cat > .env.agent <<EOF
SERVER_URL=${location.origin}
AGENT_KEY=cg_your_key
AGENT_NAME=fog-laptop
AGENT_POOL=fog
ALLOWED_IMAGES=canaryguard/*
EOF
docker compose --env-file .env.agent -f deploy/compose.agent.yaml up -d --build`

export function Agents() {
  useTitle('Agents')
  const now = useNow()
  const agents = useQuery(AgentService.method.listAgents, {}, { refetchInterval: 5000 })
  const list = agents.data?.agents ?? []
  return (
    <>
      <div className="head">
        <div>
          <h1>Agents</h1>
          <p className="muted">{list.length > 0 ? `${list.filter((a) => isOnline(a, now)).length} of ${list.length} online` : ' '}</p>
        </div>
      </div>
      <section className="panel">
        <Answer query={agents}>
          {() =>
            list.length === 0 ? (
              <Empty>
                <p>No agents yet. Tests run on agents, so add at least one.</p>
              </Empty>
            ) : (
              <table className="tbl">
                <thead>
                  <tr>
                    <th scope="col" style={{ width: '30%' }}>
                      Name
                    </th>
                    <th scope="col" style={{ width: '22%' }}>
                      State
                    </th>
                    <th scope="col" style={{ width: '16%' }}>
                      Pool
                    </th>
                    <th scope="col" className="r wide" style={{ width: '14%' }}>
                      Running
                    </th>
                    <th scope="col" className="r" style={{ width: '18%' }}>
                      Last seen
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((a) => (
                    <tr key={`${a.name}/${a.pool}`}>
                      <th scope="row">{a.name}</th>
                      <td>{isOnline(a, now) ? <Mark look="pass">Online</Mark> : <Mark look="fail">Offline</Mark>}</td>
                      <td>{a.pool}</td>
                      <td className="r wide">{count(a.running)}</td>
                      <td className="r">
                        <Ago at={ms(a.lastSeenAt) ?? 0} now={now} />
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )
          }
        </Answer>
      </section>
      <section className="panel">
        <header>
          <h2>Add an agent</h2>
          <CopyButton text={install()} />
        </header>
        <div className="body stack">
          <p className="muted">Run this on any machine with Docker. It only needs outgoing HTTPS, so a laptop behind a home router works too.</p>
          {/* oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
          <pre className="mono code" tabIndex={0}>
            {install()}
          </pre>
          <p className="muted">
            Create the key in <Link to="/settings/keys?preset=agent">Settings</Link> with the “Run jobs” permission. Give every machine its own key.
          </p>
        </div>
      </section>
    </>
  )
}
