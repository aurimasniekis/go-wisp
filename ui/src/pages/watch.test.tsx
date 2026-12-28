import { act, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ADMIN_ME, FakeEventSource, mockApi, renderAt, SIGNED_OUT } from '@/test/render'

describe('live updates', () => {
  beforeEach(() => {
    FakeEventSource.instances = []
    vi.stubGlobal('EventSource', FakeEventSource)
    vi.useFakeTimers({ shouldAdvanceTime: true })
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  const streams = () => FakeEventSource.instances.filter((e) => e.url.includes('/watch'))
  const giveUp = () =>
    act(() => {
      const es = streams().at(-1)!
      es.readyState = FakeEventSource.CLOSED
      es.onerror?.()
    })

  async function start(me: () => object) {
    mockApi({ 'GET /feedback': { items: [] }, 'GET /auth/me': me })
    const router = renderAt('/feedback')
    await waitFor(() => expect(streams()).toHaveLength(1))
    act(() => streams()[0].open())
    return router
  }

  it('go to sign-in, and open no other stream, once the session has ended', async () => {
    let me = ADMIN_ME
    const router = await start(() => me)
    me = SIGNED_OUT
    giveUp()
    await act(() => vi.advanceTimersByTimeAsync(120_000))
    expect(streams()).toHaveLength(1)
    await waitFor(() => expect(router.state.location.pathname).toBe('/sign-in'))
    expect(router.state.location.search).toMatchObject({ return_to: '/feedback' })
  })

  it('are followed again while the session holds', async () => {
    const router = await start(() => ADMIN_ME)
    giveUp()
    expect(screen.getByLabelText('Live updates offline')).toBeInTheDocument()
    await act(() => vi.advanceTimersByTimeAsync(2_000))
    expect(streams()).toHaveLength(2)
    expect(router.state.location.pathname).toBe('/feedback')
  })
})
