import { fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ADMIN_ME, mockApi, renderAt, SIGNED_OUT } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const problem = (status: number, code: string) =>
  Response.json({ status, title: 'Unauthorized', code, detail: code }, { status, headers: { 'Content-Type': 'application/problem+json' } })

describe('sign-in', () => {
  it('sends a signed-out visitor to sign-in, and back afterwards', async () => {
    let me = SIGNED_OUT
    const calls = mockApi({
      'GET /auth/me': () => me,
      'POST /auth/login': () => (me = ADMIN_ME),
      'GET /prompts': { items: [] },
      'GET /feedback': { items: [] },
    })
    const router = renderAt('/prompts')
    await vi.waitFor(() => expect(router.state.location.pathname).toBe('/sign-in'))
    expect(router.state.location.search).toEqual({ return_to: '/prompts' })
    // Nothing but the session document is asked for before sign-in.
    expect(calls.map((c) => `${c.method} ${c.path}`).filter((c) => c !== 'GET /auth/me')).toEqual([])
    fireEvent.change(await screen.findByLabelText(/User name/), { target: { value: 'sam' } })
    fireEvent.change(screen.getByLabelText(/Password/), { target: { value: 'a long password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))
    await vi.waitFor(() => expect(router.state.location.pathname).toBe('/prompts'))
    const login = calls.find((c) => c.path === '/auth/login')!
    expect(login.body).toEqual({ username: 'sam', password: 'a long password' })
    expect(login.headers.get('X-CSRF-Token')).toBe('csrf-0')
    expect(await screen.findByRole('heading', { name: 'Prompts' })).toBeInTheDocument()
  })

  it('asks for the second factor, and says when a code is wrong', async () => {
    let me = SIGNED_OUT
    const calls = mockApi({
      'GET /auth/me': () => me,
      'POST /auth/login': () => (me = { ...ADMIN_ME, limited: true, mfa_required: true, two_factor_enabled: true }),
      'POST /auth/login/2fa': (c) => ((c.body as { code?: string }).code === '123456' ? (me = { ...ADMIN_ME, two_factor_enabled: true }) : problem(401, 'invalid_code')),
      'GET /feedback': { items: [] },
      'GET /system': { version: 'dev', schema_version: 1, secrets: true, actor: 'sam', kinds: [] },
    })
    const router = renderAt('/sign-in')
    fireEvent.change(await screen.findByLabelText(/User name/), { target: { value: 'sam' } })
    fireEvent.change(screen.getByLabelText(/Password/), { target: { value: 'a long password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))
    const code = await screen.findByLabelText(/Code/)
    fireEvent.change(code, { target: { value: '000000' } })
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('That code is wrong')
    fireEvent.change(code, { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }))
    await vi.waitFor(() => expect(router.state.location.pathname).toBe('/'))
    expect(calls.filter((c) => c.path === '/auth/login/2fa')).toHaveLength(2)
  })

  it('goes back to the password when the sign-in ended before the code', async () => {
    let me = { ...ADMIN_ME, limited: true, mfa_required: true, two_factor_enabled: true }
    const calls = mockApi({
      'GET /auth/me': () => me,
      'POST /auth/login/2fa': () => {
        me = SIGNED_OUT
        return problem(401, 'unauthenticated')
      },
    })
    const router = renderAt('/sign-in')
    fireEvent.change(await screen.findByLabelText(/Code/), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }))
    expect(await screen.findByLabelText(/User name/)).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('Sign in again')
    expect(router.state.location.pathname).toBe('/sign-in')
    expect(calls.filter((c) => c.path === '/auth/me')).toHaveLength(2)
  })

  it.each(['failed', 'not_allowed'])('stays on the page after sso_error=%s', async (flag) => {
    const calls = mockApi({ 'GET /auth/me': { ...SIGNED_OUT, providers: [{ id: 'corp', label: 'Corp SSO' }] } })
    const router = renderAt(`/sign-in?sso_error=${flag}`)
    expect(await screen.findByRole('alert')).not.toBeEmptyDOMElement()
    expect(router.state.location.pathname).toBe('/sign-in')
    expect(calls.map((c) => c.path)).toEqual(['/auth/me'])
  })

  it('says why single sign-on failed, and offers the providers', async () => {
    mockApi({ 'GET /auth/me': { ...SIGNED_OUT, providers: [{ id: 'corp', label: 'Corp SSO' }] } })
    renderAt('/sign-in?sso_error=not_allowed&return_to=%2Fsecrets')
    expect(await screen.findByRole('alert')).toHaveTextContent('no account here')
    expect(screen.getByRole('link', { name: 'Sign in with Corp SSO' })).toHaveAttribute('href', '/api/v1/auth/sso/corp/start?next=%2Fsecrets')
  })
})

describe('step-up', () => {
  it('asks for the password again and retries the action', async () => {
    let fresh = false
    const calls = mockApi({
      'GET /accounts': { items: [] },
      'GET /feedback': { items: [] },
      'POST /accounts': () => (fresh ? { id: 'acc_2', username: 'kim' } : problem(401, 'reauth_required')),
      'POST /auth/reauth': () => {
        fresh = true
        return { ...ADMIN_ME, csrf_token: 'csrf-2' }
      },
    })
    renderAt('/accounts')
    fireEvent.click(await screen.findByRole('button', { name: 'New account' }))
    fireEvent.change(await screen.findByLabelText(/User name/), { target: { value: 'kim' } })
    fireEvent.change(screen.getByLabelText(/^Password/), { target: { value: 'another long password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add account' }))
    const dialog = await screen.findByRole('dialog', { name: "Confirm it's you" })
    fireEvent.change(dialog.querySelector('input[type=password]')!, { target: { value: 'a long password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    await vi.waitFor(() => expect(calls.filter((c) => c.method === 'POST' && c.path === '/accounts')).toHaveLength(2))
    expect(calls.find((c) => c.path === '/auth/reauth')!.body).toEqual({ password: 'a long password' })
    // The retry carries the CSRF token the reauthentication returned.
    expect(calls.filter((c) => c.path === '/accounts' && c.method === 'POST')[1].headers.get('X-CSRF-Token')).toBe('csrf-2')
  })

  it('opens above the dialog that asked for it', async () => {
    mockApi({
      'GET /accounts': { items: [] },
      'GET /feedback': { items: [] },
      'POST /accounts': () => problem(401, 'reauth_required'),
    })
    renderAt('/accounts')
    fireEvent.click(await screen.findByRole('button', { name: 'New account' }))
    fireEvent.change(await screen.findByLabelText(/User name/), { target: { value: 'kim' } })
    fireEvent.change(screen.getByLabelText(/^Password/), { target: { value: 'another long password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add account' }))
    const stepUp = await screen.findByRole('dialog', { name: "Confirm it's you" })
    // Both dialogs are portals on the body: the one that opened last must be the upper layer, or the password field sits under the form.
    expect(layerOf(stepUp)).toBeGreaterThan(layerOf(screen.getByRole('dialog', { name: 'New account' })))
  })
})

/** Opens New account, fills it in and submits, so that the step-up opens over it. */
async function stepUpOverNewAccount() {
  renderAt('/accounts')
  fireEvent.click(await screen.findByRole('button', { name: 'New account' }))
  fireEvent.change(await screen.findByLabelText(/User name/), { target: { value: 'kim' } })
  fireEvent.change(screen.getByLabelText(/^Password/), { target: { value: 'another long password' } })
  fireEvent.click(screen.getByRole('button', { name: 'Add account' }))
  return screen.findByRole('dialog', { name: "Confirm it's you" })
}

describe('Escape in the step-up', () => {
  it('closes the step-up only: the dialog that asked stays filled in', async () => {
    const calls = mockApi({
      'GET /accounts': { items: [] },
      'GET /feedback': { items: [] },
      'POST /accounts': () => problem(401, 'reauth_required'),
    })
    const stepUp = await stepUpOverNewAccount()
    fireEvent.keyDown(stepUp.querySelector('input[type=password]')!, { key: 'Escape' })
    await vi.waitFor(() => expect(screen.queryByRole('dialog', { name: "Confirm it's you" })).toBeNull())
    expect(screen.getByRole('dialog', { name: 'New account' })).toBeInTheDocument()
    expect(screen.getByLabelText(/User name/)).toHaveValue('kim')
    expect(calls.filter((c) => c.method === 'POST' && c.path === '/accounts')).toHaveLength(1)
  })
})

/** The stacking layer Mantine gives the root of the dialog or drawer around el: its inline z-index custom property. */
function layerOf(el: HTMLElement): number {
  for (let n: HTMLElement | null = el; n; n = n.parentElement) {
    for (let i = 0; i < n.style.length; i++) {
      const name = n.style.item(i)
      if (name.includes('z-index')) return Number(n.style.getPropertyValue(name))
    }
  }
  return NaN
}

describe('tokens', () => {
  it('shows a new token once, scoped to the chosen areas', async () => {
    const calls = mockApi({
      'GET /auth/tokens': [],
      'GET /feedback': { items: [] },
      'POST /auth/tokens': (c) => Response.json({ ...(c.body as object), id: 't1', hint: 'wisp_at_ab', created_at: '', expires_at: null, last_used_at: null, token: 'wisp_at_secret' }, { status: 201 }),
    })
    renderAt('/tokens')
    fireEvent.click(await screen.findByRole('button', { name: 'New token' }))
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: 'ci' } })
    fireEvent.click(screen.getByLabelText('Chosen areas'))
    fireEvent.click(await screen.findByLabelText('Prompts: write'))
    fireEvent.click(screen.getByRole('button', { name: 'Create token' }))
    expect(await screen.findByText('wisp_at_secret')).toBeInTheDocument()
    expect(calls.find((c) => c.method === 'POST')!.body).toEqual({
      name: 'ci', expires_in: 30 * 86400,
      permissions: [{ object: 'prompts', action: 'read' }, { object: 'prompts', action: 'write' }],
    })
  })
})
