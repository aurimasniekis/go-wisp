import { keepPreviousData, useInfiniteQuery, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { useEffect } from 'react'
import { mergeLive, pollAfter } from '@/lib/liveConversation'
import { RETRY_MS } from '@/lib/stream'
import { holdPage, isHeld } from '@/lib/unsaved'
import { auth, type Me } from './auth'
import { api, unwrap, type ConversationDetail, type Schemas } from './client'
import { keys } from './keys'
import { setSession } from './session'

/** How often in a row reading the session document has failed. */
const meFailures = new WeakMap<QueryClient, number>()

/**
 * The session document: who is signed in (authenticated false when nobody is), and the CSRF token. Once it has been
 * read, a failed re-read keeps it and is tried again with growing pauses.
 */
export function useMe() {
  const qc = useQueryClient()
  return useQuery({
    queryKey: ['me'],
    queryFn: async ({ client }) => {
      const me = await auth.me().catch((e: unknown) => {
        meFailures.set(client, (meFailures.get(client) ?? 0) + 1)
        throw e
      })
      meFailures.delete(client)
      setSession(me.csrf_token)
      // A held page keeps the session document it had: who was signed in decides what is on it.
      const before = client.getQueryData<Me>(['me'])
      if ((!me.authenticated || me.limited) && before?.authenticated && !before.limited && holdPage()) return before
      return me
    },
    retry: false,
    staleTime: 5 * 60_000,
    refetchInterval: ({ state }) => (state.status === 'error' && state.data ? RETRY_MS[Math.min((meFailures.get(qc) ?? 1) - 1, RETRY_MS.length - 1)] : false),
  })
}

export function useSystem() {
  return useQuery({ queryKey: keys.system, queryFn: async ({ signal }) => unwrap(await api.GET('/system', { signal })) })
}

/** A kind's resources, in order. */
/** A kind's resources; an empty kind fetches nothing. */
export function useResources(kind: string) {
  return useQuery({
    queryKey: keys.config(kind),
    enabled: kind !== '',
    queryFn: async ({ signal }) => unwrap(await api.GET('/config/{kind}', { params: { path: { kind } }, signal })).items,
  })
}

export function usePrompts() {
  return useQuery({ queryKey: keys.prompts, queryFn: async ({ signal }) => unwrap(await api.GET('/prompts', { signal })).items ?? [] })
}

export function usePrompt(id: string) {
  return useQuery({ queryKey: keys.prompt(id), queryFn: async ({ signal }) => unwrap(await api.GET('/prompts/{id}', { params: { path: { id } }, signal })) })
}

export function usePromptDiff(id: string, from: string | null, to: string | null) {
  return useQuery({
    queryKey: keys.promptDiff(id, from ?? '', to ?? ''),
    enabled: !!from && !!to,
    placeholderData: keepPreviousData,
    queryFn: async ({ signal }) => {
      const d = unwrap(await api.GET('/prompts/{id}/diff', { params: { path: { id }, query: { from: from!, to: to! } }, signal }))
      return { ...d, lines: d.lines ?? [] }
    },
  })
}

export function useSecrets() {
  return useQuery({ queryKey: keys.secrets, queryFn: async ({ signal }) => unwrap(await api.GET('/secrets', { signal })).items })
}

export interface ConversationFilters {
  operator?: string
  source?: string
  origin?: 'operator' | 'call' | 'brain' | 'event' | 'api'
  state?: 'open' | 'ended'
  problems?: boolean
  feedback?: boolean
  playground?: 'true' | 'false'
}

/** Conversations, newest first, a page at a time (`next_before`). */
export function useConversations(filters: ConversationFilters, limit = 50) {
  return useInfiniteQuery({
    queryKey: keys.conversations({ ...filters, limit }),
    initialPageParam: '',
    getNextPageParam: (last: { next_before?: string }) => last.next_before || undefined,
    queryFn: async ({ pageParam, signal }): Promise<Schemas['ListConversation']> =>
      unwrap(await api.GET('/conversations', { params: { query: { ...filters, limit, before: pageParam || undefined } }, signal })),
  })
}

export function useConversation(id: string) {
  return useQuery({
    queryKey: keys.conversation(id),
    queryFn: async ({ signal }) => unwrap(await api.GET('/conversations/{id}', { params: { path: { id } }, signal })),
  })
}

/** How often an open conversation's page looks for new items. */
export const LIVE_POLL_MS = 3_000

/**
 * Keeps an open conversation's page current: every LIVE_POLL_MS while the tab is visible it asks for the items after
 * the ones on screen (with an overlap) and folds them in.
 */
export function useLiveConversation(id: string, open: boolean) {
  const qc = useQueryClient()
  useEffect(() => {
    if (!open) return
    const key = keys.conversation(id)
    let busy = false
    let stopped = false
    const tick = async () => {
      const cur = qc.getQueryData<ConversationDetail>(key)
      if (busy || !cur || isHeld() || document.visibilityState === 'hidden') return
      busy = true
      try {
        const after = pollAfter(cur.items)
        const next = unwrap(await api.GET('/conversations/{id}', { params: { path: { id }, query: after ? { after } : {} } }))
        if (!stopped) qc.setQueryData<ConversationDetail>(key, (old) => (old ? mergeLive(old, next) : old))
      } catch {
        // The next tick tries again.
      } finally {
        busy = false
      }
    }
    const timer = setInterval(() => void tick(), LIVE_POLL_MS)
    return () => {
      stopped = true
      clearInterval(timer)
    }
  }, [id, open, qc])
}

export type FeedbackStateFilter = 'open' | 'acknowledged' | 'resolved' | 'wont_fix' | 'unresolved'

export interface FeedbackFilters {
  conversation?: string
  state?: FeedbackStateFilter
}

/** Feedback threads (comments with their replies), newest first, a page at a time. */
export function useFeedback(filters: FeedbackFilters, limit = 50, enabled = true) {
  return useInfiniteQuery({
    queryKey: keys.feedback({ ...filters, limit }),
    enabled,
    initialPageParam: '',
    getNextPageParam: (last: { next_before?: string }) => last.next_before || undefined,
    queryFn: async ({ pageParam, signal }): Promise<Schemas['ListThread']> =>
      unwrap(await api.GET('/feedback', { params: { query: { ...filters, limit, before: pageParam || undefined } }, signal })),
  })
}

/** The live assistants' brains, with what each knows of its operator's world; polled. */
export function useLiveBrains() {
  return useQuery({
    queryKey: ['brain', 'live'],
    refetchInterval: 10_000,
    queryFn: async ({ signal }) => unwrap(await api.GET('/brain/live', { signal })).items,
  })
}
