import { Link } from 'react-router'
import type { Run } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { duration, full, moment, ms, sentence } from '../lib/format.ts'
import { isFinal, look, word } from '../lib/status.ts'
import { Mark } from './icon.tsx'

export function took(run: Run, now: number): number | undefined {
  const start = ms(run.startedAt)
  if (start === undefined) return undefined
  return (isFinal(run.status) ? (ms(run.finishedAt) ?? now) : now) - start
}

export function RunTable({ runs, names, now }: { runs: Run[]; names?: Map<string, string>; now: number }) {
  return (
    <table className="tbl">
      <thead>
        <tr>
          <th scope="col" style={{ width: names ? '36%' : '48%' }}>
            Result
          </th>
          {names && (
            <th scope="col" style={{ width: '26%' }}>
              Scenario
            </th>
          )}
          <th scope="col" className="r" style={{ width: '12%' }}>
            Started
          </th>
          <th scope="col" className="r" style={{ width: '12%' }}>
            Took
          </th>
          <th scope="col" className="wide" style={{ width: names ? '14%' : '20%' }}>
            Agent
          </th>
        </tr>
      </thead>
      <tbody>
        {runs.map((r) => {
          const at = ms(r.startedAt) ?? ms(r.scheduledAt) ?? now
          const length = took(r, now)
          const time = (
            <time dateTime={new Date(at).toISOString()} title={full(at)}>
              {moment(at, now)}
            </time>
          )
          return (
            <tr key={r.id}>
              <td>
                <Mark look={look(r.status)}>{word(r.status)}</Mark>
                {r.reason && <span className="muted under">{sentence(r.reason)}</span>}
              </td>
              {names && (
                <th scope="row">
                  <Link to={`/runs/${r.id}`}>{names.get(r.scenarioId) ?? 'Deleted scenario'}</Link>
                </th>
              )}
              <td className="r">{names ? time : <Link to={`/runs/${r.id}`}>{time}</Link>}</td>
              <td className="r">{length === undefined ? '' : duration(length)}</td>
              <td className="wide">{r.agent}</td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}
