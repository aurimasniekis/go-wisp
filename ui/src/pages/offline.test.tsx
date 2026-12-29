import { notifications } from '@mantine/notifications'
import { onlineManager } from '@tanstack/react-query'
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ADMIN_ME, FakeEventSource, mockApi, renderAt, type Call } from '@/test/render'

// Nothing goes out later without the person: an action confirmed offline fails at once, the form keeps what it holds,
// and coming back online sends nothing.

const scrollIntoView = Element.prototype.scrollIntoView
const OFFLINE = /You are offline: this was not sent now/

beforeEach(() => {
  Element.prototype.scrollIntoView = () => {} // jsdom has none, and the operator list scrolls
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
  localStorage.clear()
})

afterEach(() => {
  onlineManager.setOnline(true)
  notifications.clean()
  Element.prototype.scrollIntoView = scrollIntoView
  vi.unstubAllGlobals()
})

const goOffline = () => act(() => onlineManager.setOnline(false))
const goOnline = () => act(async () => onlineManager.setOnline(true))
const sent = (calls: Call[]) => calls.filter((c) => c.method !== 'GET').map((c) => [c.method, c.path, c.body])
const click = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }))
const type = (label: string | RegExp, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })

const account = { id: 'acc_2', username: 'kim', display_name: '', role: 'operator', operators: ['alice'], has_password: true, identities: 0, two_factor: false, created_at: '2026-01-01T10:00:00Z' }

describe('an account', () => {
  async function start() {
    const calls = mockApi({
      'GET /accounts': { items: [account] },
      'GET /accounts/acc_2': account,
      'GET /accounts/acc_2/identities': { items: [] },
      'GET /config/operator': { items: [] },
      'GET /feedback': { items: [] },
      'POST /accounts/acc_2/password': {},
      'PUT /accounts/acc_2/access': account,
      'DELETE /accounts/acc_2': {},
    })
    renderAt('/accounts')
    const open = async () => {
      fireEvent.click(await screen.findByText('kim', { selector: '.mono' }))
      await screen.findByRole('button', { name: 'Save access' })
    }
    await open()
    return { calls, open }
  }

  it('keeps the typed password, sends nothing later and sends it when asked again', async () => {
    const { calls } = await start()
    type('New password', 'the-confirmed-one')
    goOffline()
    click('Set')
    expect(await screen.findByText(OFFLINE)).toBeInTheDocument()
    expect(screen.getByLabelText('New password')).toBeEnabled()
    expect(screen.getByLabelText('New password')).toHaveValue('the-confirmed-one')
    await goOnline()
    expect(sent(calls)).toEqual([])
    click('Set')
    await waitFor(() => expect(sent(calls)).toEqual([['POST', '/accounts/acc_2/password', { password: 'the-confirmed-one' }]]))
  })

  it('grants no role after the drawer was closed', async () => {
    const { calls, open } = await start()
    fireEvent.click(screen.getByRole('radio', { name: 'Admin' }))
    goOffline()
    click('Save access')
    expect(await screen.findByText(OFFLINE)).toBeInTheDocument()
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await goOnline()
    await open()
    expect(screen.getByRole('radio', { name: 'Operator' })).toBeChecked()
    expect(sent(calls)).toEqual([])
  })

  it('is not deleted later', async () => {
    const { calls } = await start()
    click('Delete account')
    const dialog = await screen.findByRole('dialog', { name: 'Delete kim?' })
    goOffline()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    expect(await screen.findByText(OFFLINE)).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Delete kim?' })).toBeNull())
    await goOnline()
    expect(sent(calls)).toEqual([])
  })
})

it('creates no token and no recovery codes later', async () => {
  const calls = mockApi({
    'GET /auth/me': { authenticated: true, user: { id: 'acc_1', username: 'sam', name: 'Sam' }, roles: ['admin'], permissions: [{ object: '*', action: '*' }], two_factor_enabled: true, has_password: true, limited: false, mfa_required: false, csrf_token: 'c', providers: [] },
    'GET /auth/tokens': [],
    'GET /auth/sessions': [],
    'GET /auth/identities': { identities: [] },
    'GET /feedback': { items: [] },
    'POST /auth/tokens': {},
    'POST /auth/2fa/recovery-codes': {},
  })
  const router = renderAt('/account')
  const recovery = await screen.findByRole('button', { name: 'New recovery codes' })
  goOffline()
  fireEvent.click(recovery)
  expect(await screen.findByText(OFFLINE)).toBeInTheDocument()
  await goOnline()
  await act(() => router.navigate({ to: '/tokens' }))
  fireEvent.click(await screen.findByRole('button', { name: 'New token' }))
  type(/^Name/, 'ci')
  goOffline()
  click('Create token')
  expect(await screen.findByText(OFFLINE)).toBeInTheDocument()
  expect(screen.getByLabelText(/^Name/)).toHaveValue('ci')
  await goOnline()
  expect(sent(calls)).toEqual([])
})

it('says why a feedback state did not change', async () => {
  const comment = {
    id: 'f1', conversation: 'C1', author: 'sam', created_at: '2026-01-01T10:00:00Z', labels: [], body: 'too long', state: 'open', revision: 1, replies: [],
  }
  const calls = mockApi({ 'GET /feedback': { items: [comment] }, 'PATCH /feedback/f1': comment })
  renderAt('/feedback')
  const state = await screen.findByRole('button', { name: /Change state/ })
  goOffline()
  fireEvent.click(state)
  fireEvent.click(await screen.findByRole('menuitem', { name: 'Acknowledge', hidden: true }))
  expect(await screen.findByText(OFFLINE)).toBeInTheDocument()
  expect(state).not.toHaveAttribute('data-loading')
  await goOnline()
  expect(sent(calls)).toEqual([])
})

describe('a re-read of the session that fails', () => {
  afterEach(() => vi.useRealTimers())

  const failure = (status: number) => () => Response.json({ status, title: 'Server trouble' }, { status, headers: { 'Content-Type': 'application/problem+json' } })
  const HINT = 'Checking your session failed; trying again'

  it.each([
    ['the connection is lost', () => Promise.reject(new TypeError('Failed to fetch'))],
    ['the server fails', failure(500)],
    ['a proxy has no server', () => new Response('Bad Gateway', { status: 502 })],
  ])('leaves the page and its text, and is tried again: %s', async (_, broken) => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    localStorage.setItem('wisp.chat', JSON.stringify({ open: true, w: 380, h: 560, source: 'web_chat' }))
    let down = false
    let asked = 0
    mockApi({
      'GET /feedback': { items: [] },
      'GET /config/operator': { items: [{ id: 'ann', revision: 1, position: 0, doc: {}, updated_at: '2026-01-01T00:00:00Z' }] },
      'GET /auth/me': () => {
        asked++
        return down ? broken() : ADMIN_ME
      },
    })
    const router = renderAt('/feedback')
    const box = await screen.findByRole('textbox', { name: 'Message' })
    fireEvent.change(box, { target: { value: 'a long message' } })

    down = true
    await act(async () => void router.options.context.queryClient.refetchQueries({ queryKey: ['me'] }))
    expect(await screen.findByText(HINT)).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Message' })).toBe(box)
    expect(box).toHaveValue('a long message')

    // With growing pauses: 2 s, 5 s, 15 s, then every 30 s.
    const before = asked
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(asked - before).toBeGreaterThanOrEqual(3)
    expect(asked - before).toBeLessThanOrEqual(5)

    down = false
    await act(() => vi.advanceTimersByTimeAsync(30_000))
    await waitFor(() => expect(screen.queryByText(HINT)).not.toBeInTheDocument())
    expect(box).toHaveValue('a long message')
    const after = asked
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(asked).toBe(after)
  })

  it('shows the error instead of a page only when the first read fails', async () => {
    mockApi({ 'GET /auth/me': failure(500) })
    renderAt('/feedback')
    expect(await screen.findByRole('button', { name: 'Try again' })).toBeInTheDocument()
  })
})

it('does not try again by itself when the server cannot be reached', async () => {
  const calls = mockApi({
    'GET /accounts': { items: [] },
    'GET /feedback': { items: [] },
    'POST /accounts': () => Promise.reject(new TypeError('Failed to fetch')),
  })
  renderAt('/accounts')
  fireEvent.click(await screen.findByRole('button', { name: 'New account' }))
  type(/^User name/, 'kim')
  type(/^Password/, 'another long password')
  click('Add account')
  expect(await screen.findByText(/Failed to fetch/)).toBeInTheDocument()
  expect(screen.getByLabelText(/^User name/)).toHaveValue('kim')
  expect(screen.getByLabelText(/^User name/)).toBeEnabled()
  // Offline and online again, as a flaky network would have it.
  goOffline()
  await goOnline()
  expect(sent(calls)).toHaveLength(1)
})
