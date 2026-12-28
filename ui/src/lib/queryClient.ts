import { MutationCache, onlineManager, QueryClient, type DefaultOptions } from '@tanstack/react-query'
import { watchOrphanedErrors } from './orphaned'
import { isHeld } from './unsaved'

export const OFFLINE = 'You are offline: this was not sent now'
export const SIGNED_OUT = 'You are signed out: this was not sent'

/**
 * The page's query client. An action goes out when it is confirmed or not at all: TanStack Query would otherwise pause
 * a mutation while offline and send it by itself later, when the person may no longer want it. Offline it fails at once;
 * with the server out of reach the request itself fails, and nothing sends it again.
 */
export function createQueryClient(queries: DefaultOptions['queries']): QueryClient {
  const client = new QueryClient({
    mutationCache: new MutationCache({
      onMutate: () => {
        if (isHeld()) throw new Error(SIGNED_OUT)
        if (!onlineManager.isOnline()) throw new Error(OFFLINE)
      },
    }),
    defaultOptions: { queries, mutations: { networkMode: 'always' } },
  })
  watchOrphanedErrors(client)
  return client
}
