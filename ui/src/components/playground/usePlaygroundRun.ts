import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useReducer, useState } from 'react'
import { api } from '@/api/client'
import { API_PREFIX } from '@/api/session'
import { initialPg, pgReducer, type PgEvent } from '@/lib/playground'
import { followStream } from '@/lib/stream'

export type StreamState = 'off' | 'connecting' | 'live' | 'ended'

/**
 * Follows an operator's playground events (GET /playground/{operator}/events) into the page's record. The stream is
 * the operator's, not one run's: it replays the recent events first, goes on across restarts (a restart is an event),
 * and the browser resumes after the last id when it reconnects by itself (a stream it gave up on is opened again and
 * replays them all). A restart of wisp starts a new record (a "log" event tells). An "end" event means the server shut
 * the playground.
 */
export function usePlaygroundRun(operator: string | null) {
  const qc = useQueryClient()
  const [state, dispatch] = useReducer(pgReducer, initialPg)
  const [stream, setStream] = useState<StreamState>('off')

  useEffect(() => {
    dispatch({ type: 'reset' })
  }, [operator])

  useEffect(() => {
    if (!operator || typeof EventSource === 'undefined') {
      setStream('off')
      return
    }
    setStream('connecting')
    let log: number | undefined
    return followStream({
      url: () => `${API_PREFIX}/playground/${encodeURIComponent(operator)}/events`,
      onOpen: () => setStream('live'),
      onError: (closed) => setStream(closed ? 'off' : 'connecting'),
      // Signed out, or the operator is no longer this account's: asking again changes nothing. Anything else may pass,
      // as for the web chat. A check that never answers is given up after 10 s. It asks for the operator's chat lines:
      // that answers 404 only when the account can't see the operator, whether or not a playground runs.
      mayRetry: () =>
        api.GET('/chat/{operator}/messages', { params: { path: { operator }, query: { after: Number.MAX_SAFE_INTEGER } }, signal: AbortSignal.timeout(10_000) }).then(
          ({ response, error }) =>
            !(response.status === 401 || (response.status === 403 && error?.code === 'forbidden') || (response.status === 404 && error?.code === 'not_found')),
          () => true,
        ),
      listen: (es) => {
        // Which log the server has: another one means wisp restarted, and what the page shows was the one before.
        es.addEventListener('log', (m) => {
          const next = (JSON.parse((m as MessageEvent<string>).data) as { start: number }).start
          if (log !== undefined && next !== log) {
            dispatch({ type: 'reset' })
            void qc.invalidateQueries({ queryKey: ['playground'] })
          }
          log = next
        })
        es.addEventListener('playground', (m) => {
          let ev: PgEvent | undefined
          try {
            ev = JSON.parse((m as MessageEvent<string>).data) as PgEvent
            dispatch({ type: 'event', ev })
          } catch {
            // a malformed event shows nothing
          }
          void qc.invalidateQueries({ queryKey: ev?.kind === 'system' ? ['playground'] : ['playground', operator, 'sessions'] })
        })
        es.addEventListener('end', () => {
          es.close()
          setStream('ended')
          dispatch({ type: 'ended' })
          void qc.invalidateQueries({ queryKey: ['playground'] })
        })
      },
    })
  }, [operator, qc])

  return { state, dispatch, stream }
}
