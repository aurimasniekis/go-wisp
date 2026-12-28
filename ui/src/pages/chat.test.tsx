import { notifications } from '@mantine/notifications'
import { onlineManager } from '@tanstack/react-query'
import { act, cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DOCK_KEY } from '@/components/chat/dock'
import { atFirstSight, FakeEventSource, held, mockApi, renderAt } from '@/test/render'

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '', updated_at: '' })
const line = (seq: number, from: string, text: string, extra: object = {}) => ({ seq, id: `m${seq}`, from, text, at: '2026-12-15T10:00:00Z', ...extra })

// Vitest keeps a spy until it is restored, into the tests that follow.
afterEach(() => vi.restoreAllMocks())

/** Stands in for XMLHttpRequest (used for upload progress); an upload is answered when the test says. */
function holdUploads() {
  const sent: { url: string; body: FormData }[] = []
  let answer = () => {}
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
    setRequestHeader() {}
    abort() { this.onabort?.() }
    send(body: FormData) {
      sent.push({ url: this.url, body })
      this.status = 201
      this.response = { id: 'f-1', operator: 'me', kind: 'photo', name: 'shot.png', mime: 'image/png', size: 2048, at: '2026-12-15T10:00:00Z' }
      answer = () => this.onload?.()
    }
  }
  vi.stubGlobal('XMLHttpRequest', FakeXHR)
  vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: () => 'blob:x', revokeObjectURL: () => {} }))
  return { sent, finishUpload: () => answer() }
}

describe('chat dock', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.clear()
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
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ text: 'hello', source: 'web_chat', key: expect.any(String) }))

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
    const { sent, finishUpload } = holdUploads()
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
    expect(await within(chat).findByRole('progressbar', { name: 'Uploading shot.png' })).toBeInTheDocument()
    expect(within(chat).getByRole('button', { name: 'Send' })).toBeDisabled()
    expect(sent[0].url).toContain('/attachments/me?source=web_chat')
    expect((sent[0].body.get('file') as File).name).toBe('shot.png')

    const clicked = atFirstSight(() => {
      if (!within(chat).queryByText('2 KB')) return false
      fireEvent.click(within(chat).getByRole('button', { name: 'Send' }))
      return true
    })
    finishUpload()
    await clicked
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ text: '', source: 'web_chat', files: ['f-1'], key: expect.any(String) }))
    await waitFor(() => expect(within(chat).queryByText('2 KB')).toBeNull())

    act(() => es.emit('message', line(1, 'operator', '', { files: [{ id: 'f-1', operator: 'me', kind: 'photo', name: 'shot.png', mime: 'image/png', size: 2048, at: '' }] })))
    const img = await within(chat).findByRole('img', { name: 'shot.png' })
    expect(img.getAttribute('src')).toContain('/attachments/me/f-1')
  })
})

describe('chat dock over restarts and reloads', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.clear()
  })

  const operators = { 'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] }, 'GET /feedback': { items: [] } }
  const reminder = (seq: number, id: string) => line(seq, 'persona', 'Water the plants.', { id, kind: 'send', for: 'telegram' })

  async function load() {
    mockApi(operators)
    renderAt('/feedback')
    await waitFor(() => expect(FakeEventSource.last('/chat/me/stream')).toBeTruthy())
    const es = FakeEventSource.last('/chat/me/stream')!
    act(() => es.open())
    return (...lines: object[]) => lines.forEach((l) => act(() => es.emit('message', l)))
  }
  const openChat = async () => {
    fireEvent.click(screen.getByRole('button', { name: /^Open the chat/ }))
    return screen.findByRole('region', { name: 'Web chat' })
  }
  const minimize = () => fireEvent.click(screen.getByRole('button', { name: 'Minimize the chat' }))
  const bubble = (name: string) => screen.findByRole('button', { name })

  it('shows new lines although the numbers started again', async () => {
    const emit = await load()
    emit(line(1, 'operator', 'a'), line(2, 'persona', 'b'), line(3, 'operator', 'c'), line(4, 'persona', 'd'))
    const chat = await openChat()
    // Wisp restarted with its clock behind: the numbers are lower than those seen.
    emit(line(1, 'operator', 'hello', { id: 'n1' }), line(2, 'persona', 'Hi.', { id: 'n2' }), reminder(3, 'n3'))
    expect(within(chat).getByText('hello')).toBeInTheDocument()
    expect(within(chat).getByText('Hi.')).toBeInTheDocument()
    expect(within(chat).getByText('Water the plants.')).toBeInTheDocument()
    minimize()
    expect(await bubble('Open the chat')).toBeInTheDocument()
    emit(line(4, 'persona', 'Later.', { id: 'n4' }))
    expect(await bubble('Open the chat, 1 new')).toBeInTheDocument()
  })

  it('shows a line it has only once, whatever its number', async () => {
    const emit = await load()
    const chat = await openChat()
    emit(reminder(10, 'r1'))
    emit(reminder(5000, 'r1'))
    expect(within(chat).getAllByText('Water the plants.')).toHaveLength(1)
  })

  it('counts a redirected result that is the first line ever', async () => {
    const emit = await load()
    emit(reminder(1, 'r1'))
    expect(await bubble('Open the chat, 1 new')).toBeInTheDocument()
  })

  it('counts on load only the redirected results this browser has not shown', async () => {
    let emit = await load()
    emit(line(1, 'persona', 'Earlier.'), reminder(2, 'r1'))
    await openChat()
    minimize()
    expect(await bubble('Open the chat')).toBeInTheDocument()

    cleanup()
    FakeEventSource.instances = []
    emit = await load()
    emit(line(1, 'persona', 'Earlier.'), reminder(2, 'r1'))
    expect(await bubble('Open the chat')).toBeInTheDocument()
    emit(reminder(3, 'r2'))
    expect(await bubble('Open the chat, 1 new')).toBeInTheDocument()
  })

  it('drops the count when another tab has shown the result', async () => {
    const emit = await load()
    emit(reminder(1, 'r1'))
    expect(await bubble('Open the chat, 1 new')).toBeInTheDocument()
    localStorage.setItem('wisp.chat.seen.me', JSON.stringify(['r1']))
    act(() => { window.dispatchEvent(new StorageEvent('storage', { key: 'wisp.chat.seen.me' })) })
    expect(await bubble('Open the chat')).toBeInTheDocument()
  })

  it('counts nothing for answers while the chat is open', async () => {
    const emit = await load()
    await openChat()
    emit(line(1, 'operator', 'hello'), line(2, 'persona', 'Hi.'), reminder(3, 'r1'))
    minimize()
    expect(await bubble('Open the chat')).toBeInTheDocument()
  })

  it('counts as before when the browser keeps nothing', async () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new DOMException('full', 'QuotaExceededError') })
    const emit = await load()
    emit(reminder(1, 'r1'))
    expect(await bubble('Open the chat')).toBeInTheDocument()
    emit(reminder(2, 'r2'))
    expect(await bubble('Open the chat, 1 new')).toBeInTheDocument()
    await openChat()
    minimize()
    expect(await bubble('Open the chat')).toBeInTheDocument()
  })

  it('has a browser that keeps things again after the test that keeps nothing', () => {
    expect(vi.isMockFunction(Storage.prototype.setItem)).toBe(false)
  })
})

// A send can be under way for a while, and another operator can be picked meanwhile.
describe('chat dock when the operator changes while a send is under way', () => {
  beforeEach(() => {
    vi.restoreAllMocks() // an earlier test's full storage would keep the window shut
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.clear()
    localStorage.setItem(DOCK_KEY, JSON.stringify({ open: true, w: 380, h: 560, source: 'web_chat' }))
  })

  async function sendHeld(body: unknown, typed = 'for alice') {
    const reply = held(body)
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'alice', { id: 'alice' }), resource('operator', 'bob', { id: 'bob' })] },
      'GET /feedback': { items: [] },
      'POST /chat/alice/messages': reply.answer,
    })
    renderAt('/feedback')
    await waitFor(() => expect(FakeEventSource.last('/chat/alice/stream')).toBeTruthy())
    const chat = await screen.findByRole('region', { name: 'Web chat' })
    const message = within(chat).getByLabelText('Message')
    fireEvent.change(message, { target: { value: typed } })
    fireEvent.click(within(chat).getByRole('button', { name: 'Send' }))
    const pick = async (id: string) => {
      fireEvent.click(within(chat).getByRole('button', { name: 'Operator' }))
      fireEvent.click(await screen.findByRole('menuitem', { name: id, hidden: true })) // jsdom has no geometry, so the menu counts as detached
      await waitFor(() => expect(within(chat).getByRole('button', { name: 'Operator' })).toHaveTextContent(id))
    }
    await pick('bob')
    const posts = () => calls.filter((c) => c.method === 'POST').map((c) => [c.path, c.body])
    return { chat, message, pick, posts, answer: reply.give }
  }
  const sentToAlice = [['/chat/alice/messages', { text: 'for alice', source: 'web_chat', key: expect.any(String) }]]

  it('sends to the operator it was written for and clears the sent text', async () => {
    const { message, posts, answer } = await sendHeld({ message: line(1, 'operator', 'for alice') })
    await answer()
    await waitFor(() => expect(message).toHaveValue(''))
    expect(posts()).toEqual(sentToAlice)
  })

  it('leaves what was typed and attached for the other operator', async () => {
    const { finishUpload } = holdUploads()
    const { chat, message, posts, answer } = await sendHeld({ message: line(1, 'operator', 'for alice') })
    fireEvent.change(message, { target: { value: 'for bob' } })
    fireEvent.paste(message, { clipboardData: { files: [new File(['png'], 'shot.png', { type: 'image/png' })] } })
    act(() => finishUpload())
    expect(await within(chat).findByText('2 KB')).toBeInTheDocument()
    await answer()
    // Bob's Send is off while alice's is on its way.
    await waitFor(() => expect(within(chat).getByRole('button', { name: 'Send' })).toBeEnabled())
    expect(posts()).toEqual(sentToAlice)
    expect(message).toHaveValue('for bob')
    expect(within(chat).getByText('2 KB')).toBeInTheDocument()
  })

  it('clears only what was sent, keeping what was typed and attached meanwhile', async () => {
    const { finishUpload } = holdUploads()
    const { chat, message, pick, answer } = await sendHeld({ message: line(1, 'operator', 'for alice') })
    await pick('alice')
    fireEvent.change(message, { target: { value: 'for alice\nand more' } })
    fireEvent.paste(message, { clipboardData: { files: [new File(['png'], 'shot.png', { type: 'image/png' })] } })
    act(() => finishUpload())
    expect(await within(chat).findByText('2 KB')).toBeInTheDocument()
    await answer()
    await waitFor(() => expect(message).toHaveValue('and more'))
    expect(within(chat).getByText('2 KB')).toBeInTheDocument()
  })

  it('clears a sent text that ended with white space', async () => {
    const { message, pick, answer } = await sendHeld({ message: line(1, 'operator', 'buy milk') }, 'buy milk ')
    await pick('alice')
    fireEvent.change(message, { target: { value: 'buy milk and bread' } })
    await answer()
    await waitFor(() => expect(message).toHaveValue('and bread'))
  })

  it('keeps a text for the other operator that starts with what was sent', async () => {
    const { chat, message, answer } = await sendHeld({ message: line(1, 'operator', 'ok') }, 'ok')
    fireEvent.change(message, { target: { value: 'ok if you come at six' } })
    await answer()
    await waitFor(() => expect(within(chat).getByRole('button', { name: 'Send' })).toBeEnabled())
    expect(message).toHaveValue('ok if you come at six')
  })

  it('notifies of a failed send when another chat is shown', async () => {
    const show = vi.spyOn(notifications, 'show')
    const { answer } = await sendHeld(Response.json({ status: 500, title: 'Internal Server Error', detail: 'alice is away' }, { status: 500 }))
    await answer()
    await waitFor(() => expect(show).toHaveBeenCalledWith(expect.objectContaining({ title: 'Chat: the message was not sent', message: 'alice is away' })))
  })

  it('shows a failed send only in its own chat', async () => {
    const { chat, pick, posts, answer } = await sendHeld(Response.json({ status: 500, title: 'Internal Server Error', detail: 'alice is away' }, { status: 500 }))
    await answer()
    await waitFor(() => expect(posts()).toEqual(sentToAlice))
    await waitFor(() => expect(within(chat).getByRole('button', { name: 'Send' })).toBeEnabled())
    expect(within(chat).queryByRole('alert')).toBeNull()
    await pick('alice')
    expect(within(chat).getByRole('alert')).toHaveTextContent('alice is away')
  })
})

describe('chat dock offline', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.clear()
    localStorage.setItem(DOCK_KEY, JSON.stringify({ open: true, w: 380, h: 560, source: 'web_chat' }))
    return () => onlineManager.setOnline(true)
  })

  it('keeps the unsent text, sends nothing by itself, and sends in the order the person does', async () => {
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'alice', { id: 'alice' })] },
      'GET /feedback': { items: [] },
      'POST /chat/alice/messages': { message: line(1, 'operator', 'first') },
    })
    renderAt('/feedback')
    const chat = await screen.findByRole('region', { name: 'Web chat' })
    const message = within(chat).getByLabelText('Message')
    const send = () => fireEvent.click(within(chat).getByRole('button', { name: 'Send' }))
    const posts = () => calls.filter((c) => c.method === 'POST').map((c) => (c.body as { text: string }).text)
    await waitFor(() => expect(FakeEventSource.last('/chat/alice/stream')).toBeTruthy())
    act(() => onlineManager.setOnline(false))
    fireEvent.change(message, { target: { value: 'first' } })
    send()
    expect(await within(chat).findByRole('alert')).toHaveTextContent('You are offline: this was not sent now')
    expect(message).toHaveValue('first')
    await act(async () => onlineManager.setOnline(true))
    expect(posts()).toEqual([])
    send()
    await waitFor(() => expect(message).toHaveValue(''))
    fireEvent.change(message, { target: { value: 'second' } })
    send()
    await waitFor(() => expect(posts()).toEqual(['first', 'second']))
  })
})

// The server takes a key once: the same message sent again after a lost answer must carry it.
describe('chat dock when a send fails', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.clear()
    localStorage.setItem(DOCK_KEY, JSON.stringify({ open: true, w: 380, h: 560, source: 'web_chat' }))
  })
  const lost = () => Promise.reject(new TypeError('Failed to fetch'))

  async function open(post: () => unknown) {
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /feedback': { items: [] },
      'POST /chat/me/messages': post,
    })
    renderAt('/feedback')
    await waitFor(() => expect(FakeEventSource.last('/chat/me/stream')).toBeTruthy())
    const chat = await screen.findByRole('region', { name: 'Web chat' })
    const message = within(chat).getByLabelText('Message')
    const type = (value: string) => fireEvent.change(message, { target: { value } })
    const posts = () => calls.filter((c) => c.method === 'POST').map((c) => c.body as { text: string; key: string })
    const send = async () => {
      const n = posts().length
      await waitFor(() => expect(within(chat).getByRole('button', { name: 'Send' })).toBeEnabled())
      fireEvent.click(within(chat).getByRole('button', { name: 'Send' }))
      await waitFor(() => expect(posts()).toHaveLength(n + 1))
    }
    return { chat, message, type, send, posts }
  }

  it('sends the same message again under the same key, and a new one under its own', async () => {
    let answered = false
    const { message, type, send, posts } = await open(() => (answered ? { message: line(1, 'operator', 'yes') } : lost()))
    type('yes')
    await send()
    await send()
    expect(posts()[1].key).toBe(posts()[0].key)
    // The box was emptied since: the same words are now another message.
    type('')
    type('yes')
    await send()
    expect(posts()[2].key).not.toBe(posts()[0].key)
    // Once an answer came, the key is done with.
    answered = true
    await send()
    await waitFor(() => expect(message).toHaveValue(''))
    type('yes')
    await send()
    expect(posts()[4].key).not.toBe(posts()[3].key)
  })

  it('keeps the key when an edit is taken back, and not for other words', async () => {
    const { type, send, posts } = await open(lost)
    type('buy milk')
    await send()
    type('buy milk ')
    await send()
    expect(posts()[1].key).toBe(posts()[0].key)
    type('buy bread')
    await send()
    expect(posts()[2].key).not.toBe(posts()[0].key)
  })

  // The operator's line, as the stream brings it, with the key it was sent under.
  const arrive = (text: string, key: string) => act(() => FakeEventSource.last('/chat/me/stream')!.emit('message', line(1, 'operator', text, { key })))

  it('clears the text and the error once the line of a failed send arrives, and sends the next anew', async () => {
    const { chat, message, type, send, posts } = await open(lost)
    type('yes')
    await send()
    await within(chat).findByRole('alert')
    arrive('yes', posts()[0].key)
    await waitFor(() => expect(message).toHaveValue(''))
    expect(within(chat).queryByRole('alert')).toBeNull()
    type('yes')
    await send()
    expect(posts()[1].key).not.toBe(posts()[0].key)
  })

  it('says nothing when the line arrived before the send failed, and sends the next anew', async () => {
    let fail = () => {}
    const { chat, message, type, send, posts } = await open(() => new Promise((_, reject) => (fail = () => reject(new TypeError('Failed to fetch')))))
    const show = vi.spyOn(notifications, 'show')
    type('yes')
    await send()
    arrive('yes', posts()[0].key)
    await act(async () => fail())
    await waitFor(() => expect(message).toHaveValue(''))
    expect(within(chat).queryByRole('alert')).toBeNull()
    expect(show).not.toHaveBeenCalled()
    type('yes')
    await send()
    expect(posts()[1].key).not.toBe(posts()[0].key)
  })

  it('keeps what was typed after the line arrived, when the resend is answered', async () => {
    const reply = held({ message: line(1, 'operator', 'yes') })
    let n = 0
    const { chat, message, type, send, posts } = await open(() => (n++ ? reply.answer() : lost()))
    type('yes')
    await send()
    await within(chat).findByRole('alert')
    await send()
    arrive('yes', posts()[1].key)
    await waitFor(() => expect(message).toHaveValue(''))
    type('yes and tomorrow too')
    await reply.give()
    await waitFor(() => expect(within(chat).getByRole('button', { name: 'Send' })).toBeEnabled())
    expect(message).toHaveValue('yes and tomorrow too')
  })

  it('keeps what was typed after the line arrived, when the send then fails', async () => {
    let fail = () => {}
    const { chat, message, type, send, posts } = await open(() => new Promise((_, reject) => (fail = () => reject(new TypeError('Failed to fetch')))))
    type('yes')
    await send()
    arrive('yes', posts()[0].key)
    type('yes and tomorrow too')
    await act(async () => fail())
    await waitFor(() => expect(within(chat).getByRole('button', { name: 'Send' })).toBeEnabled())
    expect(message).toHaveValue('yes and tomorrow too')
  })

  it('clears a failed text whose space was taken back before its line arrived', async () => {
    const { chat, message, type, send, posts } = await open(lost)
    type('yes ')
    await send()
    await within(chat).findByRole('alert')
    type('yes')
    arrive('yes', posts()[0].key)
    await waitFor(() => expect(message).toHaveValue(''))
  })

  it('says that it failed when the window was minimised meanwhile', async () => {
    const reply = held(Response.json({ status: 500, title: 'Internal Server Error', detail: 'the disk is full' }, { status: 500 }))
    const show = vi.spyOn(notifications, 'show')
    const { chat, type, send } = await open(reply.answer)
    type('hello')
    await send()
    fireEvent.click(within(chat).getByRole('button', { name: 'Minimize the chat' }))
    await reply.give()
    await waitFor(() => expect(show).toHaveBeenCalledWith(expect.objectContaining({ title: 'Chat: the message was not sent', message: 'the disk is full' })))
  })
})

// Behind a reverse proxy that answers 502 while wisp is down, the browser gives up on the stream for good.
describe('chat dock when the browser gives up on the stream', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.clear()
    vi.useFakeTimers({ shouldAdvanceTime: true })
    return () => {
      vi.useRealTimers()
      Reflect.deleteProperty(document, 'visibilityState')
    }
  })

  const handlers = {
    'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
    'GET /feedback': { items: [] },
    'GET /chat/me/messages': { messages: [] },
  }
  const streams = () => FakeEventSource.instances.filter((e) => e.url.includes('/chat/'))
  const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
  const giveUp = (es: FakeEventSource) =>
    act(() => {
      es.readyState = FakeEventSource.CLOSED
      es.onerror?.()
    })

  async function start(extra: Parameters<typeof mockApi>[0] = {}) {
    const calls = mockApi({ ...handlers, ...extra })
    renderAt('/feedback')
    await waitFor(() => expect(streams()).toHaveLength(1))
    act(() => streams()[0].open())
    fireEvent.click(await screen.findByRole('button', { name: /^Open the chat/ }))
    const chat = await screen.findByRole('region', { name: 'Web chat' })
    return { calls, chat, es: streams()[0] }
  }

  it('opens it again after the last line, and shows nothing twice', async () => {
    const { chat, es } = await start()
    act(() => es.emit('message', line(7, 'persona', 'Before.')))
    giveUp(es)
    expect(within(chat).getByText(/disconnected/)).toBeInTheDocument()
    await pass(2_000)
    expect(streams()).toHaveLength(2)
    const next = streams()[1]
    expect(next.url).toContain('source=web_chat&after=7')
    act(() => next.open())
    act(() => next.emit('message', line(7, 'persona', 'Before.')))
    act(() => next.emit('message', line(8, 'persona', 'After.')))
    expect(within(chat).getByText(/Web chat · connected/)).toBeInTheDocument()
    expect(within(chat).getAllByText('Before.')).toHaveLength(1)
    expect(within(chat).getByText('After.')).toBeInTheDocument()
  })

  it('waits longer after each failure, and starts over once connected', async () => {
    await start()
    for (const delay of [2_000, 5_000, 15_000, 30_000, 30_000]) {
      const n = streams().length
      giveUp(streams()[n - 1])
      await pass(delay - 500)
      expect(streams()).toHaveLength(n)
      await pass(500)
      expect(streams()).toHaveLength(n + 1)
    }
    act(() => streams().at(-1)!.open())
    giveUp(streams().at(-1)!)
    await pass(2_000)
    expect(streams()).toHaveLength(7)
  })

  it('stops trying after a 401', async () => {
    const { calls, es } = await start({ 'GET /chat/me/messages': () => Response.json({ status: 401, code: 'refused' }, { status: 401 }) })
    giveUp(es)
    await pass(120_000)
    expect(streams()).toHaveLength(1)
    expect(calls.filter((c) => c.path.startsWith('/chat/me/messages'))).toHaveLength(1)
  })

  it.each([
    [403, 'forbidden'],
    [404, 'not_found'],
  ])('stops and says so when the account has no access any more (%i %s)', async (status, code) => {
    const { chat, es } = await start({ 'GET /chat/me/messages': () => Response.json({ status, code }, { status, headers: { 'Content-Type': 'application/problem+json' } }) })
    giveUp(es)
    await pass(120_000)
    expect(streams()).toHaveLength(1)
    expect(within(chat).getByText(/Web chat · no access/)).toBeInTheDocument()
  })

  it('goes on trying after a 403, as a proxy with its own login can answer while wisp is down', async () => {
    const { calls, es } = await start({ 'GET /chat/me/messages': () => new Response('Forbidden', { status: 403 }) })
    giveUp(es)
    await pass(2_000)
    expect(streams()).toHaveLength(2)
    giveUp(streams()[1])
    await pass(5_000)
    expect(streams()).toHaveLength(3)
    expect(calls.filter((c) => c.path.startsWith('/chat/me/messages'))).toHaveLength(2)
  })

  it('tries again when the check never answers', async () => {
    // AbortSignal.timeout runs on its own clock, which the fake timers do not drive: a stand-in that aborts after the
    // same time on the fake clock.
    const timeout = vi.spyOn(AbortSignal, 'timeout').mockImplementation((ms) => {
      const c = new AbortController()
      setTimeout(() => c.abort(new DOMException('The operation timed out.', 'TimeoutError')), ms)
      return c.signal
    })
    // A check that hangs until its signal aborts, as fetch does.
    const check = vi.fn((req: Request) => new Promise<Response>((_, reject) => req.signal.addEventListener('abort', () => reject(req.signal.reason))))
    const { es } = await start()
    vi.stubGlobal('fetch', check)
    giveUp(es)
    await pass(2_000)
    expect(check).toHaveBeenCalledTimes(1)
    expect(timeout).toHaveBeenCalledWith(10_000)
    expect(streams()).toHaveLength(1)
    await pass(10_000)
    expect(streams()).toHaveLength(2)
    timeout.mockRestore()
  })

  it('goes on trying while the server is away', async () => {
    const { es } = await start({ 'GET /chat/me/messages': () => new Response('Bad Gateway', { status: 502 }) })
    giveUp(es)
    await pass(2_000)
    expect(streams()).toHaveLength(2)
  })

  it('opens only the new channel when it changes while waiting', async () => {
    const { chat, es } = await start()
    giveUp(es)
    fireEvent.click(within(chat).getByRole('button', { name: 'Chat options' }))
    fireEvent.click(await screen.findByText('API (what programs see)'))
    await pass(120_000)
    expect(streams().map((e) => e.url.includes('source=api'))).toEqual([false, true])
  })

  it('opens nothing after the page is left while waiting', async () => {
    const { es } = await start()
    giveUp(es)
    cleanup()
    await pass(120_000)
    expect(streams()).toHaveLength(1)
  })

  it('opens nothing when the page is left while it asks whether to try again', async () => {
    let answer = (_: Response) => {}
    const { es } = await start()
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>((r) => (answer = r))))
    giveUp(es)
    await pass(2_000)
    cleanup()
    await act(async () => answer(Response.json({ messages: [] })))
    await pass(120_000)
    expect(streams()).toHaveLength(1)
  })

  it('opens one stream when a hidden tab is shown again', async () => {
    const { es } = await start()
    const show = (state: DocumentVisibilityState) =>
      act(() => {
        Object.defineProperty(document, 'visibilityState', { configurable: true, value: state })
        document.dispatchEvent(new Event('visibilitychange'))
      })
    giveUp(es)
    show('hidden')
    await pass(5_000)
    const n = streams().length
    await pass(120_000)
    expect(streams()).toHaveLength(n)
    show('visible')
    await pass(120_000)
    expect(streams()).toHaveLength(n + 1)
  })
})

describe('chat badge', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    localStorage.clear()
  })

  const reminder = (seq: number) => line(seq, 'persona', `Reminder ${seq}.`, { kind: 'send', for: 'telegram' })

  async function load() {
    mockApi({ 'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] }, 'GET /feedback': { items: [] } })
    renderAt('/feedback')
    await waitFor(() => expect(FakeEventSource.last('/chat/me/stream')).toBeTruthy())
    return FakeEventSource.last('/chat/me/stream')!
  }
  const openAndMinimize = async () => {
    fireEvent.click(screen.getByRole('button', { name: /^Open the chat/ }))
    await screen.findByRole('region', { name: 'Web chat' })
    fireEvent.click(screen.getByRole('button', { name: 'Minimize the chat' }))
  }

  it('clears after more redirected lines than the browser keeps', async () => {
    const es = await load()
    act(() => {
      for (let i = 1; i <= 505; i++) es.emit('message', reminder(i))
    })
    await openAndMinimize()
    expect(await screen.findByRole('button', { name: 'Open the chat' })).toBeInTheDocument()
  }, 60_000)

  it('clears when the storage is too full to take another id', async () => {
    const setItem = Storage.prototype.setItem
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, k: string, v: string) {
      if (k.startsWith('wisp.chat.seen.') && v !== '[]') throw new DOMException('full', 'QuotaExceededError')
      setItem.call(this, k, v)
    })
    const es = await load()
    act(() => es.emit('message', reminder(1)))
    expect(await screen.findByRole('button', { name: 'Open the chat, 1 new' })).toBeInTheDocument()
    await openAndMinimize()
    expect(await screen.findByRole('button', { name: 'Open the chat' })).toBeInTheDocument()
  })
})
