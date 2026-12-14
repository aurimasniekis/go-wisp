import { fireEvent, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

// The real terminal is WebAssembly; a stub shows whether typing is on and types on request.
vi.mock('@/components/terminal/TerminalView', () => ({
  TerminalView: ({ onInput }: { onInput?: (d: string) => void }) => (
    <div>
      <span>{onInput ? 'typing on' : 'watch-only'}</span>
      {onInput && <button onClick={() => onInput('ls\r')}>type ls</button>}
    </div>
  ),
}))

const worker = (extra: object = {}) => ({
  id: 'w-1', operator: 'me', thread: 't-1', goal: 'fix the build', dir: '/data/work/t-1/w-1', started: new Date().toISOString(), phase: 'idle', turn: 1, ...extra,
})

describe('worker page', () => {
  it('takes the terminal over, types, and hands it back', async () => {
    let w = worker()
    const calls = mockApi({
      'GET /workers/w-1': () => w,
      'POST /workers/w-1/takeover': () => (w = worker({ taken_by: 'sam' })),
      'POST /workers/w-1/input': {},
      'POST /workers/w-1/handback': () => (w = worker()),
      'GET /feedback': { items: [] },
    })
    renderAt('/workers/w-1')
    expect(await screen.findByText('watch-only')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Take over' }))
    fireEvent.click(await screen.findByRole('button', { name: 'type ls' }))
    await waitFor(() => expect(calls.find((c) => c.path === '/workers/w-1/input')?.body).toEqual({ data: 'ls\r' }))
    fireEvent.click(screen.getByRole('button', { name: 'Hand back to the brain' }))
    expect(await screen.findByText('watch-only')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Take over' })).toBeInTheDocument()
  })

  it("says who has another person's takeover", async () => {
    mockApi({ 'GET /workers/w-1': worker({ taken_by: 'kim' }), 'GET /feedback': { items: [] } })
    renderAt('/workers/w-1')
    expect(await screen.findByText(/kim has taken the terminal over/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Take over' })).toBeNull()
    expect(screen.getByText('watch-only')).toBeInTheDocument()
  })
})
