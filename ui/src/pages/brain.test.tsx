import { fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const now = Date.now()
const iso = (ms: number) => new Date(ms).toISOString()

const session = {
  thread: 'th-1', purpose: 'remind about the parcel', origin: 'front', started: iso(now), state: 'waiting',
  turns: 2, notes: 1, cost_usd: 0.05, subs: [], watches: [{ id: 'w1', name: 'home.away', cond: '== true', once: true, note: 'remind' }],
  timers: [{ id: 't1', at: iso(now + 60 * 60_000), note: 'call mom at seven' }],
}

const stats = {
  since: iso(now - 86_400_000), sessions: 3, by_origin: { front: 2, routine: 1 }, wakes: { front: 2, schedule: 1 },
  turns: 5, turn_errors: 1, cost_usd: 0.42, turn_avg_ms: 3200, turn_max_ms: 9000,
  tools: [{ name: 'mcp__Orbit__find_items', calls: 4, errors: 1, avg_ms: 150, max_ms: 400 }],
  notes: 2, workers: 0, problems: 1, advice: 1,
  recent: [{ id: 'p1', at: iso(now), operator: 'me', thread: 'th-1', type: 'brain.problem', text: 'finish refused: say something first' }],
  hours: [{ hour: iso(now), turns: 5, cost_usd: 0.42, problems: 1 }],
}

const row = {
  thread: 'th-0', operator: 'me', conversation: 'c-1', playground: false, purpose: 'morning brief', origin: 'routine', routine: 'morning',
  started_at: iso(now), ended_at: iso(now), last_at: iso(now), summary: 'sent', turns: 3, cost_usd: 0.1, problems: 1,
  tools: 6, tool_errors: 2, notes: 1, workers: 0, turn_ms: 12000, outcome: 'done',
}

describe('brain page', () => {
  it('shows the numbers, what is scheduled, open sessions, tools and the sessions', async () => {
    const calls = mockApi({
      'GET /brain/live': { items: [{ operator: 'me', running: true, model: 'sonnet', sessions: [session],
        routines: [{ id: 'morning', description: 'the morning brief', cron: '30 7 * * *', next: iso(now + 2 * 60 * 60_000) },
          { id: 'door', description: 'door opened', subject: 'evt.home.door.opened' }],
        pulse: { subject: 'evt.home.>', connected: true, events: 12, states: 1, last_read: iso(now), publishing: true, published: 7, dropped: 1, publish_error: 'evt.wisp.x: permissions violation' },
        world: { fields: ['place'], direct: { activity: 'idle' }, computed: { place: 'office' }, problems: { },
          states: [{ name: 'me.location', value: { place: 'work_kaunas' }, active: true, since: iso(now) }],
          events: [{ subject: 'evt.home.door.opened', at: iso(now), data: { door: 'front' } }] } }] },
      'GET /brain/stats': stats,
      'GET /brain/sessions': { items: [row] },
      'POST /brain/wake': {},
    })
    renderAt('/brain')
    // Scheduled: the session's timer and the routine's next run, with what waits on events and states.
    expect(await screen.findByText('call mom at seven')).toBeInTheDocument()
    expect(screen.getByText('the morning brief')).toBeInTheDocument()
    expect(screen.getByText('30 7 * * *')).toBeInTheDocument()
    expect(screen.getByText('home.away == true (once)')).toBeInTheDocument()
    expect(screen.getByText(/Routines on events and states: door \(evt.home.door.opened\)/)).toBeInTheDocument()
    // Open sessions link to their page.
    expect(screen.getAllByRole('link', { name: 'remind about the parcel' })[0]).toHaveAttribute('href', '/brain/sessions/th-1')
    // Stats: tiles, triggers, tools, recent problems.
    expect(await screen.findAllByText('1 failed')).toHaveLength(2)
    expect(screen.getByText('2 front · 1 routine')).toBeInTheDocument()
    expect(screen.getByText('schedule · 1')).toBeInTheDocument()
    expect(screen.getByText('Orbit · find_items')).toBeInTheDocument()
    expect(screen.getByText('finish refused: say something first')).toBeInTheDocument()
    // The sessions table.
    expect(await screen.findByRole('link', { name: 'morning brief' })).toHaveAttribute('href', '/brain/sessions/th-0')
    expect(screen.getByText('(2 failed)')).toBeInTheDocument()
    expect(calls.find((c) => c.path.startsWith('/brain/sessions'))?.path).toContain('playground=false')
    fireEvent.click(screen.getByLabelText('With problems'))
    await waitFor(() => expect(calls.filter((c) => c.path.startsWith('/brain/sessions')).at(-1)?.path).toContain('problems=true'))
    fireEvent.click(screen.getByText('7 days'))
    await waitFor(() => expect(calls.filter((c) => c.path.startsWith('/brain/stats')).at(-1)?.path).toContain('hours=168'))

    // The operator's brain: Pulse, world and the wake form.
    expect(screen.getByText('Pulse connected')).toBeInTheDocument()
    expect(screen.getByText(/published 7 · 1 dropped/)).toBeInTheDocument()
    fireEvent.click(screen.getByText('States, events and status'))
    expect(await screen.findByText('states["me.location"]')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Wake text'), { target: { value: 'the parcel arrived' } })
    fireEvent.click(screen.getByRole('button', { name: 'Wake' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ operator: 'me', text: 'the parcel arrived' }))
  })

  it('says when no live assistants run', async () => {
    mockApi({ 'GET /brain/live': { items: [] }, 'GET /brain/stats': { ...stats, sessions: 0, by_origin: {}, wakes: {}, tools: [], recent: [], hours: [] }, 'GET /brain/sessions': { items: [] } })
    renderAt('/brain')
    expect(await screen.findByText(/No live assistants are running/)).toBeInTheDocument()
    expect(await screen.findByText('No brain sessions yet.')).toBeInTheDocument()
    expect(screen.getByText(/Nothing scheduled/)).toBeInTheDocument()
    expect(screen.getByText('No tool calls in this period.')).toBeInTheDocument()
  })
})

const item = (id: string, type: string, ts: number, data: Record<string, unknown>, span = 'sp1') =>
  ({ id, ts: iso(ts), trace: 'me', type, thread: 'th-1', span, conversation: 'c-1', actor: { kind: 'brain' }, data })

describe('brain session page', () => {
  it('shows the steps with their times, the holds and the tools', async () => {
    const t0 = now - 60_000
    mockApi({
      'GET /brain/sessions/th-1': {
        session: { ...row, thread: 'th-1', purpose: 'remind about the parcel', origin: 'front', routine: undefined, started_at: iso(t0), ended_at: undefined, last_at: iso(t0 + 9000), tools: 2, tool_errors: 1 },
        items: [
          item('i1', 'brain.session', t0, { purpose: 'remind about the parcel', origin: 'front' }, ''),
          item('i2', 'brain.wake', t0 + 100, { origin: 'front', text: 'remind me when I leave' }, ''),
          item('i3', 'brain.turn', t0 + 200, { wakes: 1 }),
          // Written when the turn ended, run when their at says.
          item('i4', 'brain.tool_call', t0 + 9000, { name: 'mcp__brain__watch_state', input: {}, output: 'w1', at: iso(t0 + 1000), duration_ms: 42 }),
          item('i5', 'brain.tool_call', t0 + 9000, { name: 'mcp__Orbit__find_items', input: {}, output: 'boom', is_error: true, at: iso(t0 + 2000), duration_ms: 1500 }),
          item('i6', 'brain.turn_end', t0 + 9000, { error: '', result: { cost_usd: 0.02, duration: 8.8e9 } }),
        ],
        live: session,
      },
      'GET /feedback': { items: [] },
    })
    renderAt('/brain/sessions/th-1')
    expect(await screen.findByRole('heading', { name: 'Steps' })).toBeInTheDocument()
    expect(screen.getAllByText('remind about the parcel').length).toBeGreaterThan(0)
    expect(screen.getAllByText('42 ms')).toHaveLength(2) // the step and the tools card
    expect(screen.getAllByText('1.5 s')).toHaveLength(2)
    expect(screen.getByText('8.8 s')).toBeInTheDocument()
    expect(screen.getByText('+1.0 s')).toBeInTheDocument()
    expect(screen.getByText('1 failed')).toBeInTheDocument()
    // Holds of the running session.
    expect(screen.getByText(/call mom at seven/)).toBeInTheDocument()
    expect(screen.getByText('home.away == true')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Its conversation' })).toHaveAttribute('href', '/conversations/c-1')
    // A step opens to its record; the turns view shows the full card.
    fireEvent.click(screen.getByText('remind me when I leave'))
    fireEvent.click(screen.getByText('Turns in full'))
    expect(await screen.findByText('Turn 1')).toBeInTheDocument()
    expect(screen.getByText(/Envelope · 0 wakes/)).toBeInTheDocument()
    // The failed tool call opens on its own, with its input and output.
    expect(screen.getByText('Error')).toBeInTheDocument()
    expect(screen.getAllByText('boom').length).toBeGreaterThan(0)
  })
})
