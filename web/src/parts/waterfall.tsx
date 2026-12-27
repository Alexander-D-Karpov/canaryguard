import { Fragment } from 'react'
import { duration } from '../lib/format.ts'
import type { StepView } from '../lib/run-state.ts'
import type { Look } from '../lib/status.ts'
import { Mark } from './icon.tsx'

const LOOK: Record<StepView['status'], Look> = { passed: 'pass', failed: 'fail', running: 'live' }

export function Waterfall({ steps, start, now }: { steps: StepView[]; start: number; now: number }) {
  const length = (s: StepView) => (s.status === 'running' ? Math.max(now - s.startedAt, 0) : s.duration)
  const zero = Math.min(start, ...steps.map((s) => s.startedAt))
  const total = Math.max(...steps.map((s) => s.startedAt - zero + length(s)), 1)
  return (
    <ol className="fall">
      {steps.map((s, i) => {
        const left = ((s.startedAt - zero) / total) * 100
        const width = Math.max((length(s) / total) * 100, 0.4)
        return (
          <Fragment key={`${s.milestone}/${s.name}`}>
            {s.milestone && s.milestone !== steps[i - 1]?.milestone && <li className="mile">{s.milestone}</li>}
            <li>
              <Mark look={LOOK[s.status]}>{s.name}</Mark>
              <div className="lane" aria-hidden="true">
                <i className={s.status === 'failed' ? 'fail' : s.status === 'running' ? 'live' : ''} style={{ left: `${Math.min(left, 99.6)}%`, width: `${Math.min(width, 100 - Math.min(left, 99.6))}%` }} />
              </div>
              <b>{duration(length(s))}</b>
            </li>
          </Fragment>
        )
      })}
    </ol>
  )
}
