import { useTransport } from '@connectrpc/connect-query'
import { Code, ConnectError } from '@connectrpc/connect'
import { useEffect, useState } from 'react'
import type { WatchRunResponse } from '../gen/canaryguard/v1/history_pb.ts'
import { historyClient } from './api.ts'
import { EMPTY, reduce, type RunState } from './run-state.ts'

export interface RunStream extends RunState {
  live: boolean
  refused?: unknown
  /** На сколько часы страницы впереди часов теста, мс. */
  skew: number
}

const START: RunStream = { ...EMPTY, live: false, skew: 0 }
// Чаще перерисовывать незаметно глазу, а событий бывают тысячи.
const DRAW_EVERY = 60

/** Следит за запуском. После обрыва продолжает с последней позиции. Компонент
 * на другой запуск пересоздают через key. */
export function useRunStream(runId: string): RunStream {
  const transport = useTransport()
  const [state, setState] = useState<RunStream>(START)

  useEffect(() => {
    const abort = new AbortController()
    const { signal } = abort
    const client = historyClient(transport)
    let pending: WatchRunResponse[] = []
    let timer: ReturnType<typeof setTimeout> | undefined
    let position = 0n
    let finished = false
    let skew = Infinity

    const draw = () => {
      timer = undefined
      const batch = pending
      pending = []
      const seen = Number.isFinite(skew) ? skew : 0
      setState((s) => ({ ...s, ...reduce(s, batch), live: true, skew: seen }))
    }
    const take = (message: WatchRunResponse) => {
      const { update } = message
      if (update.case === 'event') {
        position = update.value.position
        const at = update.value.event?.time
        // Свежее событие приходит почти сразу. Самая маленькая разница и есть
        // расхождение часов.
        if (at) skew = Math.min(skew, Date.now() - Number(at.seconds) * 1000 - at.nanos / 1e6)
      } else if (update.case === 'finished') {
        finished = true
      }
      pending.push(message)
      timer ??= setTimeout(draw, DRAW_EVERY)
    }

    const follow = async () => {
      let pause = 500
      while (!signal.aborted) {
        try {
          for await (const message of client.watchRun(once(runId, position), { signal })) {
            pause = 500
            take(message)
          }
          // Сервер закрывает поток сам, когда о завершённом запуске давно нет
          // новостей.
          if (finished) return
        } catch (e) {
          if (signal.aborted) return
          const { code } = ConnectError.from(e)
          if (code === Code.NotFound || code === Code.PermissionDenied || code === Code.Unauthenticated) {
            setState((s) => ({ ...s, live: false, refused: e }))
            return
          }
        }
        setState((s) => (s.live ? { ...s, live: false } : s))
        await new Promise((r) => setTimeout(r, pause))
        pause = Math.min(pause * 2, 10_000)
      }
    }
    void follow()
    return () => {
      abort.abort()
      clearTimeout(timer)
    }
  }, [transport, runId])

  return state
}

async function* once(runId: string, after: bigint) {
  yield { runId, after }
}
