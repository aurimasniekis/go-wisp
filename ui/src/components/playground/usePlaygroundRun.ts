import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useReducer, useState } from 'react'
import { API_PREFIX } from '@/api/session'
import { initialPg, pgReducer, type PgEvent } from '@/lib/playground'

export type StreamState = 'off' | 'connecting' | 'live' | 'ended'

/**
 * Follows an operator's playground events (GET /playground/{operator}/events) into the page's record. The stream is
 * the operator's, not one run's: it replays the recent events first, goes on across restarts (a restart is an event),
 * and the browser resumes after the last id when it reconnects. An "end" event means the server shut the playground.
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
    const es = new EventSource(`${API_PREFIX}/playground/${encodeURIComponent(operator)}/events`)
    es.onopen = () => setStream('live')
    es.onerror = () => setStream(es.readyState === EventSource.CLOSED ? 'off' : 'connecting')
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
    return () => es.close()
  }, [operator, qc])

  return { state, dispatch, stream }
}
