import { useQuery } from '@tanstack/react-query'
import { getJSON, type Me } from './client'
import { setSession } from './session'

/** The signed-in account. Until sign-in exists the request fails and the shell shows no account. */
export function useMe() {
  return useQuery({
    queryKey: ['me'],
    queryFn: async ({ signal }) => {
      const me = await getJSON<Me>('/auth/me', signal)
      setSession(me.csrf_token)
      return me
    },
    retry: false,
    staleTime: 5 * 60_000,
  })
}
