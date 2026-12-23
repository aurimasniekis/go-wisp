import { onlineManager } from '@tanstack/react-query'
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest'
import { atFirstSight, FakeEventSource, mockApi, renderAt, type Call } from '@/test/render'

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '', updated_at: '' })

const info = {
  operator: 'me', brain: false, started_at: '2026-01-01T10:00:00Z', sources: ['web_chat', 'voice_note', 'phone_call'],
  status: {}, computed: {}, computed_fields: [], live: [], states: {},
}

let calls: Call[]

const scrollIntoView = Element.prototype.scrollIntoView

beforeEach(() => {
  // As in Chrome, which returns a Promise: an effect that returned it would crash when React cleaned it up.
  Element.prototype.scrollIntoView = () => Promise.resolve() as unknown as void
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
  calls = mockApi({
    'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
    'GET /config/source': {
      items: [
        resource('source', 'web_chat', { channel: 'web', in: 'text', out: 'text', summary: 'web chat' }),
        resource('source', 'voice_note', { channel: 'telegram', in: 'speech', out: 'speech' }),
        resource('source', 'phone_call', { channel: 'telegram', in: 'speech', out: 'speech', live: true }),
      ],
    },
    'GET /config/status_field': { items: [resource('status_field', 'place', { name: 'place', values: [{ name: 'home' }, { name: 'away' }] })] },
    'GET /playground': { items: [info] },
    'GET /conversations': { items: [] },
    'GET /feedback': { items: [] },
    'POST /playground/me/send': (c) => ({
      seq: 1, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [],
      message: { at: '2026-01-01T10:00:58Z', source: 'web_chat', text: (c.body as { text: string }).text },
      deliveries: [{ kind: 'reply', target: 'web_chat', text: `You said: ${(c.body as { text: string }).text}`, note: false }],
      tasks: [{ thread: 't1', new: true, text: 'Set a reminder', ran: false }],
    }),
  })
})

afterEach(() => {
  Element.prototype.scrollIntoView = scrollIntoView
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('playground', () => {
  it('clears only what was sent, keeping what was typed meanwhile', async () => {
    renderAt('/playground')
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    const message = within(chat).getByLabelText('Message on web_chat')
    fireEvent.change(message, { target: { value: 'hello' } })
    fireEvent.click(within(chat).getByRole('button', { name: 'Send on web_chat' }))
    fireEvent.change(message, { target: { value: 'hello again' } })
    expect(await within(chat).findByText('You said: hello')).toBeInTheDocument()
    expect(message).toHaveValue('again')
  })

  it('shows a message once when it is sent again after it failed', async () => {
    let tries = 0
    mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /config/source': { items: [resource('source', 'web_chat', { channel: 'web', in: 'text', out: 'text' })] },
      'GET /config/status_field': { items: [] },
      'GET /playground': { items: [{ ...info, sources: ['web_chat'] }] },
      'GET /conversations': { items: [] },
      'GET /feedback': { items: [] },
      'POST /playground/me/send': () => (tries++ ? new Promise(() => {}) : Promise.reject(new TypeError('Failed to fetch'))),
    })
    renderAt('/playground')
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    const message = within(chat).getByLabelText('Message on web_chat')
    const lines = () => within(within(chat).getByRole('log')).queryAllByText('hello')
    fireEvent.change(message, { target: { value: 'hello' } })
    fireEvent.click(within(chat).getByRole('button', { name: 'Send on web_chat' }))
    expect(await within(chat).findByText(/Failed to fetch/)).toBeInTheDocument()
    expect(lines()).toHaveLength(0)
    expect(message).toHaveValue('hello')
    fireEvent.click(within(chat).getByRole('button', { name: 'Send on web_chat' }))
    await waitFor(() => expect(lines()).toHaveLength(1))
  })

  it('keeps the unsent text offline and sends nothing later', async () => {
    onTestFinished(() => onlineManager.setOnline(true))
    renderAt('/playground')
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    const message = within(chat).getByLabelText('Message on web_chat')
    act(() => onlineManager.setOnline(false))
    fireEvent.change(message, { target: { value: 'hello' } })
    fireEvent.click(within(chat).getByRole('button', { name: 'Send on web_chat' }))
    expect(await within(chat).findByText(/You are offline: this was not sent now/)).toBeInTheDocument()
    await act(async () => onlineManager.setOnline(true))
    expect(message).toHaveValue('hello')
    expect(calls.filter((c) => c.method === 'POST')).toEqual([])
  })

  it('shows one source at a time, warns about real calls, sends and follows the stream', async () => {
    renderAt('/playground')
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    expect(screen.queryByRole('region', { name: 'Source voice_note' })).not.toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /Voice note/ })).toBeInTheDocument()

    // The stream for this run.
    const es = FakeEventSource.last('/playground/me/events')!
    expect(es).toBeDefined()
    es.open()

    fireEvent.change(within(chat).getByLabelText('Message on web_chat'), { target: { value: 'hello' } })
    fireEvent.click(within(chat).getByRole('button', { name: 'Send on web_chat' }))
    expect(await within(chat).findByText('You said: hello')).toBeInTheDocument()
    expect(within(chat).getByText('hello')).toBeInTheDocument()
    const sent = calls.find((c) => c.method === 'POST' && c.path === '/playground/me/send')!
    expect(sent.body).toEqual({ source: 'web_chat', text: 'hello' })
    expect(screen.getAllByText('Set a reminder')).toHaveLength(2) // in the chat, and in the log
    expect(screen.getByText('(shown only: brain off)')).toBeInTheDocument()

    // The same turn again from the stream is not shown twice; a note's turn delivers to another source, which shows
    // it as unread until picked.
    es.emit('playground', { seq: 1, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [], tasks: [],
      deliveries: [{ kind: 'reply', target: 'web_chat', text: 'You said: hello', note: false }] })
    es.emit('playground', { seq: 2, at: '2026-01-01T10:02:00Z', kind: 'turn', cause: 'note', problems: ['too long'], tasks: [],
      deliveries: [{ kind: 'send', target: 'voice_note', text: '[laughs] All done.', note: true }] })
    expect(await screen.findByLabelText('1 unread')).toBeInTheDocument()
    expect(within(chat).getAllByText('You said: hello')).toHaveLength(1)
    expect(screen.getByText('too long')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('tab', { name: /Voice note/ }))
    const voice = await screen.findByRole('region', { name: 'Source voice_note' })
    expect(voice).toHaveTextContent('voice note')
    expect(within(voice).getByText('All done.')).toBeInTheDocument()
    expect(within(voice).getByText('laughs')).toBeInTheDocument()
    expect(screen.queryByLabelText('1 unread')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('tab', { name: /Phone call/ }))
    const call = await screen.findByRole('region', { name: 'Source phone_call' })
    expect(within(call).getByRole('button', { name: 'Start call' })).toBeInTheDocument()
    expect(within(call).getByLabelText('Message on phone_call')).toBeDisabled()
  })

  it('sends the file on screen with the message, even at the instant its upload ends', async () => {
    let finishUpload = () => {}
    vi.stubGlobal('XMLHttpRequest', class {
      upload = {}
      status = 201
      response = { id: 'f-1', operator: 'me', kind: 'document', name: 'a.txt', mime: 'text/plain', size: 2048, at: '' }
      onload: (() => void) | null = null
      open() {}
      setRequestHeader() {}
      send() { finishUpload = () => this.onload?.() }
    })
    renderAt('/playground')
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    fireEvent.paste(within(chat).getByLabelText('Message on web_chat'), { clipboardData: { files: [new File(['a'], 'a.txt')] } })
    expect(await within(chat).findByRole('progressbar', { name: 'Uploading a.txt' })).toBeInTheDocument()
    expect(within(chat).getByRole('button', { name: 'Send on web_chat' })).toBeDisabled()
    const clicked = atFirstSight(() => {
      if (!within(chat).queryByText('2 KB')) return false
      fireEvent.click(within(chat).getByRole('button', { name: 'Send on web_chat' }))
      return true
    })
    finishUpload()
    await clicked
    await vi.waitFor(() => expect(calls.find((c) => c.path === '/playground/me/send')?.body).toEqual({ source: 'web_chat', text: '', files: ['f-1'] }))
  })

  it('opens the stream again when the browser gives up on it, and shows each event once', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderAt('/playground')
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    const streams = () => FakeEventSource.instances.filter((e) => e.url.includes('/playground/'))
    const reply = (seq: number, text: string) => ({ seq, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [], tasks: [],
      deliveries: [{ kind: 'reply', target: 'web_chat', text, note: false }] })
    const first = streams()[0]
    act(() => first.open())
    act(() => first.emit('log', { start: 999 }))
    act(() => first.emit('playground', reply(1000, 'Before.')))
    act(() => {
      first.readyState = FakeEventSource.CLOSED
      first.onerror?.()
    })
    expect(screen.getByText('stream off')).toBeInTheDocument()
    await act(() => vi.advanceTimersByTimeAsync(2_000))
    expect(streams()).toHaveLength(2)
    const next = streams()[1]
    act(() => next.open())
    act(() => next.emit('log', { start: 999 }))
    act(() => next.emit('playground', reply(1000, 'Before.')))
    act(() => next.emit('playground', reply(1001, 'Between.')))
    expect(screen.getByText('stream live')).toBeInTheDocument()
    expect(within(chat).getAllByText('Before.')).toHaveLength(1)
    expect(within(chat).getByText('Between.')).toBeInTheDocument()

    // wisp restarted: its playground is a new one, even with numbers the page has seen (its clock set back).
    act(() => next.emit('log', { start: 400 }))
    expect(within(chat).queryByText('Before.')).not.toBeInTheDocument()
    expect(within(chat).queryByText('Between.')).not.toBeInTheDocument()
    act(() => next.emit('playground', reply(1000, 'After.')))
    expect(within(chat).getByText('After.')).toBeInTheDocument()
  })

  it('stops opening the stream when signed out', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderAt('/playground')
    await screen.findByRole('region', { name: 'Source web_chat' })
    const streams = () => FakeEventSource.instances.filter((e) => e.url.includes('/playground/'))
    const es = streams()[0]
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ status: 401, code: 'refused' }, { status: 401 })))
    act(() => {
      es.readyState = FakeEventSource.CLOSED
      es.onerror?.()
    })
    await act(() => vi.advanceTimersByTimeAsync(120_000))
    expect(streams()).toHaveLength(1)
  })

  it.each([
    ['the operator is no longer the account\'s', 404, 'not_found'],
    ['the account may no longer use it', 403, 'forbidden'],
  ])('stops opening the stream when %s', async (_, status, code) => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderAt('/playground')
    await screen.findByRole('region', { name: 'Source web_chat' })
    const streams = () => FakeEventSource.instances.filter((e) => e.url.includes('/playground/'))
    const es = streams()[0]
    // GET /playground only lists what the account sees: it still answers 200 then.
    mockApi({
      'GET /playground': { items: [] },
      'GET /chat/me/messages': () => Response.json({ status, code }, { status, headers: { 'Content-Type': 'application/problem+json' } }),
    })
    act(() => {
      es.readyState = FakeEventSource.CLOSED
      es.onerror?.()
    })
    await act(() => vi.advanceTimersByTimeAsync(120_000))
    expect(streams()).toHaveLength(1)
  })

  it('counts the unread lines of a record that started again from none', async () => {
    renderAt('/playground')
    await screen.findByRole('region', { name: 'Source web_chat' })
    const es = FakeEventSource.last('/playground/me/events')!
    const note = (seq: number) => ({ seq, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'note', problems: [], tasks: [],
      deliveries: [{ kind: 'send', target: 'voice_note', text: `Line ${seq}.`, note: true }] })
    act(() => es.emit('log', { start: 1 }))
    act(() => es.emit('playground', note(1)))
    act(() => es.emit('playground', note(2)))
    fireEvent.click(screen.getByRole('tab', { name: /Voice note/ })) // read both
    fireEvent.click(screen.getByRole('tab', { name: /Web chat/ }))
    act(() => es.emit('log', { start: 2 })) // wisp restarted
    act(() => es.emit('playground', note(1)))
    expect(await screen.findByLabelText('1 unread')).toBeInTheDocument()
  })

  it('shows the whole run again when the page comes back, from the stream', async () => {
    renderAt('/playground')
    await screen.findByRole('region', { name: 'Source web_chat' })
    const es = FakeEventSource.last('/playground/me/events')!
    es.open()
    es.emit('playground', { seq: 1, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [], tasks: [],
      message: { at: '2026-01-01T10:00:58Z', source: 'web_chat', text: 'are you there?' },
      deliveries: [{ kind: 'reply', target: 'web_chat', text: 'Here.', note: false }] })
    es.emit('playground', { seq: 2, at: '2026-01-01T10:02:00Z', kind: 'input', cause: 'state', problems: [], tasks: [], deliveries: [],
      input: { name: 'home.away', from: '', value: 'true' } })
    es.emit('playground', { seq: 3, at: '2026-01-01T10:03:00Z', kind: 'turn', cause: 'live', problems: [], tasks: [], deliveries: [],
      live: { source: 'phone_call', active: true } })
    const chat = screen.getByRole('region', { name: 'Source web_chat' })
    expect(await within(chat).findByText('are you there?')).toBeInTheDocument()
    expect(within(chat).getByText('Here.')).toBeInTheDocument()
    expect(screen.getByText('web_chat: are you there?')).toBeInTheDocument()
    expect(screen.getByText('home.away: (unset) → true')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: /Phone call/ }))
    expect(await screen.findByText('Call started')).toBeInTheDocument()
  })

  it('shows the brain between the messages, a setup change, a clear with its saved conversation, and the brain switch', async () => {
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /config/source': { items: [resource('source', 'web_chat', { channel: 'web' }), resource('source', 'api', { channel: 'api' })] },
      'GET /config/status_field': { items: [] },
      'GET /playground': { items: [{ ...info, sources: ['web_chat', 'api'] }] },
      'GET /playground/me/prompts': { front: { model: 'haiku', prompt: '# You are the Front', started_at: '2026-01-01T10:00:00Z' } },
      'GET /conversations': { items: [] },
      'GET /feedback': { items: [] },
      'POST /playground/me/start': () => ({ ...info, brain: true, sources: ['web_chat', 'api'] }),
    })
    renderAt('/playground')
    expect(await screen.findByRole('tab', { name: 'Web chat' })).toBeInTheDocument()
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    const es = FakeEventSource.last('/playground/me/events')!
    es.open()
    // The brain's lines come before the turn's event (the brain starts while the Front's turn ends): still in place.
    es.emit('playground', { seq: 1, at: '2026-01-01T10:01:01Z', kind: 'brain', cause: 'brain', problems: [], tasks: [], deliveries: [],
      item: { id: 'i1', ts: 0, trace: 'me', thread: 'th1', type: 'brain.note', data: { kind: 'tell', text: 'Reminder set.' } } })
    es.emit('playground', { seq: 2, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [],
      message: { at: '2026-01-01T10:00:58Z', source: 'web_chat', text: 'remind me at five' },
      tasks: [{ thread: 'th1', new: true, text: 'remind Sam at 17:00', ran: true }],
      deliveries: [{ kind: 'reply', target: 'web_chat', text: 'Sure.' }] })
    expect(await within(chat).findByText('remind Sam at 17:00')).toBeInTheDocument()
    const lines = within(chat).getAllByText(/remind me at five|Sure\.|remind Sam at 17:00|Reminder set\./).map((n) => n.textContent)
    expect(lines).toEqual(['remind me at five', 'Sure.', 'remind Sam at 17:00', 'Reminder set.'])
    expect(within(chat).getByText(/Brain · Note to the Front/)).toBeInTheDocument()
    es.emit('playground', { seq: 3, at: '2026-01-01T10:02:00Z', kind: 'system', cause: 'setup', note: 'the setup changed: clear the playground to use it',
      problems: [], tasks: [], deliveries: [] })
    expect(await within(chat).findByText('The setup changed: clear the playground to use it')).toBeInTheDocument()
    expect(screen.getByText('Prompts')).toBeInTheDocument()
    es.emit('playground', { seq: 4, at: '2026-01-01T10:03:00Z', kind: 'system', cause: 'clear', note: 'cleared', conversations: ['c1'],
      problems: [], tasks: [], deliveries: [] })
    await vi.waitFor(() => expect(within(chat).queryByText('remind me at five')).not.toBeInTheDocument())
    expect(screen.getByRole('link', { name: 'conversation 1' })).toHaveAttribute('href', '/conversations/c1')
    fireEvent.click(screen.getByRole('switch', { name: /Brain/ }))
    await vi.waitFor(() => expect(calls.find((c) => c.path === '/playground/me/start')?.body).toEqual({ brain: true }))
  })

  it('sends states for the computed status, with the brain off, and shows it', async () => {
    let computed = {}
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /config/source': { items: [resource('source', 'web_chat', { channel: 'web' })] },
      'GET /config/status_field': { items: [resource('status_field', 'activity', { name: 'activity', expr: 'states["car.driving"] == true ? "driving" : nil', values: [{ name: 'driving' }] })] },
      'GET /playground': () => ({ items: [{ ...info, sources: ['web_chat'], computed, computed_fields: ['activity'] }] }),
      'GET /conversations': { items: [] },
      'GET /feedback': { items: [] },
      'POST /playground/me/state': () => {
        computed = { activity: 'driving' }
        return null
      },
    })
    renderAt('/playground')
    expect(await screen.findByLabelText('Computed status')).toHaveTextContent('"activity": null')
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'car.driving' } })
    fireEvent.change(screen.getByLabelText('Value'), { target: { value: 'true' } })
    fireEvent.click(screen.getByRole('button', { name: 'Set state' }))
    expect(await screen.findByText(/"driving"/)).toBeInTheDocument()
    expect(calls.find((c) => c.path === '/playground/me/state')!.body).toEqual({ name: 'car.driving', value: true })
  })

  it('starts a playground that is not running with the first message', async () => {
    let running = false
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /config/source': { items: [resource('source', 'web_chat', { channel: 'web', in: 'text', out: 'text' })] },
      'GET /config/status_field': { items: [] },
      'GET /playground': () => ({ items: running ? [{ ...info, sources: ['web_chat'] }] : [] }),
      'GET /conversations': { items: [] },
      'GET /feedback': { items: [] },
      'POST /playground/me/start': () => {
        running = true
        return { ...info, sources: ['web_chat'] }
      },
      'POST /playground/me/send': () => ({
        seq: 1, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [], tasks: [],
        message: { at: '2026-01-01T10:00:58Z', source: 'web_chat', text: 'hi' },
        deliveries: [{ kind: 'reply', target: 'web_chat', text: 'Hello.', note: false }],
      }),
    })
    renderAt('/playground')
    expect(await screen.findByText('not running')).toBeInTheDocument()
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    fireEvent.change(within(chat).getByLabelText('Message on web_chat'), { target: { value: 'hi' } })
    fireEvent.click(within(chat).getByRole('button', { name: 'Send on web_chat' }))
    expect(await screen.findByText('Hello.')).toBeInTheDocument()
    const order = calls.filter((c) => c.method === 'POST').map((c) => c.path)
    expect(order).toEqual(['/playground/me/start', '/playground/me/send'])
  })
})
