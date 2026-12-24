import { MantineProvider } from '@mantine/core'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeEventSource, mockApi } from '@/test/render'
import { TerminalView } from './TerminalView'

// The real terminal is WebAssembly. This one keeps what is written and, as ghostty-web does, answers a cursor position
// query (ESC [6n) through onData.
const fake = vi.hoisted(() => ({ text: '', answers: '', typed: new Set<(d: string) => void>() }))
vi.mock('./ghostty', () => {
  const type = (d: string) => fake.typed.forEach((fn) => fn(d))
  return {
    createTerminal: async () => ({
      options: {},
      // As ghostty-web, at most 256 bytes of answers come out with each write.
      write(data: Uint8Array | string) {
        const s = typeof data === 'string' ? data : new TextDecoder().decode(data)
        fake.text += s.replaceAll('\0', '')
        fake.answers += '\x1b[1;1R'.repeat(s.split('\x1b[6n').length - 1)
        const out = fake.answers.slice(0, 256)
        fake.answers = fake.answers.slice(256)
        if (out) type(out)
      },
      reset: () => (fake.text = ''),
      resize() {},
      focus() {},
      onData(fn: (d: string) => void) {
        fake.typed.add(fn)
        return { dispose: () => fake.typed.delete(fn) }
      },
      onResize: () => ({ dispose() {} }),
    }),
    disposeTerminal() {},
    fitFont() {},
    wheelScrollsBox: () => () => {},
  }
})

const out = (seq: number, text: string) => ({ seq, t: seq, k: 'o', d: btoa(text) })
const tail = (...records: ReturnType<typeof out>[]) => ({ records, skipped: 0, last_seq: records.at(-1)?.seq ?? 0, live: true })

describe('live worker terminal when the browser gives up on the stream', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    fake.text = ''
    fake.answers = ''
    fake.typed.clear()
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.useFakeTimers({ shouldAdvanceTime: true })
  })
  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
  const giveUp = (es: FakeEventSource) =>
    act(() => {
      es.readyState = FakeEventSource.CLOSED
      es.onerror?.()
    })
  const streams = () => FakeEventSource.instances

  async function start(worker: () => Response = () => new Response('Bad Gateway', { status: 502 })) {
    const calls = mockApi({ 'GET /workers/w1': worker })
    const onInput = vi.fn()
    const onEnd = vi.fn()
    render(
      <MantineProvider>
        <TerminalView id="w1" live onInput={onInput} onEnd={onEnd} />
      </MantineProvider>,
    )
    await waitFor(() => expect(streams()).toHaveLength(1))
    act(() => streams()[0].open())
    return { calls, onInput, onEnd, es: streams()[0] }
  }

  it('opens it again and draws the output once', async () => {
    const { es } = await start()
    act(() => es.emit('tail', tail(out(1, 'one '))))
    act(() => es.emit('record', out(2, 'two ')))
    giveUp(es)
    expect(screen.getByText('Connecting…')).toBeInTheDocument()
    await pass(2_000)
    expect(streams()).toHaveLength(2)
    act(() => streams()[1].open())
    act(() => streams()[1].emit('tail', tail(out(1, 'one '), out(2, 'two '))))
    act(() => streams()[1].emit('record', out(2, 'two ')))
    act(() => streams()[1].emit('record', out(3, 'three')))
    expect(fake.text).toBe('one two three')
    expect(screen.getByText(/Live/)).toBeInTheDocument()
  })

  it('sends a typed key once after reconnecting', async () => {
    const { es, onInput } = await start()
    giveUp(es)
    await pass(2_000)
    act(() => streams()[1].open())
    act(() => fake.typed.forEach((fn) => fn('a')))
    expect(onInput.mock.calls).toEqual([['a']])
  })

  it('does not type the answers to queries in the output it draws again', async () => {
    const { es, onInput } = await start()
    act(() => es.emit('record', out(1, '\x1b[6n')))
    expect(onInput).toHaveBeenCalledTimes(1) // asked by the running program: answered
    giveUp(es)
    await pass(2_000)
    act(() => streams()[1].emit('tail', tail(out(1, '\x1b[6n'))))
    expect(onInput).toHaveBeenCalledTimes(1)
  })

  it('types none of the many answers to the queries it draws again, also not with later output', async () => {
    const { es, onInput } = await start()
    act(() => es.emit('tail', tail(out(1, '\x1b[6n'.repeat(100)))))
    act(() => es.emit('record', out(2, 'live')))
    expect(onInput).not.toHaveBeenCalled()
    expect(fake.answers).toBe('')
  })

  it('says nothing about another worker when a late check of the one before comes back', async () => {
    let answer: (r: Response) => void = () => {}
    mockApi({ 'GET /workers/w1': () => new Promise<Response>((resolve) => (answer = resolve)) })
    const onEnd = vi.fn()
    const view = (id: string) => (
      <MantineProvider>
        <TerminalView id={id} live onEnd={onEnd} />
      </MantineProvider>
    )
    const { rerender } = render(view('w1'))
    await waitFor(() => expect(streams()).toHaveLength(1))
    giveUp(streams()[0])
    await pass(2_000) // the check is out
    rerender(view('w2'))
    await waitFor(() => expect(streams()).toHaveLength(2))
    act(() => streams()[1].open())
    await act(async () => answer(Response.json({ id: 'w1', ended: '2026-01-01T10:00:00Z' })))
    await pass(0)
    expect(onEnd).not.toHaveBeenCalled()
    expect(screen.queryByText('Stream ended')).toBeNull()
  })

  it('opens nothing more after the worker has ended', async () => {
    const { es, onEnd } = await start()
    giveUp(es)
    await pass(2_000)
    act(() => streams()[1].emit('tail', tail(out(1, 'done'))))
    act(() => streams()[1].emit('end', { reason: 'ended' }))
    await pass(120_000)
    expect(streams()).toHaveLength(2)
    expect(onEnd).toHaveBeenCalledTimes(1)
    expect(screen.getByText('Stream ended')).toBeInTheDocument()
  })

  const problem = (status: number, code: string) => () => Response.json({ status, code }, { status, headers: { 'Content-Type': 'application/problem+json' } })
  it.each([
    ['the worker is gone', problem(404, 'not_found'), 1],
    // Its card then shows the recording: a stream that keeps failing is not asked for again.
    ['the worker has ended', () => Response.json({ id: 'w1', ended: '2026-01-01T10:00:00Z' }), 1],
    ['signed out', problem(401, 'refused'), 0],
    ['no longer allowed', problem(403, 'forbidden'), 0],
  ])('stops trying when %s', async (_, worker, ended) => {
    const { es, onEnd } = await start(worker)
    giveUp(es)
    await pass(120_000)
    expect(streams()).toHaveLength(1)
    expect(screen.getByText('Stream ended')).toBeInTheDocument()
    expect(onEnd).toHaveBeenCalledTimes(ended)
  })

  it('goes on trying after a 404 from a proxy, which has no route while wisp is down', async () => {
    const { es } = await start(() => new Response('404 page not found', { status: 404 }))
    giveUp(es)
    await pass(2_000)
    expect(streams()).toHaveLength(2)
  })
})
