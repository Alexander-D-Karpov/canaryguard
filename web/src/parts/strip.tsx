import { useState } from 'react'
import { useNavigate } from 'react-router'
import type { RunPoint } from '../gen/canaryguard/v1/history_pb.ts'
import { RunStatus } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { ago, duration, ms, plural, sentence } from '../lib/format.ts'
import { barHeight } from '../lib/scale.ts'
import { word } from '../lib/status.ts'

const SLOTS = 60

const shape = (s: RunStatus) => (s === RunStatus.PASSED ? '' : s === RunStatus.FAILED ? 'f' : s === RunStatus.TIMED_OUT ? 't' : 'n')

export function Strip({ runs, now }: { runs: RunPoint[]; now: number }) {
  const [hover, setHover] = useState<number>()
  const navigate = useNavigate()
  const empty = Math.max(SLOTS - runs.length, 0)
  const max = Math.max(...runs.filter((r) => r.status === RunStatus.PASSED).map((r) => r.durationMs), 0)
  const trouble = runs.filter((r) => r.status === RunStatus.FAILED || r.status === RunStatus.TIMED_OUT).length
  const at = (e: React.PointerEvent | React.MouseEvent) => {
    const box = e.currentTarget.getBoundingClientRect()
    const i = Math.floor(((e.clientX - box.left) / box.width) * Math.max(SLOTS, runs.length)) - empty
    return i >= 0 && i < runs.length ? i : undefined
  }
  const shown = hover === undefined ? undefined : runs[hover]
  const place = ((hover ?? 0) + empty + 0.5) / Math.max(SLOTS, runs.length)

  return (
    // С клавиатуры и читалкой запуски открывают из списка на странице сценария.
    // oxlint-disable-next-line jsx-a11y/click-events-have-key-events
    <div
      className="strip"
      role="img"
      aria-label={`Last ${plural(runs.length, 'run')}, ${trouble} with trouble`}
      onPointerMove={(e) => setHover(e.pointerType === 'mouse' ? at(e) : undefined)}
      onPointerLeave={() => setHover(undefined)}
      onClick={(e) => {
        const run = runs[at(e) ?? -1]
        if (run) void navigate(`/runs/${run.runId}`)
      }}
    >
      {Array.from({ length: empty }, (_, i) => (
        <i key={`e${i}`} className="e" />
      ))}
      {runs.map((r, i) => (
        <i
          key={r.runId}
          className={`${shape(r.status)}${i === hover ? ' on' : ''}`}
          style={r.status === RunStatus.PASSED ? { height: `${barHeight(r.durationMs, max)}%` } : undefined}
        />
      ))}
      {shown && (
        <div className="tip" style={place > 0.5 ? { right: `${(1 - place) * 100}%` } : { left: `${place * 100}%` }}>
          <span>
            {word(shown.status)}
            <b>{duration(shown.durationMs)}</b>
          </span>
          <span className="muted">{ago(ms(shown.finishedAt) ?? now, now)}</span>
          {shown.reason && <span>{sentence(shown.reason)}</span>}
        </div>
      )}
    </div>
  )
}

export function StripKey() {
  return (
    <div className="key">
      <span>
        <i />
        Passed, height is duration
      </span>
      <span>
        <i className="f" />
        Failed
      </span>
      <span>
        <i className="t" />
        Timed out
      </span>
      <span>
        <i className="n" />
        Not counted
      </span>
    </div>
  )
}
