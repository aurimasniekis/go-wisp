import { MantineProvider } from '@mantine/core'
import { notifications } from '@mantine/notifications'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { StepUpModal } from '@/components/StepUpModal'
import { createQueryClient } from '@/lib/queryClient'
import { withStepUp } from '@/lib/stepUp'
import { ADMIN_ME, FakeEventSource, held, mockApi, renderAt, type Call } from '@/test/render'

// While a request is under way the page can turn to something else: what comes of it must not disturb that, and what
// would be lost with the page is said.

const scrollIntoView = Element.prototype.scrollIntoView

beforeEach(() => {
  Element.prototype.scrollIntoView = () => {}
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
  localStorage.clear()
})

afterEach(() => {
  Element.prototype.scrollIntoView = scrollIntoView
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const resource = (kind: string, id: string) => ({ kind, id, doc: { id }, position: 0, revision: 1, created_at: '', updated_at: '' })
const operators = { items: [resource('operator', 'alice'), resource('operator', 'bob')] }
const sent = (calls: Call[]) => calls.filter((c) => c.method !== 'GET').map((c) => [c.method, c.path, c.body])
const click = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }))
const type = (label: string | RegExp, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })
const problem = (status: number, code: string, detail = code) =>
  Response.json({ status, title: 'Refused', code, detail }, { status, headers: { 'Content-Type': 'application/problem+json' } })
const me = { ...ADMIN_ME, two_factor_enabled: true }

async function pickOperator(id: string) {
  fireEvent.click(screen.getByRole('combobox', { name: 'Operator' }))
  // jsdom has no geometry, so the dropdown counts as hidden and its options have no accessible name.
  fireEvent.click(await waitFor(() => {
    const option = screen.getAllByRole('option', { hidden: true }).find((o) => o.textContent === id)
    expect(option).toBeDefined()
    return option!
  }))
  await waitFor(() => expect(screen.getByRole('combobox', { name: 'Operator' })).toHaveValue(id))
}

const account = { id: 'acc_2', username: 'kim', display_name: '', role: 'operator', operators: ['alice'], has_password: true, identities: 0, two_factor: false, created_at: '2026-01-01T10:00:00Z' }
const accountPage = {
  'GET /accounts': { items: [account] },
  'GET /accounts/acc_2': account,
  'GET /accounts/acc_2/identities': { items: [] },
  'GET /config/operator': operators,
  'GET /feedback': { items: [] },
}
async function openAccount() {
  const router = renderAt('/accounts')
  fireEvent.click(await screen.findByText('kim', { selector: '.mono' }))
  await screen.findByRole('button', { name: 'Save access' })
  return router
}

it('leaves the note of another operator alone when a save succeeds late', async () => {
  const view = (operator: string) => ({ operator, enabled: true, revision: 'r1', dreaming: false, notes: [], problems: [] })
  const save = held()
  const calls = mockApi({
    'GET /config/operator': operators,
    'GET /memory/alice': view('alice'),
    'GET /memory/bob': view('bob'),
    'GET /feedback': { items: [] },
    'POST /memory/alice/note': save.answer,
  })
  const router = renderAt('/memory?operator=alice')
  fireEvent.click(await screen.findByRole('button', { name: /New note/ }))
  type('Path', 'people/ona.md')
  type(/^Note$/, 'for alice')
  click('Save')
  await waitFor(() => expect(sent(calls)).toHaveLength(1))
  await pickOperator('bob')
  fireEvent.click(await screen.findByRole('button', { name: /New note/ }))
  type(/^Note$/, 'for bob, not saved yet')
  await save.give()
  await act(() => new Promise((resolve) => setTimeout(resolve, 50)))
  expect(screen.getByLabelText(/^Note$/)).toHaveValue('for bob, not saved yet')
  expect(router.state.location.search).toEqual({ operator: 'bob' })
})

it('closes the note editor without waiting for the list to reload', async () => {
  const view = { operator: 'alice', enabled: true, revision: 'r1', dreaming: false, notes: [], problems: [] }
  let reads = 0
  mockApi({
    'GET /config/operator': operators,
    'GET /memory/alice': () => (reads++ ? new Promise(() => {}) : view),
    'GET /feedback': { items: [] },
    'POST /memory/alice/note': {},
  })
  renderAt('/memory?operator=alice')
  fireEvent.click(await screen.findByRole('button', { name: /New note/ }))
  type('Path', 'people/ona.md')
  click('Save')
  await waitFor(() => expect(screen.queryByLabelText(/^Note$/)).toBeNull())
})

it('offers to close a confirm dialog, not to cancel, while the request is under way', async () => {
  const del = held()
  mockApi({ ...accountPage, 'DELETE /accounts/acc_2': del.answer })
  await openAccount()
  click('Delete account')
  const dialog = await screen.findByRole('dialog', { name: 'Delete kim?' })
  expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeInTheDocument()
  fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
  expect(await within(dialog).findByRole('button', { name: 'Close' })).toBeInTheDocument()
  expect(within(dialog).queryByRole('button', { name: 'Cancel' })).toBeNull()
  await del.give()
})

describe('a confirm dialog closed while the request is under way', () => {
  const failure = () => problem(500, 'internal', 'disk full')
  const token = (id: string, name: string) => ({ id, name, hint: 'wisp_x', permissions: [], created_at: '2026-01-01T10:00:00Z', last_used_at: null, expires_at: null })

  async function confirmAndClose(open: string, confirm: string) {
    fireEvent.click(await screen.findByRole('button', { name: open }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: confirm }))
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Close' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  }

  it('still shows that a token was not revoked', async () => {
    const del = held(failure())
    mockApi({ 'GET /auth/tokens': [token('tk_1', 'one')], 'GET /feedback': { items: [] }, 'DELETE /auth/tokens/tk_1': del.answer })
    renderAt('/tokens')
    await confirmAndClose('Revoke one', 'Revoke')
    await del.give()
    expect(await screen.findByText(/disk full/)).toBeVisible()
  })

  it('leaves the dialog for another token open when the first is revoked', async () => {
    const del = held()
    mockApi({ 'GET /auth/tokens': [token('tk_1', 'one'), token('tk_2', 'two')], 'GET /feedback': { items: [] }, 'DELETE /auth/tokens/tk_1': del.answer })
    renderAt('/tokens')
    await confirmAndClose('Revoke one', 'Revoke')
    click('Revoke two')
    await screen.findByRole('dialog', { name: 'Revoke two?' })
    await del.give()
    await act(() => new Promise((resolve) => setTimeout(resolve, 50)))
    expect(screen.getByRole('dialog', { name: 'Revoke two?' })).toBeInTheDocument()
  })

  it('still shows that an account was not deleted', async () => {
    const del = held(failure())
    mockApi({ ...accountPage, 'DELETE /accounts/acc_2': del.answer })
    await openAccount()
    click('Delete account')
    const dialog = await screen.findByRole('dialog', { name: 'Delete kim?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Close' }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Delete kim?' })).toBeNull())
    await del.give()
    expect(await screen.findByText(/disk full/)).toBeVisible()
  })

  it('still shows that a take was not deleted', async () => {
    const del = held(failure())
    const side = { state: 'ok', since: '2026-01-01T10:00:00Z' }
    mockApi({
      'GET /voice/status': { tts: side, stt: side, providers: { tts: [], stt: [] }, system_lines: [] },
      'GET /voice/lines': { items: [{ id: 'vl_1', voice: 'v1', key: 'hi', text: 'Hi!', audio_id: 'aud_1', duration_ms: 800, plays: 0, created_at: '2026-01-01T10:00:00Z' }] },
      'GET /voice/categories': { categories: [] },
      'GET /feedback': { items: [] },
      'DELETE /voice/lines/vl_1': del.answer,
    })
    renderAt('/voice')
    fireEvent.click(await screen.findByRole('button', { name: /^Delete/ }))
    const dialog = await screen.findByRole('dialog', { name: 'Delete this take?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Close' }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Delete this take?' })).toBeNull())
    await del.give()
    expect(await screen.findByText(/disk full/)).toBeVisible()
  })
})

describe('a password or a code', () => {
  it('leaves the cache with the answer, a success or a failure', async () => {
    let tries = 0
    mockApi({ ...accountPage, 'POST /accounts/acc_2/password': () => (tries++ ? {} : problem(500, 'no', 'disk full')) })
    const router = await openAccount()
    const kept = () => JSON.stringify(router.options.context.queryClient.getMutationCache().getAll().map((m) => m.state.variables))
    type('New password', 'not-to-be-kept')
    click('Set')
    expect(await screen.findByText(/disk full/)).toBeInTheDocument()
    expect(kept()).not.toContain('not-to-be-kept')
    click('Set')
    await waitFor(() => expect(screen.getByLabelText('New password')).toHaveValue(''))
    expect(kept()).not.toContain('not-to-be-kept')
  })

  it('leaves the cache after the own password was changed', async () => {
    mockApi({ 'GET /auth/sessions': [], 'GET /auth/identities': { identities: [] }, 'GET /feedback': { items: [] }, 'POST /auth/password': ADMIN_ME })
    const router = renderAt('/account')
    fireEvent.change(await screen.findByLabelText(/^Current password/), { target: { value: 'the-old-one-12' } })
    type(/^New password(?! again)/, 'the-new-one-12')
    type(/^New password again/, 'the-new-one-12')
    click('Change password')
    await waitFor(() => expect(screen.getByLabelText(/^Current password/)).toHaveValue(''))
    expect(JSON.stringify(router.options.context.queryClient.getMutationCache().getAll().map((m) => m.state.variables))).not.toMatch(/the-(old|new)-one/)
  })
})

describe('a password reset', () => {
  it('asks whether to revoke the API tokens too, off each time', async () => {
    const calls = mockApi({ ...accountPage, 'POST /accounts/acc_2/password': {} })
    await openAccount()
    const sent = () => calls.filter((c) => c.path === '/accounts/acc_2/password').map((c) => c.body)
    const box = () => screen.getByRole('checkbox', { name: 'Also revoke API tokens' })
    expect(box()).not.toBeChecked()
    type('New password', 'a-new-one-123')
    fireEvent.click(box())
    click('Set')
    await waitFor(() => expect(sent()).toEqual([{ password: 'a-new-one-123', revoke_tokens: true }]))
    await waitFor(() => expect(box()).not.toBeChecked())
    type('New password', 'a-new-one-456')
    click('Set')
    await waitFor(() => expect(sent()[1]).toEqual({ password: 'a-new-one-456' }))
  })
})

describe('two actions that need the password again', () => {
  it('share one question and both go on', async () => {
    let fresh = false
    const calls = mockApi({
      ...accountPage,
      'POST /accounts/acc_2/password': () => (fresh ? {} : problem(401, 'reauth_required')),
      'PUT /accounts/acc_2/access': () => (fresh ? account : problem(401, 'reauth_required')),
      'POST /auth/reauth': () => {
        fresh = true
        return ADMIN_ME
      },
    })
    await openAccount()
    type('New password', 'another long password')
    fireEvent.click(screen.getByRole('radio', { name: 'Admin' }))
    click('Set')
    click('Save access')
    const prompt = await screen.findByRole('dialog', { name: "Confirm it's you" })
    await waitFor(() => expect(sent(calls)).toHaveLength(2))
    fireEvent.change(prompt.querySelector('input[type=password]')!, { target: { value: 'the admin password' } })
    fireEvent.click(within(prompt).getByRole('button', { name: 'Confirm' }))
    await waitFor(() => expect(sent(calls).map((c) => c[1]).sort()).toEqual(
      ['/accounts/acc_2/access', '/accounts/acc_2/access', '/accounts/acc_2/password', '/accounts/acc_2/password', '/auth/reauth']))
    await waitFor(() => expect(screen.getByLabelText('New password')).toHaveValue(''))
  })

  it('are both answered when the prompt goes away', async () => {
    mockApi({})
    const view = render(
      <MantineProvider>
        <QueryClientProvider client={createQueryClient({ retry: false })}>
          <StepUpModal />
        </QueryClientProvider>
      </MantineProvider>,
    )
    const need = () => Promise.reject(new ApiError('sign in again', 401, 'reauth_required'))
    const outcomes: unknown[] = []
    await act(async () => {
      for (let i = 0; i < 2; i++) void withStepUp(need).catch((e: unknown) => outcomes.push(e))
    })
    expect(outcomes).toEqual([])
    await act(async () => view.unmount())
    expect(outcomes).toHaveLength(2)
  })
})

describe('an answer that comes after its page was left', () => {
  async function leave(router: ReturnType<typeof renderAt>) {
    await act(() => router.navigate({ to: '/feedback' }))
    await screen.findByRole('heading', { name: 'Feedback' })
  }
  const shown = (show: { mock: { calls: unknown[][] } }) => show.mock.calls.map((c) => (c[0] as { message: string }).message)

  it('says that a token was created and not shown', async () => {
    const show = vi.spyOn(notifications, 'show')
    const issue = held({ id: 't1', name: 'ci', token: 'wisp_at_secret', hint: 'wisp', permissions: [], created_at: '', expires_at: null, last_used_at: null })
    const calls = mockApi({ 'GET /auth/tokens': [], 'GET /feedback': { items: [] }, 'POST /auth/tokens': issue.answer })
    const router = renderAt('/tokens')
    fireEvent.click(await screen.findByRole('button', { name: 'New token' }))
    type(/^Name/, 'ci')
    click('Create token')
    await waitFor(() => expect(sent(calls)).toHaveLength(1))
    await leave(router)
    await issue.give()
    await waitFor(() => expect(shown(show)).toEqual(['Token ci was created but its value was not shown: revoke it and create another.']))
  })

  it('says that new recovery codes were not shown', async () => {
    const show = vi.spyOn(notifications, 'show')
    const codes = held({ recovery_codes: ['aaaa-bbbb'] })
    const calls = mockApi({ 'GET /auth/me': me, 'GET /auth/sessions': [], 'GET /auth/identities': { identities: [] }, 'GET /feedback': { items: [] }, 'POST /auth/2fa/recovery-codes': codes.answer })
    const router = renderAt('/account')
    fireEvent.click(await screen.findByRole('button', { name: 'New recovery codes' }))
    await waitFor(() => expect(sent(calls)).toHaveLength(1))
    await leave(router)
    await codes.give()
    await waitFor(() => expect(shown(show)).toEqual([expect.stringContaining('the old ones no longer work')]))
  })

  it('says that an action failed, and not that a cancelled password question did', async () => {
    const show = vi.spyOn(notifications, 'show')
    const answer = held(problem(500, 'no', 'disk full'))
    const asked = held(problem(401, 'reauth_required'))
    const calls = mockApi({ ...accountPage, 'PATCH /accounts/acc_2': answer.answer, 'POST /accounts/acc_2/password': asked.answer })
    const router = await openAccount()
    type('Display name', 'Kim')
    click('Save')
    type('New password', 'another long password')
    click('Set')
    await waitFor(() => expect(sent(calls)).toHaveLength(2))
    await leave(router)
    await asked.give()
    const prompt = await screen.findByRole('dialog', { name: "Confirm it's you" })
    fireEvent.click(within(prompt).getByRole('button', { name: 'Cancel' }))
    await answer.give()
    await waitFor(() => expect(shown(show)).toEqual(['disk full']))
  })
})

// The editors replace their text with what was saved, so nothing may be typed while a save is under way.
it('locks a config editor until the answer comes', async () => {
  const save = held(resource('persona', 'first'))
  mockApi({ 'GET /config/persona': { items: [] }, 'GET /feedback': { items: [] }, 'PUT /config/persona/first': save.answer })
  renderAt('/personas')
  fireEvent.click(await screen.findByRole('button', { name: /^New / }))
  const dialog = await screen.findByRole('dialog')
  const id = within(dialog).getByLabelText(/^Id/)
  fireEvent.change(id, { target: { value: 'first' } })
  fireEvent.click(within(dialog).getByRole('button', { name: /^Create/ }))
  await waitFor(() => expect(id).toBeDisabled())
  for (const box of within(dialog).getAllByRole('textbox')) expect(box).toBeDisabled()
  expect(within(dialog).getByText(/The fields are locked/)).toBeInTheDocument()
  await save.give()
})
