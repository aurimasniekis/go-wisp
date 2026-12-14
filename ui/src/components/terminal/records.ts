import type { Schemas } from '@/api/client'

export type RecordingRecord = Schemas['RecordingRecord']

/** How a stream starts (GET /workers/{id}/recording/stream, event "tail"): the end of the recording. */
export interface RecordingTail {
  records: RecordingRecord[]
  /** Base64 escape sequences that restore the terminal modes the skipped output set. */
  prelude?: string
  cols?: number
  rows?: number
  /** Bytes of output before the tail. */
  skipped: number
  last_seq: number
  /** Whether the worker still runs: records follow. */
  live: boolean
}

/** The subset of the ghostty-web Terminal a recording is applied to (keeps this logic testable without WebAssembly). */
export interface Screen {
  write(data: string | Uint8Array): void
  resize(cols: number, rows: number): void
  reset(): void
}

/** What a recording says about its terminal so far. */
export interface RecordingSummary {
  cols: number
  rows: number
  gaps: number
  truncated: boolean
  closed: boolean
  exitCode?: number
  reason?: string
  lastSeq: number
  /** Bytes of output a stream's tail left out. */
  skipped: number
}

export const emptySummary = (): RecordingSummary => ({ cols: 0, rows: 0, gaps: 0, truncated: false, closed: false, lastSeq: 0, skipped: 0 })

/** Decodes base64 bytes (output is raw bytes: a UTF-8 character may be split across records). */
export function decode(b64: string | undefined): Uint8Array {
  if (!b64) return new Uint8Array()
  const bin = atob(b64)
  const out = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i)
  return out
}

/**
 * Applies one record to a screen and a summary. Gaps and truncation are never drawn into the terminal (they would look
 * like program output); the view shows them as badges.
 */
export function apply(screen: Screen | null, sum: RecordingSummary, r: RecordingRecord): RecordingSummary {
  const next = { ...sum, lastSeq: Math.max(sum.lastSeq, r.seq) }
  switch (r.k) {
    case 'open':
    case 'size':
      if (r.cols && r.rows) {
        next.cols = r.cols
        next.rows = r.rows
        screen?.resize(r.cols, r.rows)
      }
      break
    case 'o':
      screen?.write(decode(r.d))
      break
    case 'gap':
      next.gaps++
      break
    case 'trunc':
      next.truncated = true
      break
    case 'close':
      next.closed = true
      next.exitCode = r.exit_code
      next.reason = r.reason
      break
    default:
      break
  }
  return next
}

/** Starts a screen afresh from a stream's tail: the size in effect, the prelude, then the tail's records. */
export function applyTail(screen: Screen, tail: RecordingTail): RecordingSummary {
  screen.reset()
  let sum: RecordingSummary = { ...emptySummary(), skipped: tail.skipped }
  if (tail.cols && tail.rows) {
    sum.cols = tail.cols
    sum.rows = tail.rows
    screen.resize(tail.cols, tail.rows)
  }
  const prelude = decode(tail.prelude)
  if (prelude.length > 0) screen.write(prelude)
  for (const r of tail.records) sum = apply(screen, sum, r)
  return { ...sum, lastSeq: Math.max(sum.lastSeq, tail.last_seq) }
}

/** Applies records[0..end) from a clean screen (seeking re-renders from the start: terminal state is not invertible). */
export function renderTo(screen: Screen, records: RecordingRecord[], end: number): RecordingSummary {
  screen.reset()
  let sum = emptySummary()
  for (let i = 0; i < Math.min(end, records.length); i++) sum = apply(screen, sum, records[i])
  return sum
}

/** Idle stretches longer than this are shortened in replay, so a recording of a long-idle worker stays watchable. */
export const MAX_IDLE_MS = 2_000

/** The replay timeline: each record's offset in ms from the first, with idle stretches cut to MAX_IDLE_MS. */
export function timeline(records: RecordingRecord[]): number[] {
  const out: number[] = []
  let at = 0
  for (let i = 0; i < records.length; i++) {
    if (i > 0) at += Math.min((records[i].t - records[i - 1].t) / 1000, MAX_IDLE_MS)
    out.push(at)
  }
  return out
}

/** The index of the first record at or after an offset of a timeline (binary search; offsets only grow). */
export function indexAt(offsets: number[], ms: number): number {
  let lo = 0
  let hi = offsets.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (offsets[mid] < ms) lo = mid + 1
    else hi = mid
  }
  return lo
}

/** m:ss, or h:mm:ss, for a replay position. */
export function clock(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const ss = String(s % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}
