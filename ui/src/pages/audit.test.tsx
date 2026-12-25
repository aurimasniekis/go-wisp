import { fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const event = (seq: number, action: string, outcome: string, extra: object = {}) => ({
  seq, id: `ev-${seq}`, time: new Date().toISOString(), action, outcome, actor: { kind: 'user', id: 'acc_1', name: 'sam' },
  target: { kind: 'config', id: 'operator/me' }, via: 'api', ip: '127.0.0.1', ...extra,
})

describe('audit page', () => {
  it('lists events, filters by outcome, opens one and verifies the chain', async () => {
    const calls = mockApi({
      'GET /audit': { items: [event(2, 'api.put-resource', 'failure', { reason: 'Precondition Failed', details: { status: 412 } }), event(1, 'user.login', 'success')] },
      'GET /audit/verify': { ok: true, events: 2 },
      'GET /feedback': { items: [] },
    })
    renderAt('/audit')
    expect(await screen.findByText('api.put-resource')).toBeInTheDocument()
    expect(screen.getByText('Precondition Failed')).toBeInTheDocument()
    fireEvent.click(screen.getByText('api.put-resource'))
    expect(await screen.findByText(/"status": 412/)).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Verify the chain' }))
    expect(await screen.findByText('The chain is intact')).toBeInTheDocument()

    fireEvent.change(screen.getByLabelText('Action'), { target: { value: 'user.login' } })
    await waitFor(() => expect(calls.some((c) => c.path.startsWith('/audit?') && c.path.includes('action=user.login'))).toBe(true))
  })

  it('says with every check what the log was like before the upgrade', async () => {
    const before = { ok: false, events: 12, head_seq: 12, head_hash: 'b2xkIGhlYWQ=', at: '2026-12-25T10:00:00Z', problem: 'event 7: hash mismatch (event modified)' }
    let check: object = { ok: true, events: 13, before_upgrade: before }
    const calls = mockApi({ 'GET /audit': { items: [] }, 'GET /audit/verify': () => check, 'GET /feedback': { items: [] } })
    renderAt('/audit')
    const verify = await screen.findByRole('button', { name: 'Verify the chain' })
    for (const n of [1, 2]) {
      fireEvent.click(verify)
      await waitFor(() => expect(calls.filter((c) => c.path === '/audit/verify')).toHaveLength(n))
      expect(await screen.findByText('Before the upgrade the log was damaged')).toBeInTheDocument()
      expect(screen.getByText(/event 7: hash mismatch/)).toBeInTheDocument()
      expect(screen.getByText('b2xkIGhlYWQ=')).toBeInTheDocument()
      expect(screen.queryByText('The chain is intact')).not.toBeInTheDocument()
    }

    check = { ok: true, events: 13, before_upgrade: { ...before, ok: true, problem: undefined } }
    fireEvent.click(verify)
    expect(await screen.findByText('Before the upgrade the log was intact')).toBeInTheDocument()
    expect(screen.getByText(/Its last event was #12/)).toBeInTheDocument()
    expect(screen.queryByText('Before the upgrade the log was damaged')).not.toBeInTheDocument()
  })

  it('says when the kept old log was changed or is missing', async () => {
    const before = { ok: false, events: 12, problem: 'event 7: hash mismatch (event modified)', archive_problem: 'the table auditchain_events_v1 is missing' }
    mockApi({ 'GET /audit': { items: [] }, 'GET /audit/verify': { ok: true, events: 13, before_upgrade: before }, 'GET /feedback': { items: [] } })
    renderAt('/audit')
    fireEvent.click(await screen.findByRole('button', { name: 'Verify the chain' }))
    expect(await screen.findByText('The old log was changed or is missing')).toBeInTheDocument()
    expect(screen.getByText(/the table auditchain_events_v1 is missing/)).toBeInTheDocument()
    expect(screen.queryByText(/The old log is kept in the database/)).not.toBeInTheDocument()
  })

  it('does not call an old log changed when it could not be checked', async () => {
    const before = { ok: false, events: 12, problem: 'event 7: hash mismatch (event modified)', archive_unchecked: 'read the old events: disk I/O error' }
    mockApi({ 'GET /audit': { items: [] }, 'GET /audit/verify': { ok: true, events: 13, before_upgrade: before }, 'GET /feedback': { items: [] } })
    renderAt('/audit')
    fireEvent.click(await screen.findByRole('button', { name: 'Verify the chain' }))
    expect(await screen.findByText('The old log could not be checked')).toBeInTheDocument()
    expect(screen.getByText(/disk I\/O error/)).toBeInTheDocument()
    expect(screen.queryByText('The old log was changed or is missing')).not.toBeInTheDocument()
  })

  it('says when the chain is broken', async () => {
    mockApi({ 'GET /audit': { items: [] }, 'GET /audit/verify': { ok: false, events: 9, broken_at: 4, problem: 'hash mismatch' }, 'GET /feedback': { items: [] } })
    renderAt('/audit')
    fireEvent.click(await screen.findByRole('button', { name: 'Verify the chain' }))
    expect(await screen.findByText(/At event #4: hash mismatch/)).toBeInTheDocument()
  })
})
