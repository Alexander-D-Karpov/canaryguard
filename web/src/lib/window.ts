import { create } from '@bufbuild/protobuf'
import { type Duration, DurationSchema } from '@bufbuild/protobuf/wkt'
import { useSearchParams } from 'react-router'

const HOUR = 3600
const seconds = (n: number) => create(DurationSchema, { seconds: BigInt(n) })

const WINDOWS = { '1h': seconds(HOUR), '24h': seconds(24 * HOUR), '7d': seconds(7 * 24 * HOUR), '30d': seconds(30 * 24 * HOUR) }
export type WindowName = keyof typeof WINDOWS
export const DEFAULT_WINDOW: WindowName = '24h'

/** Окно показателей живёт в адресе: ссылка открывает то же, что видел автор. */
export function useWindowName(): WindowName {
  const [params] = useSearchParams()
  const asked = params.get('window')
  return asked && Object.hasOwn(WINDOWS, asked) ? (asked as WindowName) : DEFAULT_WINDOW
}

export const useWindow = (): Duration => WINDOWS[useWindowName()]
