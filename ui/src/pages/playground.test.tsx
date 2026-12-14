import { fireEvent, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeEventSource, mockApi, renderAt, type Call } from '@/test/render'

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '', updated_at: '' })

const info = {
  operator: 'me', brain: false, started_at: '2026-01-01T10:00:00Z', sources: ['web_chat', 'voice_note', 'phone_call'],
  status: {}, live: [], states: {},
}

let calls: Call[]

beforeEach(() => {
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
      deliveries: [{ kind: 'reply', target: 'web_chat', text: `You said: ${(c.body as { text: string }).text}`, note: false }],
      tasks: [{ thread: 't1', new: true, ability: 'reminders', text: 'Set a reminder', ran: false }],
    }),
  })
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('playground', () => {
  it('shows a pane per source, warns about real calls, sends and follows the stream', async () => {
    renderAt('/playground')
    const chat = await screen.findByRole('region', { name: 'Source web_chat' })
    expect(screen.getByRole('region', { name: 'Source voice_note' })).toHaveTextContent('voice note')
    const call = screen.getByRole('region', { name: 'Source phone_call' })
    expect(within(call).getByRole('button', { name: 'Start call' })).toBeInTheDocument()
    expect(within(call).getByLabelText('Message on phone_call')).toBeDisabled()
    expect(screen.getByText(/Every turn is a real model call/)).toBeInTheDocument()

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
    expect(screen.getByText('Set a reminder')).toBeInTheDocument()
    expect(screen.getByText('(shown only: brain off)')).toBeInTheDocument()

    // The same turn again from the stream is not shown twice; a note's turn delivers to another pane.
    es.emit('playground', { seq: 1, at: '2026-01-01T10:01:00Z', kind: 'turn', cause: 'message', problems: [], tasks: [],
      deliveries: [{ kind: 'reply', target: 'web_chat', text: 'You said: hello', note: false }] })
    es.emit('playground', { seq: 2, at: '2026-01-01T10:02:00Z', kind: 'turn', cause: 'note', problems: ['too long'], tasks: [],
      deliveries: [{ kind: 'send', target: 'voice_note', text: '[laughs] All done.', note: true }] })
    expect(await screen.findByText('All done.')).toBeInTheDocument()
    expect(within(chat).getAllByText('You said: hello')).toHaveLength(1)
    expect(screen.getByText('laughs')).toBeInTheDocument()
    expect(screen.getByText('too long')).toBeInTheDocument()
  })

  it('offers to start a playground that is not running', async () => {
    mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /config/source': { items: [] },
      'GET /playground': { items: [] },
      'GET /feedback': { items: [] },
    })
    renderAt('/playground')
    expect(await screen.findByText(/is not running/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Start' })).toBeEnabled()
  })
})
