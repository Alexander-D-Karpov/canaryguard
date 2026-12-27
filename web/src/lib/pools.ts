import type { Agent } from '../gen/canaryguard/v1/scheduler_pb.ts'
import { ms, plural, SECOND } from './format.ts'

/** Агент спрашивает задание постоянно, а занятый продлевает аренду раз в 15
 * секунд. Сорок пять секунд тишины значат, что его нет. */
const ONLINE = 45 * SECOND

export const isOnline = (a: Agent, now: number): boolean => now - (ms(a.lastSeenAt) ?? 0) < ONLINE

export interface PoolView {
  name: string
  online: number
  label: string
}

export function poolsOf(agents: Agent[], now: number): PoolView[] {
  const online = new Map<string, number>()
  for (const a of agents) online.set(a.pool, (online.get(a.pool) ?? 0) + (isOnline(a, now) ? 1 : 0))
  return [...online]
    .map(([name, n]) => ({ name, online: n, label: `${name}, ${n ? `${plural(n, 'agent')} online` : 'no agents online'}` }))
    .sort((a, b) => Number(b.online > 0) - Number(a.online > 0) || a.name.localeCompare(b.name))
}
