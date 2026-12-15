import { fireEvent, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

const resource = (kind: string, id: string, doc: object) => ({ kind, id, doc, position: 0, revision: 1, created_at: '2026-01-01T10:00:00Z', updated_at: '2026-01-01T10:00:00Z' })

afterEach(() => vi.unstubAllGlobals())

const notes = { name: 'notes', transport: 'http', target: 'https://notes.example.com/mcp', state: 'ok', tools: ['add_note', 'list_notes'], used_by: ['brain'], latency_ms: 42, checked_at: '2026-01-01T10:00:00Z' }
const events = { name: 'events', transport: 'http', target: 'https://events.example.com/mcp', state: 'missing_secret', error: 'mcp server needs EVENTS_TOKEN in the environment', used_by: ['brain'], checked_at: '2026-01-01T10:00:00Z' }

describe('MCP server health', () => {
  it('lists every server on the Health page and tests one on request', async () => {
    const calls = mockApi({
      'GET /health': { status: 'degraded', checked_at: '2026-01-01T10:00:00Z', checks: [], changes: [] },
      'GET /health/mcp': [events, notes],
      'POST /config/mcp_server/events/check': { ...events, state: 'failed', error: 'connection refused' },
    })
    renderAt('/health')
    const table = await screen.findByRole('table', { name: 'MCP servers' })
    expect(await within(table).findByText('notes')).toBeInTheDocument()
    expect(within(table).getByText('missing secret')).toBeInTheDocument()
    expect(within(table).getByText('2')).toBeInTheDocument()
    fireEvent.click(within(table).getAllByRole('button', { name: 'Test' })[0])
    expect(await within(table).findByText('connection refused')).toBeInTheDocument()
    expect(calls.some((c) => c.method === 'POST' && c.path === '/config/mcp_server/events/check')).toBe(true)
  })
  it('shows each server health on the MCP servers page, and its tools in the editor', async () => {
    mockApi({
      'GET /config/mcp_server': { items: [resource('mcp_server', 'notes', { type: 'http', url: 'https://notes.example.com/mcp', for: ['brain'] })] },
      'GET /health/mcp': [notes],
    })
    renderAt('/mcp-servers')
    expect(await screen.findByText('ok')).toBeInTheDocument()
    fireEvent.click(screen.getByText('notes'))
    expect(await screen.findByText('list_notes')).toBeInTheDocument()
    expect(screen.getByText('Used by: brain')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Test' })).toBeInTheDocument()
    // Who may use it: checkboxes on the server.
    expect(screen.getByRole('checkbox', { name: 'Brain' })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Workers (Claude Code)' })).not.toBeChecked()
  })
})
