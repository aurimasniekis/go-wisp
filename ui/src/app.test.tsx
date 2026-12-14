import { screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt, SIGNED_OUT } from './test/render'

beforeEach(() => {
  mockApi({ 'GET /prompts': { items: [] } })
})

describe('app', () => {
  it('renders a hub page in the shell with its tabs', async () => {
    renderAt('/prompts')
    expect(await screen.findByRole('heading', { name: 'Prompts' })).toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Main navigation' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'MCP servers' })).toBeInTheDocument()
    // jsdom has no EventSource: the change feed stays offline.
    expect(screen.getByLabelText('Live updates offline')).toBeInTheDocument()
  })

  it('renders sign-in without the shell', async () => {
    mockApi({ 'GET /auth/me': SIGNED_OUT })
    renderAt('/sign-in')
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeInTheDocument()
    expect(screen.queryByRole('navigation', { name: 'Main navigation' })).toBeNull()
  })

  it('opens a hub on its first tab', async () => {
    const router = renderAt('/access')
    await vi.waitFor(() => expect(router.state.location.pathname).toBe('/accounts'))
  })
})
