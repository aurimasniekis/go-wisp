import { Anchor, Center, Stack, Text, Title } from '@mantine/core'
import type { QueryClient } from '@tanstack/react-query'
import { createRootRouteWithContext, Link, Outlet, useRouterState } from '@tanstack/react-router'
import { lazy, Suspense } from 'react'
import { isPublicPath } from '@/api/session'
import { AppLayout } from '@/components/AppLayout'

const RouterDevtools = import.meta.env.DEV
  ? lazy(() => import('@tanstack/react-router-devtools').then((m) => ({ default: m.TanStackRouterDevtools })))
  : () => null

export const Route = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  component: Root,
  notFoundComponent: NotFound,
})

/**
 * Public pages (sign-in) render bare; every other page sits in the shell. The session gate (redirect to sign-in when
 * GET /api/v1/auth/me answers 401) arrives with the auth API.
 */
function Root() {
  const path = useRouterState({ select: (s) => s.location.pathname })
  return (
    <>
      {isPublicPath(path) ? (
        <Outlet />
      ) : (
        <AppLayout>
          <Outlet />
        </AppLayout>
      )}
      <Suspense fallback={null}>
        <RouterDevtools position="bottom-right" />
      </Suspense>
    </>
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
