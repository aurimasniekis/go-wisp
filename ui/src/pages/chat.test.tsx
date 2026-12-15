import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { DOCK_KEY } from '@/components/chat/ChatDock'
import { FakeEventSource, mockApi, renderAt } from '@/test/render'

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '', updated_at: '' })
const line = (seq: number, from: string, text: string, extra: object = {}) => ({ seq, id: `m${seq}`, from, text, at: '2026-12-15T10:00:00Z', ...extra })

describe('chat dock', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.removeItem(DOCK_KEY)
  })

  it('counts answers while closed, opens on any page, sends and shows the stream', async () => {
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /feedback': { items: [] },
      'POST /chat/me/messages': { message: line(1, 'operator', 'hello', { by: 'sam' }) },
    })
    renderAt('/feedback')
    await waitFor(() => expect(FakeEventSource.last('/chat/me/stream')).toBeTruthy())
    const es = FakeEventSource.last('/chat/me/stream')!
    act(() => es.open())
    // What the stream sends first counts as read; a later answer counts on the bubble.
    act(() => es.emit('message', line(1, 'persona', 'Earlier.')))
    act(() => es.emit('message', line(2, 'persona', 'A note for you.', { kind: 'send' })))
    expect(await screen.findByRole('button', { name: 'Open the chat, 1 new' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Open the chat, 1 new' }))
    const chat = await screen.findByRole('region', { name: 'Web chat' })
    expect(within(chat).getByText('A note for you.')).toBeInTheDocument()
    expect(within(chat).getByText(/Web chat · connected/)).toBeInTheDocument()

    fireEvent.change(within(chat).getByLabelText('Message'), { target: { value: 'hello' } })
    fireEvent.click(within(chat).getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ text: 'hello', source: 'web_chat' }))

    act(() => es.emit('message', line(3, 'operator', 'hello', { by: 'sam' })))
    expect(await within(chat).findByLabelText('The assistant is thinking…')).toBeInTheDocument()
    act(() => es.emit('message', line(4, 'persona', 'Hi Sam.', { kind: 'reply', re: 'm3' })))
    expect(await within(chat).findByText('Hi Sam.')).toBeInTheDocument()
    expect(within(chat).queryByLabelText('The assistant is thinking…')).toBeNull()
    // A repeat after a reconnect is not shown twice.
    act(() => es.emit('message', line(4, 'persona', 'Hi Sam.', { kind: 'reply', re: 'm3' })))
    expect(within(chat).getAllByText('Hi Sam.')).toHaveLength(1)

    // The API channel has its own stream.
    fireEvent.click(within(chat).getByRole('button', { name: 'Chat options' }))
    fireEvent.click(await screen.findByText('API (what programs see)'))
    await waitFor(() => expect(FakeEventSource.last('source=api')).toBeTruthy())
    expect(within(chat).queryByText('Hi Sam.')).toBeNull()

    // Minimized, it is a bubble again; the window remembers it was closed.
    fireEvent.click(within(chat).getByRole('button', { name: 'Minimize the chat' }))
    expect(await screen.findByRole('button', { name: 'Open the chat' })).toBeInTheDocument()
    expect(JSON.parse(localStorage.getItem(DOCK_KEY)!)).toMatchObject({ open: false, source: 'api' })
  })

  it('opens from an old /chat link', async () => {
    mockApi({ 'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] }, 'GET /overview': {} })
    renderAt('/chat')
    expect(await screen.findByRole('region', { name: 'Web chat' })).toBeInTheDocument()
  })

  it('sends pasted files with the message and shows the files', async () => {
    // XMLHttpRequest (for upload progress), answered at once.
    const sent: { url: string; body: FormData }[] = []
    class FakeXHR {
      upload = { onprogress: null as ((e: ProgressEvent) => void) | null }
      status = 0
      response: unknown = null
      responseType = ''
      url = ''
      onload: (() => void) | null = null
      onerror: (() => void) | null = null
      onabort: (() => void) | null = null
      open(_m: string, url: string) { this.url = url }
      abort() { this.onabort?.() }
      send(body: FormData) {
        sent.push({ url: this.url, body })
        this.status = 201
        this.response = { id: 'f-1', operator: 'me', kind: 'photo', name: 'shot.png', mime: 'image/png', size: 2048, at: '2026-12-15T10:00:00Z' }
        queueMicrotask(() => this.onload?.())
      }
    }
    vi.stubGlobal('XMLHttpRequest', FakeXHR)
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: () => 'blob:x', revokeObjectURL: () => {} }))
    localStorage.setItem(DOCK_KEY, JSON.stringify({ open: true, w: 380, h: 560, source: 'web_chat' }))
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /feedback': { items: [] },
      'POST /chat/me/messages': { message: line(1, 'operator', '', { files: [{ id: 'f-1', operator: 'me', kind: 'photo', name: 'shot.png', mime: 'image/png', size: 2048, at: '' }] }) },
    })
    renderAt('/feedback')
    await waitFor(() => expect(FakeEventSource.last('/chat/me/stream')).toBeTruthy())
    const es = FakeEventSource.last('/chat/me/stream')!
    act(() => es.open())
    const chat = await screen.findByRole('region', { name: 'Web chat' })

    const file = new File(['png'], 'shot.png', { type: 'image/png' })
    fireEvent.paste(within(chat).getByLabelText('Message'), { clipboardData: { files: [file] } })
    expect(await within(chat).findByText('2 KB')).toBeInTheDocument()
    expect(sent[0].url).toContain('/attachments/me?source=web_chat')
    expect((sent[0].body.get('file') as File).name).toBe('shot.png')

    fireEvent.click(within(chat).getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ text: '', source: 'web_chat', files: ['f-1'] }))
    await waitFor(() => expect(within(chat).queryByText('2 KB')).toBeNull())

    act(() => es.emit('message', line(1, 'operator', '', { files: [{ id: 'f-1', operator: 'me', kind: 'photo', name: 'shot.png', mime: 'image/png', size: 2048, at: '' }] })))
    const img = await within(chat).findByRole('img', { name: 'shot.png' })
    expect(img.getAttribute('src')).toContain('/attachments/me/f-1')
  })
})
