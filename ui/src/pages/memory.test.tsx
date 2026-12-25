import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '', updated_at: '' })
const problem = (status: number, code: string, detail: string) =>
  Response.json({ status, title: 'x', code, detail }, { status, headers: { 'Content-Type': 'application/problem+json' } })
const at = new Date(Date.now() - 3_600_000).toISOString()

const ona = `---
name: Ona
description: Sam's sister
type: user
---
Ona is Sam's sister.
`

const view = {
  operator: 'me', enabled: true, revision: 'r2', dreaming: false, open: 'd2', last_dream: at,
  notes: [
    { path: 'people/ona.md', name: 'Ona', description: "Sam's sister", type: 'user' },
    { path: 'places/home.md', name: 'Home', description: 'Vilnius, Old Town', type: 'user', pinned: true },
  ],
  problems: [{ path: 'people/tom.md', kind: 'no-description' }],
}

const dream = {
  id: 'd2', created: at, status: 'open', summary: 'Ona lives in Kaunas', ops: 1, rejected: 1, findings: 1, evidence: 1, cost_usd: 0.12,
}

const detail = {
  ...dream, base: 'r2',
  accepted: [{ kind: 'update', path: 'people/ona.md', reason: 'She moved', content: ona, evidence: [{ id: 'chat:i1', quote: 'moved to Kaunas' }] }],
  refused: [{ op: { kind: 'create', path: 'people/tom.md', reason: 'made up', evidence: [{ id: 'chat:nope' }] }, reason: 'cites unknown evidence "chat:nope"' }],
  found: [{ kind: 'question', text: 'Is Tom a friend or a colleague?' }],
  learned: [{ id: 'chat:i1', kind: 'operator', at, text: 'The operator said: Ona moved to Kaunas.', conversation: 'c1' }],
  feedback: [],
}

describe('memory page', () => {
  it('shows the notes, a note, the history and a dream to review', async () => {
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /memory/me': view,
      'GET /memory/me/note': { path: 'people/ona.md', text: ona, revision: 'r2' },
      'GET /memory/me/log': { items: [{ revision: 'r2', parent: 'r1', author: 'dreamer', reason: 'Ona moved', at, changes: [
        { path: 'people/ona.md', op: 'modify', before: ona, after: ona.replace('sister.', 'sister. She lives in Kaunas.') }] }] },
      'GET /memory/me/dreams': { items: [dream] },
      'GET /memory/me/dreams/d2': detail,
      'POST /memory/me/dreams/d2/accept': { ...detail, status: 'merged' },
      'POST /memory/me/undo': {},
    })
    const router = renderAt('/memory')

    // Notes by folder, pinned marked, problems listed; a dream waits for review.
    expect(await screen.findByText('Ona')).toBeInTheDocument()
    expect(screen.getByText('people')).toBeInTheDocument()
    expect(screen.getByLabelText('pinned')).toBeInTheDocument()
    expect(screen.getByText(/no-description/)).toBeInTheDocument()
    expect(screen.getByText('A dream waits for review')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Dream now/ })).toBeDisabled()

    // A note opens with its file.
    fireEvent.click(screen.getByText('Ona'))
    expect(await screen.findByLabelText('The note people/ona.md')).toHaveTextContent('Ona is Sam')
    expect(router.state.location.search).toMatchObject({ note: 'people/ona.md' })

    // The history shows who changed what, with the diff, and undoes a change.
    fireEvent.click(screen.getByRole('tab', { name: 'History' }))
    expect(await screen.findByText('by a dream')).toBeInTheDocument()
    expect(screen.getByText('She lives in Kaunas.', { exact: false })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/memory/me/undo')).toBe(true))
    expect(calls.find((c) => c.path === '/memory/me/undo')?.body).toEqual({ revision: 'r2' })

    // The dream: its change with the quote it rests on, the refused one, a finding, what it learned from; accept it.
    fireEvent.click(screen.getByRole('tab', { name: /Dreams/ }))
    expect(await screen.findByText('She moved')).toBeInTheDocument()
    expect(screen.getByText('moved to Kaunas')).toBeInTheDocument()
    expect(screen.getByText(/Refused: cites unknown evidence/)).toBeInTheDocument()
    expect(screen.getByText('Is Tom a friend or a colleague?')).toBeInTheDocument()
    expect(screen.getByText('The operator said: Ona moved to Kaunas.')).toBeInTheDocument()
    fireEvent.change(screen.getByPlaceholderText(/why, or what to do differently/), { target: { value: 'fine' } })
    fireEvent.click(screen.getByRole('button', { name: 'Accept 1 change' }))
    await waitFor(() => expect(calls.find((c) => c.path === '/memory/me/dreams/d2/accept')?.body).toEqual({ text: 'fine' }))
  })

  it('keeps an edit of a note that changed meanwhile, and loads the current version when asked', async () => {
    let current = { path: 'people/ona.md', text: ona, revision: 'r2' }
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /memory/me': view,
      'GET /memory/me/note': () => current,
      'POST /memory/me/note': ({ body }) => (body as { base: string }).base === current.revision
        ? {}
        : problem(412, 'precondition_failed', 'people/ona.md changed in the meantime'),
    })
    const saves = () => calls.filter((c) => c.method === 'POST' && c.path === '/memory/me/note').map((c) => c.body)
    renderAt('/memory?note=people/ona.md')
    await screen.findByLabelText('The note people/ona.md')
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    const mine = ona + 'Mine.\n'
    fireEvent.change(await screen.findByLabelText('Note'), { target: { value: mine } })

    current = { path: 'people/ona.md', text: ona + 'Theirs.\n', revision: 'r3' }
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Changed by someone else')).toBeInTheDocument()
    expect(screen.getByLabelText('Note')).toHaveValue(mine)

    // The note was read again after the failure: saving once more must not pass for an edit of the new version.
    await waitFor(() => expect(calls.filter((c) => c.method === 'GET' && c.path.startsWith('/memory/me/note?')).length).toBeGreaterThan(1))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saves()).toHaveLength(2))
    expect(saves()).toEqual([0, 1].map(() => ({ path: 'people/ona.md', text: mine, base: 'r2' })))
    expect(await screen.findByText('Changed by someone else')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(screen.getByLabelText('Note')).toHaveValue(current.text))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saves()).toHaveLength(3))
    expect(saves()[2]).toEqual({ path: 'people/ona.md', text: current.text, base: 'r3' })
  })

  it('never replaces a note with a new one', async () => {
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /memory/me': view,
      'POST /memory/me/note': problem(412, 'precondition_failed', 'there is already a note people/tom.md'),
    })
    renderAt('/memory')
    fireEvent.click(await screen.findByRole('button', { name: 'New note' }))
    fireEvent.change(await screen.findByLabelText('Path'), { target: { value: 'people/tom.md' } })
    fireEvent.change(screen.getByLabelText('Note'), { target: { value: ona } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('there is already a note people/tom.md')).toBeInTheDocument()
    expect(screen.queryByText('Changed by someone else')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Note')).toHaveValue(ona)
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ path: 'people/tom.md', text: ona, create: true })
  })

  it('deletes the version that was on screen when the dialog opened', async () => {
    let current = { path: 'people/ona.md', text: ona, revision: 'r2' }
    const calls = mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /memory/me': view,
      'GET /memory/me/note': () => current,
      'POST /memory/me/note': problem(412, 'precondition_failed', 'people/ona.md changed in the meantime'),
    })
    const reads = () => calls.filter((c) => c.method === 'GET' && c.path.startsWith('/memory/me/note?')).length
    const router = renderAt('/memory?note=people/ona.md')
    await screen.findByLabelText('The note people/ona.md')
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = await screen.findByRole('dialog')

    // The note loads again behind the dialog, with someone else's change.
    current = { path: 'people/ona.md', text: ona + 'Theirs.\n', revision: 'r3' }
    void router.options.context.queryClient.invalidateQueries()
    await waitFor(() => expect(reads()).toBeGreaterThan(1))
    await waitFor(() => expect(document.body).toHaveTextContent('Theirs.'))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ path: 'people/ona.md', delete: true, base: 'r2' }))
    expect(await screen.findByText('people/ona.md changed in the meantime')).toBeInTheDocument()
  })

  it('says when memory is off', async () => {
    mockApi({
      'GET /config/operator': { items: [resource('operator', 'me', { id: 'me' })] },
      'GET /memory/me': { operator: 'me', enabled: false, dreaming: false, notes: [], problems: [] },
    })
    renderAt('/memory')
    expect(await screen.findByText('Memory is off')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Settings → Memory' })).toHaveAttribute('href', '/settings?doc=memory')
    expect(screen.getByText('Nothing remembered yet.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Dream now/ })).toBeDisabled()
  })
})
