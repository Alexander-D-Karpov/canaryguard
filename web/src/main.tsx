import '@fontsource-variable/onest'
import '@fontsource-variable/jetbrains-mono'
import './app.css'
import type { Transport } from '@connectrpc/connect'
import { TransportProvider } from '@connectrpc/connect-query'
import { QueryClientProvider } from '@tanstack/react-query'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { createBrowserRouter, Link, Outlet, RouterProvider } from 'react-router'
import { newQueryClient, realTransport } from './lib/api.ts'
import { ProjectProvider } from './lib/project.tsx'
import { Agents } from './pages/agents.tsx'
import { Alerts } from './pages/alerts.tsx'
import { Login } from './pages/login.tsx'
import { Overview } from './pages/overview.tsx'
import { RunPage } from './pages/run.tsx'
import { Runs } from './pages/runs.tsx'
import { EditScenario, NewScenario } from './pages/scenario-form.tsx'
import { ScenarioPage } from './pages/scenario.tsx'
import { Settings } from './pages/settings.tsx'
import { Shell } from './parts/shell.tsx'

function NotFound() {
  return (
    <>
      <h1>Page not found</h1>
      <p>
        <Link to="/">Go to the overview</Link>
      </p>
    </>
  )
}

function Broken() {
  return (
    <div className="app">
      <main className="page">
        <h1>This page broke</h1>
        <p className="muted">Reload it. If it breaks again, the browser console has the details.</p>
        <p>
          <a href="/">Go to the overview</a>
        </p>
      </main>
    </div>
  )
}

const router = createBrowserRouter([
  { path: '/login', element: <Login />, errorElement: <Broken /> },
  {
    element: (
      <ProjectProvider>
        <Shell />
      </ProjectProvider>
    ),
    errorElement: <Broken />,
    children: [
      { index: true, element: <Overview /> },
      {
        path: 'scenarios',
        element: <Outlet />,
        children: [
          { path: 'new', element: <NewScenario /> },
          { path: ':id', element: <ScenarioPage /> },
          { path: ':id/edit', element: <EditScenario /> },
        ],
      },
      { path: 'runs', element: <Runs /> },
      { path: 'runs/:id', element: <RunPage /> },
      { path: 'agents', element: <Agents /> },
      { path: 'alerts', element: <Alerts /> },
      { path: 'settings/:section?', element: <Settings /> },
      { path: '*', element: <NotFound /> },
    ],
  },
])

const transport: Transport = import.meta.env.MODE === 'mock' ? (await import('./mock/server.ts')).mockTransport() : realTransport()

const root = document.getElementById('root')
if (root) {
  createRoot(root).render(
    <StrictMode>
      <TransportProvider transport={transport}>
        <QueryClientProvider client={newQueryClient()}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TransportProvider>
    </StrictMode>,
  )
}
