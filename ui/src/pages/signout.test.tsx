import { notifications } from '@mantine/notifications'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ADMIN_ME, mockApi, renderAt } from '@/test/render'

afterEach(() => vi.restoreAllMocks())

const problem = (status: number, code: string) => Response.json({ status, code }, { status, headers: { 'Content-Type': 'application/problem+json' } })

describe('signing out', () => {
  async function signOut(answer: () => Response) {
    const calls = mockApi({ 'GET /feedback': { items: [] }, 'POST /auth/logout': answer })
    const shown = vi.spyOn(notifications, 'show')
    const router = renderAt('/feedback')
    fireEvent.click(await screen.findByRole('button', { name: 'Sam, account menu' }))
    fireEvent.click(await screen.findByText('Sign out'))
    await waitFor(() => expect(calls.some((c) => c.path === '/auth/logout')).toBe(true))
    await act(async () => {})
    return { shown, cached: () => router.options.context.queryClient.getQueryData(['me']) }
  }

  it.each([
    ['the server failed', () => problem(500, 'internal_error')],
    ['it took too long', () => problem(504, 'deadline_exceeded')],
    ['the connection was lost', () => { throw new TypeError('Failed to fetch') }],
  ])('says when it failed, and stays signed in: %s', async (_, answer) => {
    const { shown, cached } = await signOut(answer)
    await waitFor(() => expect(shown).toHaveBeenCalledWith(expect.objectContaining({ message: 'Signing out failed. Try again.' })))
    expect(cached()).toEqual(ADMIN_ME)
    expect(screen.getByRole('button', { name: 'Sam, account menu' })).toBeInTheDocument()
  })

  it.each([
    ['done', () => new Response(null, { status: 204 })],
    ['a session that has ended', () => problem(401, 'unauthenticated')],
  ])('leaves the page after %s', async (_, answer) => {
    const { shown, cached } = await signOut(answer)
    await waitFor(() => expect(cached()).toBeUndefined())
    expect(shown).not.toHaveBeenCalled()
  })
})

describe('starting a sign-in over', () => {
  it('says when the half-finished sign-in could not be ended', async () => {
    mockApi({ 'GET /auth/me': { ...ADMIN_ME, limited: true, mfa_required: true }, 'POST /auth/logout': () => problem(500, 'internal') })
    renderAt('/sign-in')
    fireEvent.click(await screen.findByRole('button', { name: 'Start over' }))
    expect(await screen.findByText('Signing out failed. Try again.')).toBeInTheDocument()
  })
})
