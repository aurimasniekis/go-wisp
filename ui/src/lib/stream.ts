import { isHeld, onHeld } from './unsaved'

/**
 * An EventSource that is opened again when the browser gives up on it. The browser reconnects by itself after a dropped
 * connection, but not once the server refuses the stream, as a reverse proxy does with 502 while wisp is down.
 */

/**
 * Whether wisp's answer to a request like the stream's says that asking again changes nothing: signed out (the API
 * client goes to sign-in), not allowed any more, or not there for this account. A proxy's 403 or 404, without wisp's
 * code, can pass.
 */
export function refused(response: Response, error?: { code?: string }): boolean {
  return response.status === 401 || (response.status === 403 && error?.code === 'forbidden') || (response.status === 404 && error?.code === 'not_found')
}

/** The pauses between attempts, the last one from then on. */
export const RETRY_MS = [2_000, 5_000, 15_000, 30_000]

export interface Stream {
  /** Asked for again at every attempt, so that it can say where to resume. */
  url: () => string
  /** Adds the listeners to each new EventSource. */
  listen: (es: EventSource) => void
  onOpen: () => void
  /** The stream failed: closed when the browser has given up on it, else it is reconnecting by itself. */
  onError: (closed: boolean) => void
  /** Asked before opening it again, as an EventSource does not say why it failed; false ends the attempts. */
  mayRetry?: () => Promise<boolean>
}

/** Follows the stream with growing pauses between attempts until the returned function is called. */
export function followStream({ url, listen, onOpen, onError, mayRetry }: Stream): () => void {
  let es: EventSource | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  let failures = 0
  let stopped = false

  const connect = () => {
    // A held page (lib/unsaved) is signed out.
    if (isHeld()) return onError(true)
    es = new EventSource(url())
    es.onopen = () => {
      failures = 0
      onOpen()
    }
    es.onerror = () => {
      const closed = es?.readyState === EventSource.CLOSED
      onError(closed)
      if (!closed || stopped) return
      es?.close()
      timer = setTimeout(retry, RETRY_MS[Math.min(failures++, RETRY_MS.length - 1)])
    }
    listen(es)
  }
  const retry = async () => {
    const may = mayRetry ? await mayRetry() : true
    // It can be stopped while the question is out.
    if (may && !stopped) connect()
  }
  const stop = () => {
    stopped = true
    unheld()
    clearTimeout(timer)
    es?.close()
  }
  const unheld = onHeld(() => {
    onError(true)
    stop()
  })
  connect()

  return stop
}
