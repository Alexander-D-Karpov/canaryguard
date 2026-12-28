import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { full, precise } from '../lib/format.ts'
import type { LogView } from '../lib/run-state.ts'
import { Button } from './basics.tsx'

const BLOCK = 100 // строк
const LINE = 26 // пикселей у строки, которую ещё не рисовали

/** Лог на десятки тысяч строк. Рисуются только блоки рядом с экраном, остальные
 * занимают своё место пустыми. Строки переносятся, поэтому высота у них разная
 * и блок помнит свою. */
export function Log({ lines, running, name }: { lines: LogView[]; running: boolean; name: string }) {
  const box = useRef<HTMLDivElement>(null)
  const [follow, setFollow] = useState(true)
  const blocks = useMemo(() => Array.from({ length: Math.ceil(lines.length / BLOCK) }, (_, i) => i), [lines.length])

  useLayoutEffect(() => {
    if (follow && running && box.current) box.current.scrollTop = box.current.scrollHeight
  }, [lines, follow, running])

  return (
    <section className="panel">
      <header>
        <h2>Log</h2>
        <div className="row">
          {running && (
            <label className="check">
              <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} />
              Follow new lines
            </label>
          )}
          {!running && lines.length > 0 && (
            <Button icon="down" onClick={() => download(lines, name)}>
              Download
            </Button>
          )}
        </div>
      </header>
      {lines.length === 0 ? (
        <div className="body">
          <p className="muted">{running ? 'Nothing printed yet.' : 'The test printed nothing. Logs are kept for 14 days.'}</p>
        </div>
      ) : (
        // Прокручиваемая область должна принимать фокус, иначе с клавиатуры её не пролистать.
        // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex
        <div className="logbox" ref={box} tabIndex={0} role="region" aria-label="Log lines"
          onScroll={(e) => {
            // Человек прокрутил вверх, значит, читает, и дёргать его вниз нельзя.
            const b = e.currentTarget
            if (follow && b.scrollHeight - b.scrollTop - b.clientHeight > 60) setFollow(false)
          }}
        >
          {blocks.map((i) => (
            <Block key={i} root={box} lines={lines} from={i * BLOCK} size={Math.min(BLOCK, lines.length - i * BLOCK)} />
          ))}
        </div>
      )}
    </section>
  )
}

const Block = memo(
  function Block({ root, lines, from, size }: { root: React.RefObject<HTMLDivElement | null>; lines: LogView[]; from: number; size: number }) {
    const ref = useRef<HTMLOListElement>(null)
    // Высота, измеренная, когда блок рисовали в последний раз, и сколько строк
    // в нём тогда было.
    const [measured, setMeasured] = useState({ height: 0, size: 0 })
    const [near, setNear] = useState(from === 0)
    const lastSize = useRef(size)
    useEffect(() => {
      lastSize.current = size
    }, [size])
    useEffect(() => {
      const watch = new IntersectionObserver(
        ([entry]) => {
          if (!entry) return
          if (!entry.isIntersecting && ref.current) setMeasured({ height: ref.current.offsetHeight, size: lastSize.current })
          setNear(entry.isIntersecting)
        },
        { root: root.current, rootMargin: '1200px 0px' },
      )
      if (ref.current) watch.observe(ref.current)
      return () => watch.disconnect()
    }, [root])
    const reserved = measured.height + (size - measured.size) * LINE
    return (
      <ol className="log" ref={ref} start={from + 1} style={near ? undefined : { height: reserved }}>
        {near &&
          lines.slice(from, from + size).map((l) => (
            <li key={String(l.position)} className={l.level}>
              <time title={full(l.time)}>{precise(l.time)}</time>
              <span className="lv">{l.level}</span>
              <span>{l.text}</span>
            </li>
          ))}
      </ol>
    )
  },
  // Старые строки не меняются, поэтому готовые блоки не перерисовываем.
  (a, b) => a.from === b.from && a.size === b.size && a.lines[a.from]?.position === b.lines[b.from]?.position,
)

function download(lines: LogView[], name: string): void {
  const text = lines.map((l) => `${new Date(l.time).toISOString()} ${l.level.padEnd(5)} ${l.text}\n`)
  const url = URL.createObjectURL(new Blob(text, { type: 'text/plain' }))
  const link = document.createElement('a')
  link.href = url
  link.download = `${name}.log`
  link.click()
  URL.revokeObjectURL(url)
}
