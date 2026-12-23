import { useEffect, useRef } from 'react'

/** Whether the component is gone, for an answer that comes after it: read `current` then. */
export function useGone() {
  const gone = useRef(false)
  useEffect(() => {
    gone.current = false
    return () => { gone.current = true }
  }, [])
  return gone
}
