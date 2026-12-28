import { RunStatus } from '../gen/canaryguard/v1/scheduler_pb.ts'

export type Look = 'pass' | 'fail' | 'late' | 'none' | 'live'

const LOOKS: Record<RunStatus, [Look, string]> = {
  [RunStatus.UNSPECIFIED]: ['none', 'Unknown'],
  [RunStatus.QUEUED]: ['none', 'Queued'],
  [RunStatus.RUNNING]: ['live', 'Running'],
  [RunStatus.PASSED]: ['pass', 'Passed'],
  [RunStatus.FAILED]: ['fail', 'Failed'],
  [RunStatus.TIMED_OUT]: ['late', 'Timed out'],
  [RunStatus.ERROR]: ['none', 'Error'],
  [RunStatus.LOST]: ['none', 'Lost'],
  [RunStatus.SKIPPED]: ['none', 'Skipped'],
}

export const look = (s: RunStatus): Look => LOOKS[s][0]
export const word = (s: RunStatus): string => LOOKS[s][1]
export const isFinal = (s: RunStatus): boolean => s !== RunStatus.QUEUED && s !== RunStatus.RUNNING && s !== RunStatus.UNSPECIFIED
/** Эти итоги ничего не говорят о проверяемом сервисе. */
export const NOT_COUNTED = [RunStatus.ERROR, RunStatus.LOST, RunStatus.SKIPPED]
