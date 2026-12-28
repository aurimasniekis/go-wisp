import { Anchor, Button, Center, Loader, Stack, Text, Title } from '@mantine/core'
import { useQueryClient, type QueryClient } from '@tanstack/react-query'
import { createRootRouteWithContext, Link, Navigate, Outlet, useRouterState } from '@tanstack/react-router'
import { useEffect } from 'react'
import { useMe } from '@/api/queries'
import { isPublicPath, onSessionDoubt, safeReturnTo } from '@/api/session'
import { AppLayout } from '@/components/AppLayout'
import { ErrorAlert } from '@/components/ErrorAlert'

export const Route = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  component: Root,
  notFoundComponent: NotFound,
})

/**
 * Public pages (sign-in) render bare; every other page needs a session (GET /api/v1/auth/me) and sits in the shell.
 * Without one, or with the second factor still to enter, the browser goes to sign-in and comes back afterwards.
 */
function Root() {
  // A session that ended while a sign-in or account request ran: the new session document takes the page to sign-in.
  const qc = useQueryClient()
  useEffect(() => onSessionDoubt(() => void qc.invalidateQueries({ queryKey: ['me'] })), [qc])
  // The rendered location, not the next one: during a navigation the location is already the next page's while the
  // outlet still renders this one, which must not escape the gate on its way to sign-in.
  const path = useRouterState({ select: (s) => (s.resolvedLocation ?? s.location).pathname })
  return isPublicPath(path) ? <Outlet /> : <Gate />
}

function Gate() {
  const me = useMe()
  const href = useRouterState({ select: (s) => (s.resolvedLocation ?? s.location).href })
  if (me.isPending) {
    return (
      <Center mih="100vh">
        <Loader aria-label="Loading" />
      </Center>
    )
  }
  if (me.isError) {
    return (
      <Center mih="100vh" p="md">
        <Stack maw={420}>
          <ErrorAlert error={me.error} />
          <Button variant="default" onClick={() => void me.refetch()}>Try again</Button>
        </Stack>
      </Center>
    )
  }
  if (!me.data.authenticated || me.data.limited) return <Navigate to="/sign-in" search={{ return_to: safeReturnTo(href) }} replace />
  return (
    <AppLayout>
      <Outlet />
    </AppLayout>
  )
}

function NotFound() {
  return (
    <Center py="xl">
      <Stack gap="xs" align="center">
        <Title order={3}>Page not found</Title>
        <Text c="dimmed" size="sm">There is no page at this address.</Text>
        <Anchor component={Link} to="/" size="sm">Back to the overview</Anchor>
      </Stack>
    </Center>
  )
}
