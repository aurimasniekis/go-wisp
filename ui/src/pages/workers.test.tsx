import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

// The real terminal is WebAssembly; a stub shows whether typing is on and types on request.
vi.mock('@/components/terminal/TerminalView', () => ({
  TerminalView: ({ onInput }: { onInput?: (d: string) => void }) => (
    <div>
      <span>{onInput ? 'typing on' : 'watch-only'}</span>
      {onInput && <button onClick={() => onInput('ls\r')}>type ls</button>}
      {onInput && <button onClick={() => onInput('rm -r ')}>type rm</button>}
      {onInput && <button onClick={() => onInput('build\r')}>type build</button>}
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

  // Sent after a lost batch, the rest of a command would reach the program without its beginning.
  it('drops what was typed after a batch that failed, says so, and types again when told', async () => {
    let fail = () => {}
    const first = new Promise((_, reject) => (fail = () => reject(new TypeError('Failed to fetch'))))
    let posted = 0
    const calls = mockApi({
      'GET /workers/w-1': worker({ taken_by: 'sam' }),
      'POST /workers/w-1/input': () => (posted++ === 0 ? first : {}),
      'GET /feedback': { items: [] },
    })
    const typed = () => calls.filter((c) => c.path === '/workers/w-1/input').map((c) => (c.body as { data: string }).data)
    const pause = () => act(() => new Promise((r) => setTimeout(r, 60))) // longer than a batch is gathered
    renderAt('/workers/w-1')
    fireEvent.click(await screen.findByRole('button', { name: 'type rm' }))
    await waitFor(() => expect(typed()).toEqual(['rm -r ']))
    fireEvent.click(screen.getByRole('button', { name: 'type build' })) // queued behind the first
    await pause()
    await act(async () => fail())
    expect(await screen.findByText(/Typing failed: Failed to fetch.*typed after it was not sent/)).toBeInTheDocument()
    expect(screen.getByText('watch-only')).toBeInTheDocument()
    await pause()
    expect(typed()).toEqual(['rm -r '])
    fireEvent.click(screen.getByRole('button', { name: 'Type again' }))
    fireEvent.click(await screen.findByRole('button', { name: 'type ls' }))
    await waitFor(() => expect(typed()).toEqual(['rm -r ', 'ls\r']))
    expect(screen.queryByText(/Typing failed/)).toBeNull()
  })

  it("says who has another person's takeover", async () => {
    mockApi({ 'GET /workers/w-1': worker({ taken_by: 'kim' }), 'GET /feedback': { items: [] } })
    renderAt('/workers/w-1')
    expect(await screen.findByText(/kim has taken the terminal over/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Take over' })).toBeNull()
    expect(screen.getByText('watch-only')).toBeInTheDocument()
  })
})
