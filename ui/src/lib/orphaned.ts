import type { Mutation, QueryClient } from '@tanstack/react-query'
import { notifyError } from './notify'
import { stepUpNeed } from './stepUp'

/**
 * Says that an action failed when nothing shows it any more: the person left its page or closed its dialog before the
 * answer came, or ran the same one again. Not for a password prompt the person cancelled. A mutation that says its own errors sets `meta: { saysErrors: true }`.
 */
export function watchOrphanedErrors(client: QueryClient): void {
  const shownBy = new WeakMap<Mutation, Set<object>>()
  client.getMutationCache().subscribe((e) => {
    if (e.type === 'observerAdded') shownBy.set(e.mutation, (shownBy.get(e.mutation) ?? new Set()).add(e.observer))
    else if (e.type === 'observerRemoved') shownBy.get(e.mutation)?.delete(e.observer)
    else if (e.type === 'updated' && e.action.type === 'error' && !shownBy.get(e.mutation)?.size && !e.mutation.meta?.saysErrors && !stepUpNeed(e.action.error))
      notifyError(e.action.error, 'An earlier action failed')
  })
}
