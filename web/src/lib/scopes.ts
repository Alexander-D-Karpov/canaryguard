export const SCOPE_ROWS: [string, string | undefined, string][] = [
  ['Projects', 'projects:read', 'projects:write'],
  ['Scenarios', 'scenarios:read', 'scenarios:write'],
  ['Schedules', 'schedules:read', 'schedules:write'],
  ['Runs', 'runs:read', 'runs:start'],
  ['Secrets', 'secrets:read', 'secrets:write'],
  ['Alerts', 'channels:read', 'channels:write'],
  ['API keys', 'keys:read', 'keys:write'],
  ['Run jobs as an agent', undefined, 'jobs:execute'],
]

export const SCOPE_PRESETS = {
  read: SCOPE_ROWS.flatMap(([, read]) => (read && read !== 'keys:read' ? [read] : [])),
  ci: ['scenarios:read', 'runs:read', 'runs:start'],
  agent: ['jobs:execute'],
}
export type Preset = keyof typeof SCOPE_PRESETS

const nouns: Record<string, string> = { projects: 'projects', scenarios: 'scenarios', schedules: 'schedules', secrets: 'secrets', channels: 'alerts', keys: 'API keys' }

export function describeScopes(scopes: string[], pools: string[]): string {
  const has = new Set(scopes)
  const out: string[] = []
  if (has.has('jobs:execute')) out.push(pools.length ? `Run jobs in ${pools.length === 1 ? 'pool' : 'pools'} ${pools.join(', ')}` : 'Run jobs in any pool')
  if (has.has('runs:start') && has.has('runs:read')) out.push('Start and read runs')
  else if (has.has('runs:start')) out.push('Start runs')
  else if (has.has('runs:read')) out.push('Read runs')
  const writes = Object.keys(nouns).filter((n) => has.has(`${n}:write`))
  const reads = Object.keys(nouns).filter((n) => has.has(`${n}:read`) && !has.has(`${n}:write`))
  if (writes.length) out.push(`Change ${writes.map((n) => nouns[n]).join(', ')}`)
  if (reads.length) out.push(`Read ${reads.map((n) => nouns[n]).join(', ')}`)
  return out.map((s, i) => (i ? s.charAt(0).toLowerCase() + s.slice(1) : s)).join('; ')
}
