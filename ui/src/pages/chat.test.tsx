import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeEventSource, mockApi, renderAt } from '@/test/render'

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '', updated_at: '' })
const line = (seq: number, from: string, text: string, extra: object = {}) => ({ seq, id: `m${seq}`, from, text, at: '2026-12-15T10:00:00Z', ...extra })

describe('chat page', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
  })

  it('sends a message and shows the stream', async () => {
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'POST /chat/me/messages': { message: line(1, 'operator', 'hello', { by: 'sam' }) },
    })
    renderAt('/chat')
    await waitFor(() => expect(FakeEventSource.last('/chat/me/stream')).toBeTruthy())
    const es = FakeEventSource.last('/chat/me/stream')!
    act(() => es.open())
    expect(await screen.findByText('connected')).toBeInTheDocument()

    fireEvent.change(screen.getByLabelText('Message'), { target: { value: 'hello' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ text: 'hello', source: 'web_chat' }))

    act(() => es.emit('message', line(1, 'operator', 'hello', { by: 'sam' })))
    expect(await screen.findByText('The assistant is thinking…')).toBeInTheDocument()
    act(() => es.emit('message', line(2, 'persona', 'Hi Sam.', { kind: 'reply', re: 'm1' })))
    expect(await screen.findByText('Hi Sam.')).toBeInTheDocument()
    expect(screen.queryByText('The assistant is thinking…')).toBeNull()
    // A repeat after a reconnect is not shown twice.
    act(() => es.emit('message', line(2, 'persona', 'Hi Sam.', { kind: 'reply', re: 'm1' })))
    expect(screen.getAllByText('Hi Sam.')).toHaveLength(1)

    // The API channel has its own stream.
    fireEvent.click(screen.getByText('API'))
    await waitFor(() => expect(FakeEventSource.last('source=api')).toBeTruthy())
    expect(screen.queryByText('Hi Sam.')).toBeNull()
  })
})
