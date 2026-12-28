import type { Look } from '../lib/status.ts'

const PATHS = {
  overview: <path d="M3 16V9M7.7 16V4M12.3 16v-5M17 16V7" />,
  runs: <path d="M7 5h10M7 10h10M7 15h10M3 5h.01M3 10h.01M3 15h.01" />,
  agents: (
    <>
      <rect x="3" y="3.5" width="14" height="5.5" rx="1.2" />
      <rect x="3" y="11" width="14" height="5.5" rx="1.2" />
      <path d="M6 6.2h.01M6 13.8h.01" />
    </>
  ),
  alerts: <path d="M5 13.5V9a5 5 0 0 1 10 0v4.5l1.5 1.5h-13zM8.5 17.2h3" />,
  settings: (
    <>
      <path d="M3 6h7M14 6h3M3 14h3M10 14h7" />
      <circle cx="12" cy="6" r="2" />
      <circle cx="8" cy="14" r="2" />
    </>
  ),
  theme: <path d="M16.5 11.8A6.8 6.8 0 0 1 8.2 3.5a6.8 6.8 0 1 0 8.3 8.3z" />,
  out: <path d="M8 3.5H4.5v13H8M12.5 6.5 16 10l-3.5 3.5M16 10H8" />,
  plus: <path d="M10 4v12M4 10h12" />,
  play: <path d="M6 4.2v11.6L15.5 10z" />,
  edit: <path d="M4 16l.8-3.4L13.4 4l2.6 2.6-8.6 8.6z" />,
  back: <path d="M12 4.5 6.5 10l5.5 5.5" />,
  copy: (
    <>
      <rect x="7" y="7" width="9.5" height="9.5" rx="1.5" />
      <path d="M13 7V3.5H3.5V13H7" />
    </>
  ),
  down: <path d="M10 3.5v9M6 9l4 4 4-4M4 16.5h12" />,
  trash: <path d="M4 6h12M8 6V4h4v2M6 6l.6 10.5h6.8L14 6" />,
  image: (
    <>
      <rect x="3" y="4" width="14" height="12" rx="1.5" />
      <path d="M3.5 14l4-4 3 3 2-2 4 4" />
      <circle cx="13" cy="7.5" r="1" />
    </>
  ),
  file: <path d="M5 3h7l3.5 3.5V17H5zM12 3v4h3.5" />,
  send: <path d="M17 3 9 11M17 3l-5 14-3-6-6-3z" />,
}

export type IconName = keyof typeof PATHS

export function Icon({ name, size = 18 }: { name: IconName; size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      {PATHS[name]}
    </svg>
  )
}

const MARKS: Record<Look, React.ReactNode> = {
  pass: <path d="M5.4 8.2 7.2 10l3.5-3.8" />,
  fail: <path d="M5.8 5.8l4.4 4.4M10.2 5.8l-4.4 4.4" />,
  late: <path d="M8 4.6V8l2.2 1.5" />,
  none: <path d="M5.4 8h5.2" />,
  live: <path d="M7 5.8v4.4L10.4 8z" />,
}

export function Mark({ look, children }: { look: Look; children: string }) {
  return (
    <span className={`st ${look}`} title={children}>
      <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <circle cx="8" cy="8" r="6.2" strokeDasharray={look === 'live' ? '9 4' : undefined} />
        {MARKS[look]}
      </svg>
      <span>{children}</span>
    </span>
  )
}

export function Bird() {
  return (
    <svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true">
      <path d="M4 21c1-7 4-9 5-13a5 5 0 0 1 10 1c0 7-5 11-12 12z" fill="#ffd02b" />
      <path d="M18.6 7.2 23 9l-4.2 1.6z" fill="#f08a4b" />
      <circle cx="15" cy="8" r="1.2" fill="#1d1a05" />
    </svg>
  )
}
