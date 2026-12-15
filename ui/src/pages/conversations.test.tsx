import { screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const item = (id: string, type: string, extra: object = {}) => ({ id, ts: '2026-01-01T10:00:00Z', trace: 'me', actor: { kind: 'front' }, type, ...extra })
const summary = { first: 'Is it raining?', items: 4, turns: 1, sessions: 0, cost_usd: 0.001, problems: 1 }
const conv = { id: 'C1', operator: 'me', origin: 'operator', source: 'web_chat', started_at: '2026-01-01T10:00:00Z', last_at: '2026-01-01T10:00:01Z', live: false, playground: false, summary }
const thread = (id: string, itemId: string | undefined, body: string) => ({
  id, conversation: 'C1', item: itemId, author: 'dev', body, labels: ['tone'], rating: 'bad', state: 'open', revision: 1, created_at: '2026-01-01T10:05:00Z', updated_at: '',
  replies: [{ id: `${id}r`, conversation: 'C1', parent: id, author: 'dev', body: `reply to ${body}`, labels: [], state: 'open', revision: 1, created_at: '', updated_at: '' }],
})

describe('conversation page', () => {
  it('shows the turn with the message and the delivery, and feedback threads in place', async () => {
    mockApi({
      'GET /conversations/C1': {
        ...conv, more: false, feedback_items: [],
        items: [
          item('I1', 'operator.message', { span: 'S', source: 'web_chat', actor: { kind: 'operator' }, data: { text: 'Is it raining?' } }),
          item('I2', 'front.turn', { span: 'S', data: { envelope: '<msgs/>' } }),
          item('I3', 'front.block', { span: 'S', source: 'web_chat', data: { kind: 'reply', target: 'web_chat', text: 'No, dry all day.' } }),
          item('I4', 'front.problem', { span: 'S', data: { problem: 'something broke' } }),
        ],
      },
      'GET /feedback': { items: [thread('F1', 'I3', 'too terse'), thread('F2', undefined, 'overall fine')] },
    })
    renderAt('/conversations/C1')
    expect(await screen.findByText('No, dry all day.')).toBeInTheDocument()
    expect(screen.getAllByText('Is it raining?').length).toBeGreaterThan(0)
    expect(screen.getByText('something broke')).toBeInTheDocument()
    // Item feedback sits under its item; conversation feedback in the side panel.
    const delivered = document.getElementById('item-I3')!
    expect(within(delivered).getByText('too terse')).toBeInTheDocument()
    expect(within(delivered).getByText('reply to too terse')).toBeInTheDocument()
    expect(screen.getByText('overall fine')).toBeInTheDocument()
  })

  it('shows the files a message names and a delivery carries', async () => {
    mockApi({
      'GET /conversations/C1': {
        ...conv, more: false, feedback_items: [],
        items: [
          item('I1', 'operator.message', { span: 'S', source: 'telegram_chat', actor: { kind: 'operator' }, data: { text: 'what is this?\n[photo f-01abc: shot.png, 120 KB]' } }),
          item('I2', 'front.turn', { span: 'S', data: { envelope: '<msgs/>' } }),
          item('I3', 'front.block', { span: 'S', source: 'telegram_chat', data: { kind: 'send', target: 'telegram_chat', text: "Here's the report.",
            files: [{ id: 'f-02def', kind: 'document', name: 'report.pdf', mime: 'application/pdf', size: 9000 }] } }),
        ],
      },
      'GET /feedback': { items: [] },
    })
    renderAt('/conversations/C1')
    expect(await screen.findByText("Here's the report.")).toBeInTheDocument()
    expect(screen.getAllByText('what is this?').length).toBeGreaterThan(0)
    expect(screen.getByRole('img', { name: 'shot.png' }).getAttribute('src')).toContain('/attachments/me/f-01abc')
    expect(screen.getByRole('link', { name: 'report.pdf' }).getAttribute('href')).toContain('/attachments/me/f-02def')
    expect(screen.queryByText(/\[photo f-01abc/)).toBeNull()
  })

  it('follows an open conversation live, and stops when it ends', async () => {
    const asked = item('I1', 'operator.message', { span: 'S', source: 'web_chat', actor: { kind: 'operator' }, data: { text: 'Is it raining?' } })
    const reply = item('I2', 'front.block', { span: 'S', source: 'web_chat', data: { kind: 'reply', target: 'web_chat', text: 'Dry all day.' } })
    let gets = 0
    const calls = mockApi({
      'GET /conversations/C1': () => {
        const done = ++gets > 1
        return { ...conv, ...(done ? { ended_at: '2026-01-01T10:05:00Z' } : {}), more: false, feedback_items: [], sessions: [], items: done ? [asked, reply] : [asked] }
      },
      'GET /feedback': { items: [] },
    })
    renderAt('/conversations/C1')
    expect(await screen.findByText('Live')).toBeInTheDocument()
    expect(await screen.findByText('Dry all day.', {}, { timeout: 6000 })).toBeInTheDocument()
    expect(screen.queryByText('Live')).not.toBeInTheDocument()
    const n = calls.filter((c) => c.path.startsWith('/conversations/C1')).length
    await new Promise((r) => setTimeout(r, 3500))
    expect(calls.filter((c) => c.path.startsWith('/conversations/C1')).length).toBe(n)
  }, 15_000)

  it('lists conversations with their filters from the URL', async () => {
    const calls = mockApi({ 'GET /conversations': { items: [{ ...conv, feedback: 2 }] }, 'GET /config/operator': { items: [] }, 'GET /config/source': { items: [] }, 'GET /feedback': { items: [] } })
    renderAt('/conversations?problems=true&state=open')
    expect(await screen.findByText('Is it raining?')).toBeInTheDocument()
    const list = calls.find((c) => c.path.startsWith('/conversations?'))!
    expect(list.path).toContain('problems=true')
    expect(list.path).toContain('state=open')
  })
})
