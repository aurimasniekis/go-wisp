import { MantineProvider } from '@mantine/core'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { render, screen } from '@testing-library/react'
import { beforeAll, describe, expect, it, vi } from 'vitest'
import { routeTree } from './routeTree.gen'
import { cssVariablesResolver, theme } from './theme/theme'

beforeAll(() => {
  // GET /auth/me fails, as it does until sign-in exists.
  vi.stubGlobal('fetch', vi.fn(async () => new Response(null, { status: 401 })))
})

function renderAt(path: string) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createRouter({ routeTree, context: { queryClient }, history: createMemoryHistory({ initialEntries: [path] }) })
  render(
    <MantineProvider theme={theme} cssVariablesResolver={cssVariablesResolver} defaultColorScheme="dark">
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </MantineProvider>,
  )
  return router
}

describe('app', () => {
  it('renders a hub page in the shell with its tabs', async () => {
    renderAt('/prompts')
    expect(await screen.findByRole('heading', { name: 'Prompts' })).toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Main navigation' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'MCP servers' })).toBeInTheDocument()
    expect(screen.getByLabelText('Live updates offline')).toBeInTheDocument()
  })

  it('renders sign-in without the shell', async () => {
    renderAt('/sign-in')
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeInTheDocument()
    expect(screen.queryByRole('navigation', { name: 'Main navigation' })).toBeNull()
  })

  it('opens a hub on its first tab', async () => {
    const router = renderAt('/access')
    await vi.waitFor(() => expect(router.state.location.pathname).toBe('/accounts'))
  })
})
