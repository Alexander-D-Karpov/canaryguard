import { useQuery } from '@connectrpc/connect-query'
import { createContext, type ReactNode, use, useCallback, useMemo, useState } from 'react'
import { type Project, ProjectService } from '../gen/canaryguard/v1/control_pb.ts'
import { save, stored } from './hooks.ts'

interface Projects {
  list: Project[]
  current: Project | undefined
  loading: boolean
  error: unknown
  select: (id: string) => void
}

const Context = createContext<Projects>({ list: [], current: undefined, loading: true, error: null, select: () => {} })

export const useProjects = () => use(Context)

export function ProjectProvider({ children }: { children: ReactNode }) {
  const { data, error, isPending } = useQuery(ProjectService.method.listProjects, {})
  const [chosen, setChosen] = useState(() => stored('project'))
  const select = useCallback((id: string) => {
    setChosen(id)
    save('project', id)
  }, [])
  const value = useMemo(() => {
    const list = data?.projects ?? []
    return { list, current: list.find((p) => p.id === chosen) ?? list[0], loading: isPending, error, select }
  }, [data, chosen, isPending, error, select])
  return <Context value={value}>{children}</Context>
}
