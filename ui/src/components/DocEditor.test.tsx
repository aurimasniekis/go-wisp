import { fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

const ability = (revision: number, summary: string) => ({
  kind: 'ability', id: 'lookup', position: 0, revision, created_at: '', updated_at: '', updated_by: 'dev', doc: { id: 'lookup', summary },
})
const problem = (status: number, code: string, detail: string) =>
  Response.json({ status, title: 'x', code, detail }, { status, headers: { 'Content-Type': 'application/problem+json' } })

afterEach(() => vi.unstubAllGlobals())

async function openEditor() {
  renderAt('/abilities')
  fireEvent.click(await screen.findByRole('row', { name: 'Edit ability lookup' }))
  const summary = await screen.findByLabelText(/^Summary/)
  fireEvent.change(summary, { target: { value: 'changed' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save' }))
}

describe('configuration editor', () => {
  it('sends If-Match and lists every finding of a failed whole-setup check', async () => {
    const calls = mockApi({
      'GET /config/ability': { items: [ability(3, 'web search')] },
      'GET /feedback': { items: [] },
      'PUT /config/ability/lookup': () => problem(422, 'validation_failed', 'front: routine "r": unknown ability\nfront: settings: bad'),
    })
    await openEditor()
    expect(await screen.findByText('Not saved: the setup would not be valid')).toBeInTheDocument()
    expect(screen.getByText('front: routine "r": unknown ability')).toBeInTheDocument()
    expect(screen.getByText('front: settings: bad')).toBeInTheDocument()
    const put = calls.find((c) => c.method === 'PUT')!
    expect(put.headers.get('If-Match')).toBe('"3"')
    expect(put.body).toEqual({ doc: { id: 'lookup', summary: 'changed' } })
  })

  it('offers to reload after a conflict', async () => {
    let rev = 3
    mockApi({
      'GET /config/ability': () => ({ items: [ability(rev, rev === 3 ? 'web search' : 'saved elsewhere')] }),
      'GET /feedback': { items: [] },
      'PUT /config/ability/lookup': () => {
        rev = 4
        return problem(412, 'precondition_failed', 'ability "lookup" changed: revision 4, not 3')
      },
    })
    await openEditor()
    expect(await screen.findByText('Changed by someone else')).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: 'Load it' }))
    await vi.waitFor(() => expect((screen.getByLabelText(/^Summary/) as HTMLTextAreaElement).value).toBe('saved elsewhere'))
    expect(screen.queryByText('Changed by someone else')).toBeNull()
  })

  it('edits the same document as JSON', async () => {
    const calls = mockApi({
      'GET /config/ability': { items: [ability(3, 'web search')] },
      'GET /feedback': { items: [] },
      'PUT /config/ability/lookup': (r: { body: unknown }) => ({ ...ability(4, 'x'), doc: (r.body as { doc: unknown }).doc }),
    })
    renderAt('/abilities')
    fireEvent.click(await screen.findByRole('row', { name: 'Edit ability lookup' }))
    fireEvent.change(await screen.findByLabelText(/^Example/), { target: { value: 'find the weather' } })
    fireEvent.click(screen.getByRole('radio', { name: 'JSON' }))
    expect((screen.getByLabelText('Document') as HTMLTextAreaElement).value).toContain('find the weather')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await vi.waitFor(() => expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({ doc: { id: 'lookup', summary: 'web search', example: 'find the weather' } }))
  })

  it('edits a settings document: durations as text, empty optional fields left out', async () => {
    const brain = { kind: 'settings', id: 'brain', position: 1, revision: 2, created_at: '', updated_at: '',
      doc: { model: 'sonnet', image: 'wisp-brain', max_turns: 40, turn_timeout: 600_000_000_000 } }
    const calls = mockApi({
      'GET /config/settings': { items: [brain] },
      'GET /config/mcp_server': { items: [] },
      'GET /feedback': { items: [] },
      'PUT /config/settings/brain': (r: { body: unknown }) => ({ ...brain, revision: 3, doc: (r.body as { doc: unknown }).doc }),
    })
    renderAt('/brain-settings')
    const timeout = await screen.findByLabelText(/^Turn timeout/)
    expect((timeout as HTMLInputElement).value).toBe('10m')
    fireEvent.change(timeout, { target: { value: '15m' } })
    fireEvent.change(screen.getByLabelText(/^Max turns/), { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await vi.waitFor(() => expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({
      doc: { model: 'sonnet', image: 'wisp-brain', turn_timeout: 900_000_000_000 },
    }))
  })
})
