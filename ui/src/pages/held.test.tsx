import { onlineManager } from '@tanstack/react-query'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { releasePage } from '@/lib/unsaved'
import { ADMIN_ME, FakeEventSource, mockApi, renderAt, SIGNED_OUT } from '@/test/render'

const NOTICE = 'Copy your text, then sign in again.'

describe('a session that ends', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.useFakeTimers({ shouldAdvanceTime: true })
  })
  afterEach(() => {
    releasePage()
    localStorage.clear()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  const streams = () => FakeEventSource.instances.filter((e) => e.url.includes('/watch'))

  async function start() {
    let me = ADMIN_ME
    const handlers = {
      'GET /feedback': { items: [] },
      'GET /config/operator': { items: [{ id: 'ann', revision: 1, position: 0, doc: {}, updated_at: '2026-01-01T00:00:00Z' }] },
      'GET /auth/me': () => me,
      'POST /chat/ann/messages': () => Response.json({ status: 401, code: 'unauthenticated' }, { status: 401, headers: { 'Content-Type': 'application/problem+json' } }),
    }
    const calls = mockApi(handlers)
    localStorage.setItem('wisp.chat', JSON.stringify({ open: true, w: 380, h: 560, source: 'web_chat' }))
    const router = renderAt('/feedback')
    const box = await screen.findByRole('textbox', { name: 'Message' })
    await waitFor(() => expect(streams()).toHaveLength(1))
    await waitFor(() => expect(FakeEventSource.last('/chat/')).toBeDefined())
    act(() => streams()[0].open())
    const end = async () => {
      me = SIGNED_OUT
      await act(async () => {
        const es = streams()[0]
        es.readyState = FakeEventSource.CLOSED
        es.onerror?.()
      })
      await act(() => vi.advanceTimersByTimeAsync(2_000))
    }
    return { router, box, calls, end }
  }

  it('leaves a page with unsaved text as it is, says so, and asks for nothing more', async () => {
    const { router, box, calls, end } = await start()
    fireEvent.change(box, { target: { value: 'a long message' } })
    await end()
    expect(await screen.findByText(NOTICE)).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/feedback')
    expect(box).toHaveValue('a long message')
    expect(screen.getByRole('button', { name: 'Sam, account menu' })).toBeInTheDocument()

    const asked = calls.length
    const opened = FakeEventSource.instances.length
    act(() => void window.dispatchEvent(new Event('online')))
    await act(() => vi.advanceTimersByTimeAsync(10 * 60_000))
    expect(calls).toHaveLength(asked)
    expect(FakeEventSource.instances).toHaveLength(opened)
    expect(FakeEventSource.instances.every((e) => e.readyState === FakeEventSource.CLOSED)).toBe(true)
    expect(onlineManager.isOnline()).toBe(false)

    const assign = vi.fn()
    vi.stubGlobal('location', { ...window.location, pathname: '/feedback', search: '', assign })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))
    expect(assign).toHaveBeenCalledWith('/sign-in?return_to=%2Ffeedback')
  })

  it('takes a page without unsaved text to sign-in', async () => {
    const { router, box, end } = await start()
    // Typed and erased again is nothing to keep.
    fireEvent.change(box, { target: { value: 'never mind' } })
    fireEvent.change(box, { target: { value: '' } })
    await end()
    await waitFor(() => expect(router.state.location.pathname).toBe('/sign-in'))
    await act(() => vi.advanceTimersByTimeAsync(120_000))
    expect(streams()).toHaveLength(1)
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument()
  })

  it('opens a closed chat window that has the text', async () => {
    const { box, end } = await start()
    fireEvent.change(box, { target: { value: 'a long message' } })
    fireEvent.click(screen.getByRole('button', { name: 'Minimize the chat' }))
    expect(screen.queryByRole('textbox', { name: 'Message' })).not.toBeInTheDocument()
    await end()
    expect(await screen.findByRole('textbox', { name: 'Message' })).toHaveValue('a long message')
  })

  it('holds the page when a request is what finds out', async () => {
    const { box } = await start()
    fireEvent.change(box, { target: { value: 'a long message' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(await screen.findByText(NOTICE)).toBeInTheDocument()
    expect(box).toHaveValue('a long message')
  })
})
