import { ApiError } from '@/api/client'

/**
 * How a failed write reads to the user. Every configuration write is checked against the whole setup, so a 422's
 * detail lists what would break, one finding per line; a 412 means someone else changed the resource first.
 */
export type ProblemKind = 'conflict' | 'invalid' | 'forbidden' | 'missing' | 'unavailable' | 'other'

export function problemKind(e: unknown): ProblemKind {
  if (!(e instanceof ApiError)) return 'other'
  switch (e.status) {
    case 412:
    case 409:
      return e.status === 409 && e.code !== 'precondition_failed' ? 'other' : 'conflict'
    case 400:
    case 422:
      return 'invalid'
    case 403:
      return 'forbidden'
    case 404:
      return 'missing'
    case 503:
      return 'unavailable'
    default:
      return 'other'
  }
}

/** The findings in a problem's detail: one per non-empty line. */
export function problemLines(e: unknown): string[] {
  const msg = e instanceof Error ? e.message : String(e ?? '')
  return msg.split('\n').map((l) => l.trim()).filter(Boolean)
}

export const isConflict = (e: unknown) => problemKind(e) === 'conflict'
