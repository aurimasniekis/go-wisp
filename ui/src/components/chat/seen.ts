import { useEffect, useRef, useState } from 'react'

/** How many ids are kept: as many as wisp keeps lines of a chat. */
const KEEP = 500

const key = (operator: string) => `wisp.chat.seen.${operator}`

/** The ids kept for an operator; null when the browser keeps nothing. */
function read(operator: string): string[] | null {
  try {
    const raw = localStorage.getItem(key(operator)) ?? '[]'
    localStorage.setItem(key(operator), raw) // throws where nothing can be kept
    const ids: unknown = JSON.parse(raw)
    return Array.isArray(ids) ? (ids as string[]) : []
  } catch {
    return null
  }
}

/**
 * The lines meant for another channel that the chat window of this browser has shown, per operator, so that one that
 * came while no page was open still counts as new. They are kept by id, which neither a restart of wisp nor a clock
 * set back changes. The page remembers them too: the browser keeps only so many, and may be too full to take more.
 * `seen` is null without storage.
 */
export function useSeen(operator: string | null) {
  const [, setVersion] = useState(0)
  useEffect(() => {
    // Another tab has shown some.
    const changed = () => setVersion((v) => v + 1)
    window.addEventListener('storage', changed)
    return () => window.removeEventListener('storage', changed)
  }, [])
  const shown = useRef(new Set<string>())
  const kept = operator ? read(operator) : null
  const seen = kept ? (id: string) => shown.current.has(id) || kept.includes(id) : null
  const mark = (ids: string[]) => {
    for (const id of ids) shown.current.add(id)
    const old = operator ? read(operator) : null
    if (!old || ids.every((id) => old.includes(id))) return
    try {
      localStorage.setItem(key(operator!), JSON.stringify([...old.filter((id) => !ids.includes(id)), ...ids].slice(-KEEP)))
      setVersion((v) => v + 1)
    } catch {
      // Full: the page still remembers them.
    }
  }
  return { seen, mark }
}
