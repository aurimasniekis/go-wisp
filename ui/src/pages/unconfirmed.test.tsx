import { notifications } from '@mantine/notifications'
import { onlineManager } from '@tanstack/react-query'
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeEventSource, mockApi, renderAt, type Call } from '@/test/render'

// An action that waits for the network must send what the person confirmed, not what the form holds by then; and what
// it does when it succeeds or fails later must not disturb what they turned to meanwhile.

const scrollIntoView = Element.prototype.scrollIntoView

beforeEach(() => {
  Element.prototype.scrollIntoView = () => {}
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
  localStorage.clear()
})

afterEach(() => {
  onlineManager.setOnline(true)
  Element.prototype.scrollIntoView = scrollIntoView
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const resource = (kind: string, id: string) => ({ kind, id, doc: { id }, position: 0, revision: 1, created_at: '', updated_at: '' })
const operators = { items: [resource('operator', 'alice'), resource('operator', 'bob')] }
const goOffline = () => act(() => onlineManager.setOnline(false))
const goOnline = () => act(() => onlineManager.setOnline(true))
const sent = (calls: Call[]) => calls.filter((c) => c.method !== 'GET').map((c) => [c.method, c.path, c.body])
const click = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }))
const type = (label: string | RegExp, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })

describe('an account', () => {
  const account = { id: 'acc_2', username: 'kim', display_name: '', role: 'operator', operators: ['alice'], has_password: true, identities: 0, two_factor: false, created_at: '2026-01-01T10:00:00Z' }

  async function start() {
    const calls = mockApi({
      'GET /accounts': { items: [account] },
      'GET /accounts/acc_2': account,
      'GET /accounts/acc_2/identities': { items: [] },
      'GET /config/operator': operators,
      'GET /feedback': { items: [] },
      'POST /accounts/acc_2/password': {},
      'PUT /accounts/acc_2/access': account,
    })
    renderAt('/accounts')
    fireEvent.click(await screen.findByText('kim', { selector: '.mono' }))
    await screen.findByRole('button', { name: 'Save access' })
    return calls
  }

  it('gets the password that was confirmed', async () => {
    const calls = await start()
    type('New password', 'the-confirmed-one')
    goOffline()
    click('Set')
    await waitFor(() => expect(screen.getByLabelText('New password')).toBeDisabled())
    type('New password', 'half-typed')
    goOnline()
    await waitFor(() => expect(sent(calls)).toEqual([['POST', '/accounts/acc_2/password', { password: 'the-confirmed-one' }]]))
  })

  it('gets the role that was confirmed', async () => {
    const calls = await start()
    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Admin' }))
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Operator' }))
    // Another operator list than the stored one, so that there is something to save.
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Admin' }))
    goOffline()
    click('Save access')
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Operator' }))
    goOnline()
    await waitFor(() => expect(sent(calls)).toEqual([['PUT', '/accounts/acc_2/access', { role: 'admin', operators: [] }]]))
  })
})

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

it('leaves the note of another operator alone when a save succeeds late', async () => {
  const view = (operator: string) => ({ operator, enabled: true, revision: 'r1', dreaming: false, notes: [], problems: [] })
  const calls = mockApi({
    'GET /config/operator': operators,
    'GET /memory/alice': view('alice'),
    'GET /memory/bob': view('bob'),
    'GET /feedback': { items: [] },
    'POST /memory/alice/note': {},
  })
  const router = renderAt('/memory?operator=bob')
  // Both operators' memory is loaded before the network goes.
  await screen.findByRole('button', { name: /New note/ })
  await pickOperator('alice')
  await waitFor(() => expect(calls.some((c) => c.path === '/memory/alice')).toBe(true))
  fireEvent.click(await screen.findByRole('button', { name: /New note/ }))
  type('Path', 'people/ona.md')
  type(/^Note$/, 'for alice')
  goOffline()
  click('Save')
  await pickOperator('bob')
  fireEvent.click(await screen.findByRole('button', { name: /New note/ }))
  type(/^Note$/, 'for bob, not saved yet')
  goOnline()
  await waitFor(() => expect(sent(calls)).toHaveLength(1))
  await act(() => new Promise((resolve) => setTimeout(resolve, 50)))
  expect(screen.getByLabelText(/^Note$/)).toHaveValue('for bob, not saved yet')
  expect(router.state.location.search).toEqual({ operator: 'bob' })
})

it('adds no account once the dialog was cancelled', async () => {
  const calls = mockApi({ 'GET /accounts': { items: [] }, 'GET /feedback': { items: [] }, 'POST /accounts': {} })
  renderAt('/accounts')
  fireEvent.click(await screen.findByRole('button', { name: 'New account' }))
  const dialog = await screen.findByRole('dialog')
  type(/^User name/, 'kim')
  fireEvent.click(within(dialog).getByRole('checkbox', { name: /single sign-on/ }))
  goOffline()
  click('Add account')
  await waitFor(() => expect(screen.getByLabelText(/^User name/)).toBeDisabled())
  click('Cancel')
  await act(async () => onlineManager.setOnline(true))
  expect(sent(calls)).toEqual([])
})

it('sets the state that was confirmed', async () => {
  const info = { operator: 'alice', brain: false, started_at: '2026-01-01T10:00:00Z', sources: ['web_chat'], status: {}, computed: {}, computed_fields: [], live: [], states: {} }
  const calls = mockApi({
    'GET /config/operator': operators,
    'GET /config/source': { items: [] },
    'GET /config/status_field': { items: [] },
    'GET /playground': { items: [info] },
    'GET /feedback': { items: [] },
    'POST /playground/alice/state': {},
  })
  renderAt('/playground')
  await screen.findByLabelText('Name')
  type('Name', 'car.driving')
  type(/^Value/, 'true')
  goOffline()
  click('Set state')
  await waitFor(() => expect(screen.getByLabelText('Name')).toBeDisabled())
  type(/^Value/, 'fal')
  goOnline()
  await waitFor(() => expect(sent(calls)).toEqual([['POST', '/playground/alice/state', { name: 'car.driving', value: true }]]))
})

describe('an action that fails', () => {
  const prompt = (id: string) => ({ id, name: `Prompt ${id}`, latest: { id: `${id}1`, number: 1, state: 'published', body: '', sha256: 'x', created_at: '' }, versions: [] })
  const refused = () => Response.json({ status: 500, title: 'Internal Server Error', detail: 'disk full' }, { status: 500, headers: { 'Content-Type': 'application/problem+json' } })

  async function start() {
    const show = vi.spyOn(notifications, 'show')
    mockApi({ 'GET /prompts/a': prompt('a'), 'GET /prompts/b': prompt('b'), 'GET /feedback': { items: [] }, 'PUT /prompts/a/draft': refused })
    const router = renderAt('/prompts/b')
    // Both prompts are loaded before the network goes.
    await screen.findByText('Prompt b')
    await act(() => router.navigate({ to: '/prompts/$promptId', params: { promptId: 'a' } }))
    await screen.findByText('Prompt a')
    goOffline()
    click('Start a draft')
    return { router, show }
  }

  it('says so after its page was left', async () => {
    const { router, show } = await start()
    await act(() => router.navigate({ to: '/prompts/$promptId', params: { promptId: 'b' } }))
    await screen.findByText('Prompt b')
    goOnline()
    await waitFor(() => expect(show).toHaveBeenCalledWith(expect.objectContaining({ title: 'An earlier action failed' })))
  })

  it('says it only on the page while that is shown', async () => {
    const { show } = await start()
    goOnline()
    expect(await screen.findByText(/disk full/)).toBeInTheDocument()
    expect(show.mock.calls).toEqual([])
  })
})
