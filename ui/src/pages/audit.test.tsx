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

  it('says when the chain is broken', async () => {
    mockApi({ 'GET /audit': { items: [] }, 'GET /audit/verify': { ok: false, events: 9, broken_at: 4, problem: 'hash mismatch' }, 'GET /feedback': { items: [] } })
    renderAt('/audit')
    fireEvent.click(await screen.findByRole('button', { name: 'Verify the chain' }))
    expect(await screen.findByText(/At event #4: hash mismatch/)).toBeInTheDocument()
  })
})
