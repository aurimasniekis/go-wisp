import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { hasUnsaved, holdPage, releasePage } from '@/lib/unsaved'
import { ADMIN_ME, FakeEventSource, mockApi, renderAt } from '@/test/render'

const NOTICE = 'Copy your text, then sign in again.'

describe('a held page', () => {
  afterEach(() => {
    releasePage()
    localStorage.clear()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  const openChat = () => localStorage.setItem('wisp.chat', JSON.stringify({ open: true, w: 380, h: 560, source: 'web_chat' }))
  const operators = { items: [{ id: 'ann', revision: 1, position: 0, doc: {}, updated_at: '2026-01-01T00:00:00Z' }] }

  // Text in the chat, and the session ends.
  async function hold() {
    fireEvent.change(await screen.findByRole('textbox', { name: 'Message' }), { target: { value: 'a long message' } })
    act(() => void holdPage())
    expect(screen.getByText(NOTICE)).toBeInTheDocument()
  }

  // A settings page with a JSON field that is not set.
  async function jsonField() {
    mockApi({
      'GET /feedback': { items: [] },
      'GET /config/operator': operators,
      'GET /config/settings': { items: [{ kind: 'settings', id: 'voice', position: 0, revision: 1, created_at: '', updated_at: '', doc: { stt: { provider: 'deepgram' } } }] },
    })
    renderAt('/settings?doc=voice')
    fireEvent.click(await screen.findByRole('tab', { name: /^Stt|^Speech to text/i }))
    return screen.findByRole('textbox', { name: 'Fallback' })
  }

  it('is what half-typed JSON in a form field makes of it', async () => {
    const field = await jsonField()
    fireEvent.change(field, { target: { value: '{"provider":' } })
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
    act(() => void holdPage())
    expect(screen.getByText(NOTICE)).toBeInTheDocument()
    expect(field).toHaveValue('{"provider":')
  })

  it('is not what half-typed JSON that was erased again makes of it', async () => {
    const field = await jsonField()
    fireEvent.change(field, { target: { value: '{"provider":' } })
    expect(hasUnsaved()).toBe(true)
    fireEvent.change(field, { target: { value: '' } })
    expect(hasUnsaved()).toBe(false)
  })

  it('opens the chat without taking the focus from a field somebody is typing in', async () => {
    openChat()
    const field = await jsonField()
    fireEvent.change(await screen.findByRole('textbox', { name: 'Message' }), { target: { value: 'a long message' } })
    fireEvent.click(screen.getByRole('button', { name: 'Minimize the chat' }))
    act(() => field.focus())
    act(() => void holdPage())
    expect(screen.getByRole('textbox', { name: 'Message' })).toHaveValue('a long message')
    expect(field).toHaveFocus()
  })

  it('leaves the chat closed once it was closed again', async () => {
    openChat()
    mockApi({ 'GET /feedback': { items: [] }, 'GET /config/operator': operators, 'GET /auth/tokens': [] })
    const router = renderAt('/feedback')
    fireEvent.change(await screen.findByRole('textbox', { name: 'Message' }), { target: { value: 'a long message' } })
    fireEvent.click(screen.getByRole('button', { name: 'Minimize the chat' }))
    act(() => void holdPage())
    fireEvent.click(screen.getByRole('button', { name: 'Minimize the chat' }))
    await act(() => router.navigate({ to: '/tokens' }))
    expect(await screen.findByRole('button', { name: 'New token' })).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: 'Message' })).not.toBeInTheDocument()
  })

  it('no longer shows a new API token', async () => {
    openChat()
    mockApi({
      'GET /feedback': { items: [] },
      'GET /config/operator': operators,
      'GET /auth/tokens': [],
      'POST /auth/tokens': { id: 'tok_1', name: 'script', hint: 'abc', permissions: [], created_at: '2026-01-01T00:00:00Z', expires_at: null, last_used_at: null, token: 'THE-TOKEN' },
    })
    renderAt('/tokens')
    fireEvent.click(await screen.findByRole('button', { name: 'New token' }))
    fireEvent.change(await screen.findByRole('textbox', { name: /^Name/ }), { target: { value: 'script' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create token' }))
    expect(await screen.findByText('THE-TOKEN')).toBeInTheDocument()
    await hold()
    expect(screen.queryByText('THE-TOKEN')).not.toBeInTheDocument()
  })

  it('is not what a stream that reconnects makes of it: a new API token stays', async () => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.useFakeTimers({ shouldAdvanceTime: true })
    mockApi({
      'GET /feedback': { items: [] },
      'GET /auth/tokens': [],
      'POST /auth/tokens': { id: 'tok_1', name: 'script', hint: 'abc', permissions: [], created_at: '2026-01-01T00:00:00Z', expires_at: null, last_used_at: null, token: 'THE-TOKEN' },
    })
    renderAt('/tokens')
    fireEvent.click(await screen.findByRole('button', { name: 'New token' }))
    fireEvent.change(await screen.findByRole('textbox', { name: /^Name/ }), { target: { value: 'script' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create token' }))
    expect(await screen.findByText('THE-TOKEN')).toBeInTheDocument()
    const streams = () => FakeEventSource.instances.filter((e) => e.url.includes('/watch'))
    await waitFor(() => expect(streams()).toHaveLength(1))
    await act(async () => {
      streams()[0].readyState = FakeEventSource.CLOSED
      streams()[0].onerror?.()
    })
    await act(() => vi.advanceTimersByTimeAsync(2_000))
    await waitFor(() => expect(streams()).toHaveLength(2))
    act(() => streams()[1].open())
    expect(screen.getByText('THE-TOKEN')).toBeInTheDocument()
  })

  it('no longer shows an authenticator key or recovery codes', async () => {
    openChat()
    let me = ADMIN_ME
    mockApi({
      'GET /feedback': { items: [] },
      'GET /config/operator': operators,
      'GET /auth/me': () => me,
      'GET /auth/sessions': [],
      'GET /auth/identities': { identities: [] },
      'POST /auth/2fa/enroll': { secret: 'TOTP-SECRET', otpauth_uri: 'otpauth://totp/wisp:sam?secret=TOTP-SECRET' },
      'POST /auth/2fa/recovery-codes': { recovery_codes: ['a-recovery-code'] },
    })
    renderAt('/account')
    fireEvent.click(await screen.findByRole('button', { name: 'Set up an authenticator app' }))
    expect(await screen.findByText('TOTP-SECRET')).toBeInTheDocument()
    await hold()
    expect(screen.queryByText('TOTP-SECRET')).not.toBeInTheDocument()
    expect(screen.queryByRole('img', { name: 'QR code for the authenticator app' })).not.toBeInTheDocument()

    releasePage()
    me = { ...ADMIN_ME, two_factor_enabled: true }
    document.body.innerHTML = ''
    renderAt('/account')
    fireEvent.click(await screen.findByRole('button', { name: 'New recovery codes' }))
    expect(await screen.findByText('a-recovery-code')).toBeInTheDocument()
    await hold()
    expect(screen.queryByText('a-recovery-code')).not.toBeInTheDocument()
  })
})
