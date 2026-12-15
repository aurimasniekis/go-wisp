import type { ConversationDetail, Item } from '@/api/client'

/** How far back a live poll reaches: items are written in batches, so one can land a little after a later one. */
export const OVERLAP_MS = 10_000

/** The item id a live poll asks for items after: the last one older than OVERLAP_MS before the newest, or '' for all. */
export function pollAfter(items: Item[]): string {
  if (items.length === 0) return ''
  const edge = Date.parse(items[items.length - 1].ts) - OVERLAP_MS
  for (let i = items.length - 1; i >= 0; i--) {
    if (Date.parse(items[i].ts) <= edge) return items[i].id
  }
  return ''
}

const HEADER = ['ended_at', 'last_at', 'live', 'summary'] as const

/**
 * Folds a live poll into the conversation on screen: new items in id order, sessions by id, the fresh header and
 * feedback. Returns `old` itself when nothing changed, so the page doesn't render again.
 */
export function mergeLive(old: ConversationDetail, next: ConversationDetail): ConversationDetail {
  const have = new Set(old.items.map((i) => i.id))
  const added = next.items.filter((i) => !have.has(i.id))
  const sessionIds = new Set(old.sessions.map((s) => s.id))
  const sessions = next.sessions.filter((s) => !sessionIds.has(s.id))
  const header = HEADER.some((k) => JSON.stringify((old as Record<string, unknown>)[k]) !== JSON.stringify((next as Record<string, unknown>)[k]))
  const feedback = JSON.stringify(old.feedback_items) !== JSON.stringify(next.feedback_items)
  if (added.length === 0 && sessions.length === 0 && !header && !feedback) return old
  const items = added.length === 0 ? old.items : [...old.items, ...added].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
  return {
    ...old,
    ...Object.fromEntries(HEADER.map((k) => [k, (next as Record<string, unknown>)[k]])),
    items,
    sessions: sessions.length === 0 ? old.sessions : [...old.sessions, ...sessions],
    feedback_items: feedback ? next.feedback_items : old.feedback_items,
  }
}
