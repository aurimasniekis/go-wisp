import type { QueryClient, QueryKey } from '@tanstack/react-query'
import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { API_PREFIX } from '@/api/session'

/** One event of the change feed (GET /api/v1/watch, `event: change`). The feed is SSE and not in the OpenAPI document. */
export interface Change {
  seq: number
  at?: string
  type: string
  id: string
  action: string
  version?: number
}

export type LiveState = 'live' | 'connecting' | 'offline'

/** Everything: a gap in the feed (or a reconnect) means the cache can no longer be trusted. */
export const ALL: QueryKey = []

/**
 * The query keys a change makes stale (api/keys.ts). Configuration kinds are the change's type, so a kind the server
 * adds later is covered without a change here.
 */
export function keysForChange(c: Pick<Change, 'type' | 'id'>): QueryKey[] {
  switch (c.type) {
    case 'prompt':
      return [['prompts']]
    case 'secret':
      return [['secrets']]
    case 'conversation':
      return [['conversations'], ['conversation', c.id]]
    case 'feedback':
      // The change names the comment, not its conversation: every open conversation page and the lists' counts.
      return [['feedback'], ['conversation'], ['conversations']]
    default:
      return c.type ? [['config', c.type]] : []
  }
}

/** Collects keys and invalidates each once per tick of `delay` ms, so a burst of changes costs one refetch per query. */
export function batcher(qc: Pick<QueryClient, 'invalidateQueries'>, delay = 150) {
  const pending = new Map<string, QueryKey>()
  let timer: ReturnType<typeof setTimeout> | undefined
  const flush = () => {
    timer = undefined
    const ks = [...pending.values()]
    pending.clear()
    if (ks.some((k) => k.length === 0)) {
      void qc.invalidateQueries()
      return
    }
    for (const queryKey of ks) void qc.invalidateQueries({ queryKey })
  }
  return {
    add(ks: QueryKey[]) {
      for (const k of ks) pending.set(JSON.stringify(k), k)
      if (ks.length && timer === undefined) timer = setTimeout(flush, delay)
    },
    flush,
    cancel() {
      if (timer !== undefined) clearTimeout(timer)
      pending.clear()
    },
  }
}

const RETRY_MS = [2_000, 5_000, 15_000, 30_000]

/**
 * Follows the change feed with one EventSource for the app and invalidates what each change touches. The browser
 * reconnects by itself with Last-Event-ID; when it gives up (the server refused the stream) this retries with backoff.
 */
export function useWatch(): LiveState {
  const qc = useQueryClient()
  const supported = typeof EventSource !== 'undefined'
  const [state, setState] = useState<LiveState>(supported ? 'connecting' : 'offline')

  useEffect(() => {
    if (!supported) return
    const batch = batcher(qc)
    let es: EventSource | undefined
    let retry: ReturnType<typeof setTimeout> | undefined
    let failures = 0
    let dropped = false
    let stopped = false

    const connect = () => {
      es = new EventSource(`${API_PREFIX}/watch?live=1`)
      es.onopen = () => {
        setState('live')
        failures = 0
        // Changes may have been missed while the stream was down.
        if (dropped) batch.add([ALL])
        dropped = false
      }
      es.onerror = () => {
        dropped = true
        if (es?.readyState === EventSource.CLOSED) {
          setState('offline')
          es.close()
          if (!stopped) retry = setTimeout(connect, RETRY_MS[Math.min(failures++, RETRY_MS.length - 1)])
        } else {
          setState('connecting')
        }
      }
      es.addEventListener('change', (ev) => {
        try {
          batch.add(keysForChange(JSON.parse((ev as MessageEvent<string>).data) as Change))
        } catch {
          // a malformed event changes nothing
        }
      })
      es.addEventListener('gap', () => batch.add([ALL]))
    }
    connect()
    return () => {
      stopped = true
      if (retry !== undefined) clearTimeout(retry)
      batch.cancel()
      es?.close()
    }
  }, [qc, supported])

  return state
}
