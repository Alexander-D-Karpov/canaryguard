import { useMemo, useState } from 'react'
import type { GetStepStatsResponse } from '../gen/canaryguard/v1/history_pb.ts'
import { clock, count, day, DAY, duration, ms } from '../lib/format.ts'
import { axis, linePath, ticks } from '../lib/scale.ts'

const LINES = [
  ['p99', 'p99Ms'],
  ['p95', 'p95Ms'],
  ['p50', 'p50Ms'],
] as const

export function ResponseTime({ stats, now }: { stats: GetStepStatsResponse; now: number }) {
  const [cursor, setCursor] = useState<number>()
  const buckets = stats.run?.buckets ?? []
  const start = ms(buckets[0]?.start) ?? 0
  const length = buckets.length > 1 ? (ms(buckets[1]?.start) ?? 0) - start : 0
  const end = start + length * buckets.length
  const view = useMemo(() => {
    const all = stats.run?.buckets ?? []
    const scale = ticks(Math.max(...all.map((b) => b.latency?.p99Ms ?? 0), 0))
    const top = scale.at(-1) as number
    return { scale, top, paths: LINES.map(([name, key]) => ({ name, ...linePath(all.map((b) => b.latency?.[key]), top) })) }
  }, [stats])

  if (buckets.length === 0) return null
  const failed = buckets.reduce((n, b) => n + b.failed, 0)
  const label = `Run time over the period, median ${duration(stats.run?.latency?.p50Ms ?? 0)}, ${count(failed)} failed. Arrow keys move the cursor.`
  const when = (at: number) => (end - start > 1.5 * DAY ? `${day(at, now)}, ${clock(at)}` : clock(at))

  const move = (e: React.PointerEvent) => {
    const box = e.currentTarget.getBoundingClientRect()
    const i = Math.floor(((e.clientX - box.left) / box.width) * buckets.length)
    setCursor(Math.min(Math.max(i, 0), buckets.length - 1))
  }
  const keys = (e: React.KeyboardEvent) => {
    const step = { ArrowLeft: -1, ArrowRight: 1 }[e.key]
    if (step) {
      e.preventDefault()
      setCursor((c) => Math.min(Math.max((c ?? buckets.length) + step, 0), buckets.length - 1))
    } else if (e.key === 'Escape') setCursor(undefined)
  }

  const at = cursor === undefined ? undefined : buckets[cursor]
  const place = ((cursor ?? 0) + 0.5) / buckets.length
  const tip = at && (
    <>
      <span className="muted">
        {when(ms(at.start) ?? 0)} to {clock((ms(at.start) ?? 0) + length)}
      </span>
      {LINES.map(([name, key]) => (
        <span key={name}>
          <i style={{ background: `var(--${name})` }} />
          {name}
          <b>{at.latency ? duration(at.latency[key]) : 'No data'}</b>
        </span>
      ))}
      <span>
        Failed<b>{count(at.failed)}</b>
      </span>
    </>
  )

  return (
    <section className="panel">
      <header>
        <h2>Response time</h2>
        <div className="key lines">
          {LINES.map(([name]) => (
            <span key={name}>
              <i style={{ background: `var(--${name})` }} />
              {name}
            </span>
          ))}
          <span>
            <i className="w" />
            Has failures
          </span>
        </div>
      </header>
      <div className="sync">
        <div className="plot">
          <div className="area">
            {buckets.map((b, i) =>
              b.failed > 0 ? <span key={i} className="wash" style={{ left: `${(i / buckets.length) * 100}%`, width: `${100 / buckets.length}%` }} /> : null,
            )}
            {view.scale.map((t) => (
              <span key={t} className="gy" style={{ top: `${100 - (t / view.top) * 100}%` }}>
                <b>{t === 0 ? '0' : axisLabel(t, view.top)}</b>
              </span>
            ))}
            <svg viewBox="0 0 1000 200" preserveAspectRatio="none" fill="none" strokeWidth="2" strokeLinejoin="round" strokeLinecap="round" aria-hidden="true">
              {view.paths.map((p) => (
                <g key={p.name} stroke={`var(--${p.name})`}>
                  <path d={p.line} vectorEffect="non-scaling-stroke" />
                  <path d={p.dots} vectorEffect="non-scaling-stroke" strokeWidth="7" />
                </g>
              ))}
            </svg>
          </div>
        </div>
        {stats.steps.length > 0 && (
          <>
            <h3 className="gridhead">Steps</h3>
            <ul className="grid" aria-hidden="true">
              {stats.steps.map((s) => (
                <li key={`${s.milestone}/${s.step}`}>
                  <span title={s.milestone ? `${s.milestone}, ${s.step}` : s.step}>{s.step}</span>
                  <div>
                    {s.buckets.map((b, i) => (
                      <i key={i} className={b.failed > 0 ? 'x' : b.passed > 0 ? '' : 'z'} />
                    ))}
                  </div>
                </li>
              ))}
            </ul>
          </>
        )}
        {at && (
          <div className="over">
            <span className="cross" style={{ left: `${place * 100}%` }} />
            <div className="tip" style={place > 0.5 ? { right: `${(1 - place) * 100 + 1.2}%` } : { left: `${place * 100 + 1.2}%` }}>
              {tip}
            </div>
          </div>
        )}
        <div className="axis" aria-hidden="true">
          {axis(start, end).map((l, i) => (
            <span key={l.at} className={i % 2 === 1 ? 'wide' : undefined} style={{ left: `${l.left}%` }}>
              {end - start > 1.5 * DAY ? day(l.at, now) : clock(l.at)}
            </span>
          ))}
        </div>
        <div className="hit" role="slider" tabIndex={0} aria-label={label} aria-valuemin={1} aria-valuemax={buckets.length} aria-valuenow={(cursor ?? buckets.length - 1) + 1}
          aria-valuetext={at ? `${when(ms(at.start) ?? 0)}: p95 ${at.latency ? duration(at.latency.p95Ms) : 'no data'}, ${count(at.failed)} failed` : 'Cursor is off'}
          onPointerMove={move} onPointerDown={move} onPointerLeave={(e) => e.pointerType === 'mouse' && setCursor(undefined)} onKeyDown={keys} onBlur={() => setCursor(undefined)}
        />
        {at && <div className="tip below">{tip}</div>}
      </div>
    </section>
  )
}

function axisLabel(value: number, top: number): string {
  return top >= 2000 ? `${Number((value / 1000).toFixed(2))} s` : `${Number(value.toFixed(1))} ms`
}
