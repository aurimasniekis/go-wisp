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

describe('signing out with a token another tab replaced', () => {
  it.each([
    ['succeeds with the new one', 1, false],
    ['says so when that fails too', 9, true],
  ])('%s', async (_, refusals, fails) => {
    let token = 'csrf-1'
    let left = refusals
    const calls = mockApi({
      'GET /feedback': { items: [] },
      'GET /auth/me': () => ({ ...ADMIN_ME, csrf_token: token }),
      'POST /auth/logout': () => (left-- > 0 ? problem(403, 'csrf_failed') : new Response(null, { status: 204 })),
    })
    const shown = vi.spyOn(notifications, 'show')
    const router = renderAt('/feedback')
    fireEvent.click(await screen.findByRole('button', { name: 'Sam, account menu' }))
    token = 'csrf-2'
    fireEvent.click(await screen.findByText('Sign out'))
    const logouts = () => calls.filter((c) => c.path === '/auth/logout')
    await waitFor(() => expect(logouts()).toHaveLength(2))
    await act(async () => {})
    expect(logouts().map((c) => c.headers.get('X-CSRF-Token'))).toEqual(['csrf-1', 'csrf-2'])
    if (fails) await waitFor(() => expect(shown).toHaveBeenCalledWith(expect.objectContaining({ message: 'Signing out failed. Try again.' })))
    else {
      await waitFor(() => expect(router.options.context.queryClient.getQueryData(['me'])).toBeUndefined())
      expect(shown).not.toHaveBeenCalled()
    }
  })
})

describe('signing out after somebody else signed in in another tab', () => {
  it('leaves their session alone, and the page', async () => {
    let me = ADMIN_ME
    const calls = mockApi({ 'GET /feedback': { items: [] }, 'GET /auth/me': () => me, 'POST /auth/logout': () => problem(403, 'csrf_failed') })
    const shown = vi.spyOn(notifications, 'show')
    const router = renderAt('/feedback')
    fireEvent.click(await screen.findByRole('button', { name: 'Sam, account menu' }))
    me = { ...ADMIN_ME, user: { id: 'acc_2', username: 'bob', name: 'Bob' }, csrf_token: 'csrf-bob' }
    fireEvent.click(await screen.findByText('Sign out'))
    await waitFor(() => expect(router.options.context.queryClient.getQueryData(['me'])).toBeUndefined())
    expect(calls.filter((c) => c.path === '/auth/logout')).toHaveLength(1)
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
