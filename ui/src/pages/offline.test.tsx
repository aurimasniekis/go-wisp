import { onlineManager } from '@tanstack/react-query'
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeEventSource, mockApi, renderAt, type Call } from '@/test/render'

// An action taken offline waits for the network, and the page can turn to something else meanwhile: it must still act
// on what was on screen when it was taken.

vi.mock('@/components/terminal/TerminalView', () => ({ TerminalView: () => null }))

const scrollIntoView = Element.prototype.scrollIntoView

beforeEach(() => {
  Element.prototype.scrollIntoView = () => {} // jsdom has none, and the operator list scrolls
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
  localStorage.clear()
})

afterEach(() => {
  onlineManager.setOnline(true)
  Element.prototype.scrollIntoView = scrollIntoView
  vi.unstubAllGlobals()
})

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '', updated_at: '' })
const operators = { items: [resource('operator', 'alice', { id: 'alice' }), resource('operator', 'bob', { id: 'bob' })] }
const goOffline = () => act(() => onlineManager.setOnline(false))
const goOnline = () => act(() => onlineManager.setOnline(true))
const posts = (calls: Call[]) => calls.filter((c) => c.method !== 'GET').map((c) => [c.method, c.path, c.body])
const click = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }))
const type = (label: string | RegExp, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })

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

describe('playground', () => {
  const info = (operator: string) => ({
    operator, brain: false, started_at: `2026-01-01T10:00:0${operator.length}Z`, sources: ['web_chat'],
    status: {}, computed: {}, computed_fields: [], live: [], states: {},
  })

  async function start() {
    const calls = mockApi({
      'GET /config/operator': operators,
      'GET /config/source': { items: [resource('source', 'web_chat', { channel: 'web', in: 'text', out: 'text' })] },
      'GET /config/status_field': { items: [] },
      'GET /playground': { items: [info('alice'), info('bob')] },
      'GET /feedback': { items: [] },
      'POST /playground/alice/clear': {},
      'POST /playground/alice/state': {},
      'POST /playground/alice/send': {
        seq: 7, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [], tasks: [],
        message: { at: '2026-01-01T10:00:58Z', source: 'web_chat', text: 'for alice' },
        deliveries: [{ kind: 'reply', target: 'web_chat', text: 'Hello, alice', note: false }],
      },
    })
    renderAt('/playground')
    await screen.findByRole('region', { name: 'Source web_chat' })
    return calls
  }

  it('clears the playground that was on screen', async () => {
    const calls = await start()
    goOffline()
    click('Clear playground')
    await pickOperator('bob')
    expect(posts(calls)).toEqual([])
    goOnline()
    await waitFor(() => expect(posts(calls)).toEqual([['POST', '/playground/alice/clear', undefined]]))
  })

  it('sends to the operator it was written for, and shows nothing of it to the other', async () => {
    const calls = await start()
    goOffline()
    type('Message on web_chat', 'for alice')
    click('Send on web_chat')
    await pickOperator('bob')
    goOnline()
    await waitFor(() => expect(posts(calls)).toEqual([['POST', '/playground/alice/send', { source: 'web_chat', text: 'for alice' }]]))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Clear playground' })).toBeEnabled())
    expect(screen.queryByText('Hello, alice')).toBeNull()
    expect(screen.queryByText('for alice')).toBeNull()
  })

  it('sets a state for the operator on screen', async () => {
    const calls = await start()
    goOffline()
    type('Name', 'car.driving')
    type(/^Value/, 'true')
    click('Set state')
    await pickOperator('bob')
    goOnline()
    await waitFor(() => expect(posts(calls)).toEqual([['POST', '/playground/alice/state', { name: 'car.driving', value: true }]]))
  })
})

describe('memory', () => {
  const view = (operator: string) => ({ operator, enabled: true, revision: 'r1', dreaming: false, notes: [], problems: [] })

  async function start() {
    const calls = mockApi({
      'GET /config/operator': operators,
      'GET /memory/alice': view('alice'),
      'GET /memory/bob': view('bob'),
      'GET /feedback': { items: [] },
      'POST /memory/alice/dream': {},
      'POST /memory/alice/note': {},
    })
    renderAt('/memory?operator=bob')
    await screen.findByRole('button', { name: /Dream now/ })
    await pickOperator('alice')
    await waitFor(() => expect(calls.some((c) => c.path === '/memory/alice')).toBe(true))
    await screen.findByRole('button', { name: /Dream now/ })
    return calls
  }

  it('dreams for the operator on screen', async () => {
    const calls = await start()
    goOffline()
    click(/Dream now/)
    await pickOperator('bob')
    goOnline()
    await waitFor(() => expect(posts(calls)).toEqual([['POST', '/memory/alice/dream', undefined]]))
  })

  it('writes a new note where it was saved', async () => {
    const calls = await start()
    click(/New note/)
    type('Path', 'people/ona.md')
    type(/^Note$/, 'Ona')
    goOffline()
    click('Save')
    await pickOperator('bob')
    goOnline()
    await waitFor(() => expect(posts(calls)).toEqual([['POST', '/memory/alice/note', { path: 'people/ona.md', text: 'Ona' }]]))
  })
})

it('takes over the worker that was on screen', async () => {
  const worker = (id: string) => ({ id, operator: 'me', thread: 't', goal: `goal of ${id}`, dir: '/w', started: new Date().toISOString(), phase: 'idle', turn: 1 })
  const calls = mockApi({
    'GET /workers/w-1': worker('w-1'),
    'GET /workers/w-2': worker('w-2'),
    'GET /feedback': { items: [] },
    'POST /workers/w-1/takeover': worker('w-1'),
  })
  const router = renderAt('/workers/w-2')
  const go = async (id: string) => {
    await act(() => router.navigate({ to: '/workers/$workerId', params: { workerId: id } }))
    await screen.findByText(`goal of ${id}`)
  }
  await screen.findByText('goal of w-2')
  await go('w-1')
  goOffline()
  click('Take over')
  await go('w-2')
  goOnline()
  await waitFor(() => expect(posts(calls)).toEqual([['POST', '/workers/w-1/takeover', undefined]]))
})

it('starts a draft of the prompt that was on screen', async () => {
  const prompt = (id: string) => ({ id, name: `Prompt ${id}`, latest: { id: `${id}1`, number: 1, state: 'published', body: `body of ${id}`, sha256: 'x', created_at: '' }, versions: [] })
  const calls = mockApi({
    'GET /prompts/a': prompt('a'),
    'GET /prompts/b': prompt('b'),
    'GET /feedback': { items: [] },
    'PUT /prompts/a/draft': {},
  })
  const router = renderAt('/prompts/b')
  const go = async (id: string) => {
    await act(() => router.navigate({ to: '/prompts/$promptId', params: { promptId: id } }))
    await screen.findByText(`Prompt ${id}`)
  }
  await screen.findByText('Prompt b')
  await go('a')
  goOffline()
  click('Start a draft')
  await go('b')
  goOnline()
  await waitFor(() => expect(posts(calls)).toEqual([['PUT', '/prompts/a/draft', { body: 'body of a', notes: '' }]]))
})

it('adds feedback to the conversation it was written on', async () => {
  const conv = (id: string) => ({
    id, operator: 'me', origin: 'operator', source: 'web_chat', started_at: '2026-01-01T10:00:00Z', last_at: '2026-01-01T10:00:01Z',
    ended_at: '2026-01-01T10:00:02Z', live: false, playground: false, more: false, items: [], sessions: [], feedback_items: [],
    summary: { first: `first of ${id}`, items: 0, turns: 0, sessions: 0, cost_usd: 0, problems: 0 },
  })
  const calls = mockApi({
    'GET /conversations/C1': conv('C1'),
    'GET /conversations/C2': conv('C2'),
    'GET /feedback': { items: [] },
    'POST /feedback': {},
  })
  const router = renderAt('/conversations/C2')
  const go = async (id: string) => {
    await act(() => router.navigate({ to: '/conversations/$conversationId', params: { conversationId: id }, search: {} }))
    await screen.findByText(`“first of ${id}”`)
  }
  await screen.findByText('“first of C2”')
  await go('C1')
  goOffline()
  type('Comment', 'about C1')
  click('Add feedback')
  await go('C2')
  expect(screen.getByLabelText('Comment')).toHaveValue('')
  goOnline()
  await waitFor(() => expect(posts(calls)).toEqual([['POST', '/feedback', { conversation: 'C1', labels: [], body: 'about C1' }]]))
})

it('writes stock lines of the category that was picked', async () => {
  const calls = mockApi({
    'GET /voice/status': { tts: { state: 'ok', since: '' }, stt: { state: 'ok', since: '' }, providers: { tts: [], stt: [] }, system_lines: [] },
    'GET /voice/lines': { items: [] },
    'GET /voice/categories': { categories: [{ name: 'greeting', about: '' }, { name: 'goodbye', about: '' }] },
    'GET /feedback': { items: [] },
    'POST /voice/lines/generate': { lines: [], writer_cost_usd: 0 },
  })
  renderAt('/voice')
  await screen.findByText('greeting · 0')
  goOffline()
  click('Write and record')
  fireEvent.click(screen.getByText('goodbye · 0'))
  goOnline()
  await waitFor(() => expect(posts(calls)).toEqual([['POST', '/voice/lines/generate', { category: 'greeting', count: 5 }]]))
})

// The editors replace their text with what was saved, so nothing may be typed while a save is under way.
describe('a config editor while a save waits', () => {
  async function start() {
    const calls = mockApi({
      'GET /config/persona': { items: [] },
      'GET /feedback': { items: [] },
      'PUT /config/persona/first': resource('persona', 'first', {}),
    })
    renderAt('/personas')
    fireEvent.click(await screen.findByRole('button', { name: /^New / }))
    const dialog = await screen.findByRole('dialog')
    const id = within(dialog).getByLabelText(/^Id/)
    fireEvent.change(id, { target: { value: 'first' } })
    goOffline()
    fireEvent.click(within(dialog).getByRole('button', { name: /^Create/ }))
    return { calls, dialog, id }
  }

  it('locks the fields, says why, and saves what was on screen', async () => {
    const { calls, dialog, id } = await start()
    await waitFor(() => expect(id).toBeDisabled())
    for (const box of within(dialog).getAllByRole('textbox')) expect(box).toBeDisabled()
    expect(within(dialog).getByText(/The fields are locked/)).toBeInTheDocument()
    goOnline()
    await waitFor(() => expect(posts(calls).map(([m, p]) => [m, p])).toEqual([['PUT', '/config/persona/first']]))
  })

  it('lets the person stop waiting and keep editing, and then sends nothing', async () => {
    const { calls, dialog, id } = await start()
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Stop waiting and keep editing' }))
    await waitFor(() => expect(id).toBeEnabled())
    expect(id).toHaveValue('first')
    await act(async () => onlineManager.setOnline(true))
    expect(posts(calls)).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: /^Create/ }))
    await waitFor(() => expect(posts(calls)).toHaveLength(1))
  })
})

describe('the note editor while a save waits', () => {
  async function start(answer: () => unknown = () => ({})) {
    const calls = mockApi({
      'GET /config/operator': operators,
      'GET /memory/alice': { operator: 'alice', enabled: true, revision: 'r1', dreaming: false, notes: [], problems: [] },
      'GET /feedback': { items: [] },
      'POST /memory/alice/note': answer,
    })
    renderAt('/memory?operator=alice')
    fireEvent.click(await screen.findByRole('button', { name: /New note/ }))
    type('Path', 'people/ona.md')
    type(/^Note$/, 'first')
    return calls
  }
  const note = () => screen.getByLabelText(/^Note$/)

  it('locks the fields until the answer comes', async () => {
    let answer = (_: unknown) => {}
    await start(() => new Promise((resolve) => (answer = resolve)))
    click('Save')
    await waitFor(() => expect(note()).toBeDisabled())
    expect(screen.getByLabelText('Path')).toBeDisabled()
    expect(screen.getByText(/the fields are locked/i)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Stop waiting and keep editing' })).toBeNull()
    await act(async () => answer({}))
    await waitFor(() => expect(screen.queryByLabelText(/^Note$/)).toBeNull())
  })

  it('lets the person stop waiting and keep the text', async () => {
    const calls = await start()
    goOffline()
    click('Save')
    fireEvent.click(await screen.findByRole('button', { name: 'Stop waiting and keep editing' }))
    await waitFor(() => expect(note()).toBeEnabled())
    expect(note()).toHaveValue('first')
    await act(async () => onlineManager.setOnline(true))
    expect(posts(calls)).toEqual([])
  })

  it('drops a waiting save on Cancel', async () => {
    const calls = await start()
    goOffline()
    click('Save')
    await screen.findByRole('button', { name: 'Stop waiting and keep editing' })
    click('Cancel')
    await act(async () => onlineManager.setOnline(true))
    expect(posts(calls)).toEqual([])
  })
})
