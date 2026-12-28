import { useMutation } from '@connectrpc/connect-query'
import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { Link, Outlet, useLocation, useNavigate } from 'react-router'
import { AuthService } from '../gen/canaryguard/v1/auth_pb.ts'
import { signedOut } from '../lib/api.ts'
import { useTheme } from '../lib/hooks.ts'
import { useProjects } from '../lib/project.tsx'
import { Button } from './basics.tsx'
import { Bird, Icon, type IconName } from './icon.tsx'

const TABS: [string, string, IconName][] = [
  ['/', 'Overview', 'overview'],
  ['/runs', 'Runs', 'runs'],
  ['/agents', 'Agents', 'agents'],
  ['/alerts', 'Alerts', 'alerts'],
  ['/settings', 'Settings', 'settings'],
]

function Tabs({ className }: { className: string }) {
  const { pathname } = useLocation()
  // Сценарий открывают с главного экрана, поэтому он живёт под ним.
  const active = (to: string) => (to === '/' ? pathname === '/' || pathname.startsWith('/scenarios') : pathname.startsWith(to))
  return (
    <nav className={className} aria-label={className === 'dock' ? 'Sections' : 'Main'}>
      {TABS.map(([to, name, icon]) => (
        <Link key={to} to={to} aria-current={active(to) ? 'page' : undefined}>
          <Icon name={icon} />
          {name}
        </Link>
      ))}
    </nav>
  )
}

export function Shell() {
  const [theme, toggle] = useTheme()
  const { list, current, select } = useProjects()
  const navigate = useNavigate()
  const { pathname } = useLocation()
  const queries = useQueryClient()
  const logout = useMutation(AuthService.method.logout)
  const main = useRef<HTMLElement>(null)

  useEffect(() => {
    const leave = () => {
      // Отказов приходит несколько сразу, а запомнить нужно место до первого.
      if (window.location.pathname === '/login') return
      queries.clear()
      void navigate('/login', { replace: true, state: { from: window.location.pathname + window.location.search } })
    }
    signedOut.addEventListener('out', leave)
    return () => signedOut.removeEventListener('out', leave)
  }, [navigate, queries])

  // Новый экран начинается сверху, и читалка читает его, а не шапку.
  useEffect(() => {
    window.scrollTo(0, 0)
    main.current?.focus({ preventScroll: true })
  }, [pathname])

  return (
    <div className="app">
      <a className="btn skip" href="#main">
        Skip to content
      </a>
      <header className="top">
        <Link className="brand" to="/">
          <Bird />
          CanaryGuard
        </Link>
        <Tabs className="tabs" />
        <div className="end">
          {list.length > 1 && (
            <select
              aria-label="Project"
              value={current?.id}
              onChange={(e) => {
                select(e.target.value)
                if (/^\/(scenarios|runs)\/./.test(pathname)) void navigate('/')
              }}
            >
              {list.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
          )}
          <Button kind="quiet icon" icon="theme" aria-label={theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'} onClick={toggle} />
          <Button
            kind="quiet icon"
            icon="out"
            aria-label="Sign out"
            onClick={() => {
              void logout.mutateAsync({}).finally(() => {
                queries.clear()
                void navigate('/login', { replace: true })
              })
            }}
          />
        </div>
      </header>
      <main className="page" id="main" ref={main} tabIndex={-1}>
        <Outlet />
      </main>
      <Tabs className="dock" />
    </div>
  )
}
