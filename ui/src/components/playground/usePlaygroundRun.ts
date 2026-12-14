import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useReducer, useState } from 'react'
import { API_PREFIX } from '@/api/session'
import { initialPg, pgReducer, type PgEvent } from '@/lib/playground'

export type StreamState = 'off' | 'connecting' | 'live' | 'ended'

/**
 * Follows a running playground's event stream (GET /playground/{operator}/events) into the page's record. The stream
 * replays the run's recent events first; the browser resumes after the last id when it reconnects; an "end" event
 * means the run stopped. `run` names one run (its start time): a new run starts a new record, as its sequence numbers
 * start again.
 */
export function usePlaygroundRun(operator: string | null, run: string | null) {
  const qc = useQueryClient()
  const [state, dispatch] = useReducer(pgReducer, initialPg)
  const [stream, setStream] = useState<StreamState>('off')

  useEffect(() => {
    dispatch({ type: 'reset' })
  }, [operator, run])

  useEffect(() => {
    if (!operator || !run || typeof EventSource === 'undefined') {
      setStream('off')
      return
    }
    setStream('connecting')
    const es = new EventSource(`${API_PREFIX}/playground/${encodeURIComponent(operator)}/events`)
    es.onopen = () => setStream('live')
    es.onerror = () => setStream(es.readyState === EventSource.CLOSED ? 'off' : 'connecting')
    es.addEventListener('playground', (m) => {
      try {
        dispatch({ type: 'event', ev: JSON.parse((m as MessageEvent<string>).data) as PgEvent })
      } catch {
        // a malformed event shows nothing
      }
      void qc.invalidateQueries({ queryKey: ['playground', operator, 'sessions'] })
    })
    es.addEventListener('end', () => {
      es.close()
      setStream('ended')
      dispatch({ type: 'ended' })
      void qc.invalidateQueries({ queryKey: ['playground'] })
    })
    return () => es.close()
  }, [operator, run, qc])

  return { state, dispatch, stream }
}
