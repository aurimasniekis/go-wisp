import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ADMIN_ME, mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const me = { ...ADMIN_ME, providers: [{ id: 'corp', label: 'Corp' }, { id: 'home', label: 'Home' }] }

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
