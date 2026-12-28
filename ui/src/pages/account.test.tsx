import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ADMIN_ME, mockApi, renderAt, SIGNED_OUT } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const me = { ...ADMIN_ME, providers: [{ id: 'corp', label: 'Corp' }, { id: 'home', label: 'Home' }] }

describe('account page: two-factor secrets', () => {
  it('keeps them on screen, and drops them from the cache after the page is left', async () => {
    let on = false
    mockApi({
      'GET /auth/me': () => ({ ...ADMIN_ME, two_factor_enabled: on }),
      'GET /auth/sessions': [],
      'GET /auth/identities': { identities: [] },
      'GET /feedback': { items: [] },
      'GET /prompts': { items: [] },
      'POST /auth/2fa/enroll': { secret: 'TOTP-SECRET', otpauth_uri: 'otpauth://totp/wisp:sam?secret=TOTP-SECRET' },
      'POST /auth/2fa/confirm': () => {
        on = true
        return { recovery_codes: ['first-code'], me: { ...ADMIN_ME, two_factor_enabled: true } }
      },
      'POST /auth/2fa/recovery-codes': { recovery_codes: ['second-code'] },
    })
    const router = renderAt('/account')
    const cache = router.options.context.queryClient.getMutationCache()
    fireEvent.click(await screen.findByRole('button', { name: 'Set up an authenticator app' }))
    fireEvent.change(await screen.findByLabelText(/^Code/), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Turn on' }))
    expect(await screen.findByText('first-code')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'New recovery codes' }))
    expect(await screen.findByText('second-code')).toBeInTheDocument()
    const kept = () => JSON.stringify(cache.getAll().map((m) => m.state.data))
    expect(kept()).toContain('second-code')

    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      await act(() => router.navigate({ to: '/prompts' }))
      await act(() => vi.advanceTimersByTimeAsync(2_000))
      expect(kept()).not.toMatch(/TOTP-SECRET|first-code|second-code/)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('account page: a session that ended', () => {
  it('goes to sign-in when a change is refused', async () => {
    let doc = ADMIN_ME
    mockApi({
      'GET /auth/me': () => doc,
      'GET /auth/sessions': [],
      'GET /auth/identities': { identities: [] },
      'GET /feedback': { items: [] },
      'POST /auth/2fa/enroll': () => {
        doc = SIGNED_OUT
        return Response.json({ status: 401, code: 'unauthenticated', detail: 'sign in required' }, { status: 401, headers: { 'Content-Type': 'application/problem+json' } })
      },
    })
    const router = renderAt('/account')
    fireEvent.click(await screen.findByRole('button', { name: 'Set up an authenticator app' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/sign-in'))
    expect(router.state.location.search).toEqual({ return_to: '/account' })
  })
})

describe('account page: single sign-on', () => {
  it('lists linked identities, unlinks one and starts a link at the provider', async () => {
    const assign = vi.fn()
    vi.stubGlobal('location', { ...window.location, assign })
    const calls = mockApi({
      'GET /auth/me': me,
      'GET /auth/sessions': [{ id: 's-1', current: true, method: 'oidc', provider: 'corp', provider_label: 'Corp SSO', created_at: new Date().toISOString(), last_seen_at: new Date().toISOString(), expires_at: new Date().toISOString() }],
      'GET /feedback': { items: [] },
      'GET /auth/identities': { identities: [{ id: 'id-1', issuer: 'https://corp.example', provider: 'corp', label: 'Corp', linked_at: new Date().toISOString() }] },
      'DELETE /auth/identities/id-1': () => new Response(null, { status: 204 }),
      'POST /auth/sso/home/link': { url: 'https://home.example/authorize?x=1' },
    })
    renderAt('/account')
    expect(await screen.findByText('https://corp.example')).toBeInTheDocument()
    expect(await screen.findByText(/via Corp SSO/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Unlink' }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Unlink' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path === '/auth/identities/id-1')).toBe(true))

    fireEvent.click(screen.getByRole('button', { name: 'Link Home' }))
    await waitFor(() => expect(assign).toHaveBeenCalledWith('https://home.example/authorize?x=1'))
    expect(calls.find((c) => c.method === 'POST')?.path).toBe('/auth/sso/home/link?next=%2Faccount%3Flinked%3D1')
  })

  it('says why a link failed', async () => {
    mockApi({ 'GET /auth/me': me, 'GET /auth/sessions': [], 'GET /feedback': { items: [] }, 'GET /auth/identities': { identities: [] } })
    renderAt('/account?sso_error=linked_elsewhere')
    expect(await screen.findByText(/already linked to another account/)).toBeInTheDocument()
  })
})
