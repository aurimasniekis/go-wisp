import { fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const session = {
  thread: 'th-1', purpose: 'remind about the parcel', origin: 'front', started: new Date().toISOString(), state: 'idle',
  turns: 2, notes: 1, cost_usd: 0.05, subs: [], watches: [{ id: 'w1', name: 'home.away', cond: '== true', once: true, note: 'remind' }], timers: [],
}

describe('brain page', () => {
  it('shows live sessions with their holds, wakes one, and lists the history', async () => {
    const calls = mockApi({
      'GET /brain/live': { items: [{ operator: 'me', running: true, model: 'sonnet', sessions: [session],
        pulse: { subject: 'evt.home.>', connected: true, events: 12, states: 1, last_read: new Date().toISOString(), publishing: true, published: 7, dropped: 1, publish_error: 'evt.wisp.x: permissions violation' },
        world: { fields: ['place'], direct: { activity: 'idle' }, computed: { place: 'office' }, problems: { },
          states: [{ name: 'me.location', value: { place: 'work_kaunas' }, active: true, since: new Date().toISOString() }],
          events: [{ subject: 'evt.home.door.opened', at: new Date().toISOString(), data: { door: 'front' } }] } }] },
      'GET /brain/sessions': {
        items: [{ thread: 'th-0', operator: 'me', conversation: 'c-1', playground: false, purpose: 'morning brief', origin: 'routine', routine: 'morning',
          started_at: new Date().toISOString(), ended_at: new Date().toISOString(), summary: 'sent', turns: 3, cost_usd: 0.1, problems: 1 }],
      },
      'POST /brain/wake': {},
      'GET /feedback': { items: [] },
    })
    renderAt('/brain')
    fireEvent.click(await screen.findByText('remind about the parcel'))
    expect(screen.getByText('Pulse connected')).toBeInTheDocument()
    expect(screen.getByText(/12 events · 1 state change/)).toBeInTheDocument()
    expect(screen.getByText(/published 7 · 1 dropped/)).toBeInTheDocument()
    fireEvent.click(screen.getByText('States, events and status'))
    expect(await screen.findByText('states["me.location"]')).toBeInTheDocument()
    expect(screen.getByText('{"place":"work_kaunas"}')).toBeInTheDocument()
    expect(screen.getByText('events["evt.home.door.opened"].data')).toBeInTheDocument()
    expect(screen.getByText('office')).toBeInTheDocument()
    expect(screen.getByText('from a rule')).toBeInTheDocument()
    expect(await screen.findByText('watch home.away == true (once): remind')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'morning brief' })).toHaveAttribute('href', '/conversations/c-1')
    expect(screen.getByText('1 problem')).toBeInTheDocument()
    expect(calls.find((c) => c.path.startsWith('/brain/sessions'))?.path).toContain('playground=false')

    fireEvent.change(screen.getByLabelText('Wake text'), { target: { value: 'the parcel arrived' } })
    fireEvent.click(screen.getByRole('button', { name: 'Wake' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ operator: 'me', text: 'the parcel arrived' }))
  })

  it('says when no live assistants run', async () => {
    mockApi({ 'GET /brain/live': { items: [] }, 'GET /brain/sessions': { items: [] }, 'GET /feedback': { items: [] } })
    renderAt('/brain')
    expect(await screen.findByText(/No live assistants are running/)).toBeInTheDocument()
    expect(await screen.findByText('No brain sessions yet.')).toBeInTheDocument()
  })
})
