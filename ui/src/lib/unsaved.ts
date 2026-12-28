import { onlineManager } from '@tanstack/react-query'
import { useEffect, useSyncExternalStore } from 'react'

/**
 * Text that only this page has. When the session ends while there is some, the page is held: it stays as it is, with a
 * notice (SignedOutNotice), so the text can be copied, and asks the server for nothing more on its own. Without any,
 * it goes to sign-in at once. Nothing is stored: the text lives in the editors' state only.
 */

const editors = new Set<symbol>()
const listeners = new Set<() => void>()
let held = false

/** Called by every editor of free text with whether it has text that is neither saved nor sent. */
export function useUnsaved(unsaved: boolean) {
  useEffect(() => {
    if (!unsaved) return
    const editor = Symbol()
    editors.add(editor)
    return () => {
      editors.delete(editor)
    }
  }, [unsaved])
}

export const hasUnsaved = () => editors.size > 0

export const isHeld = () => held

/** Calls fn when the page is held. Returns the unregister function. */
export function onHeld(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

export const useHeld = () => useSyncExternalStore(onHeld, isHeld)

/** The session has ended: holds the page when there is text to lose, and says whether it is held. */
export function holdPage(): boolean {
  if (held) return true
  if (!hasUnsaved()) return false
  held = true
  // Queries, their polls and retries pause while offline; a network coming back must not resume them.
  onlineManager.setEventListener(() => undefined)
  onlineManager.setOnline(false)
  for (const fn of [...listeners]) fn()
  return true
}

/** For tests: the app leaves a held page only by loading another one. */
export function releasePage() {
  held = false
  editors.clear()
  onlineManager.setOnline(true)
}
