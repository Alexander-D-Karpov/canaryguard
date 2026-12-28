import { useSearchParams } from 'react-router'
import { DEFAULT_WINDOW, useWindowName, type WindowName } from '../lib/window.ts'
import { Segments } from './basics.tsx'

const OPTIONS: [WindowName, string][] = [
  ['1h', '1 h'],
  ['24h', '24 h'],
  ['7d', '7 days'],
  ['30d', '30 days'],
]

export function TimeRange() {
  const [, setParams] = useSearchParams()
  return <Segments label="Time range" value={useWindowName()} options={OPTIONS} onChange={(w) => setParams(w === DEFAULT_WINDOW ? {} : { window: w }, { replace: true })} />
}
