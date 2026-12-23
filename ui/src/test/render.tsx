import { MantineProvider } from '@mantine/core'
import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { act, render } from '@testing-library/react'
import { onTestFinished, vi } from 'vitest'
import type { Me } from '@/api/auth'
import { createQueryClient } from '@/lib/queryClient'
import { routeTree } from '@/routeTree.gen'
import { cssVariablesResolver, theme } from '@/theme/theme'

/** Renders the app at `path` with a fresh cache. */
export function renderAt(path: string) {
  const queryClient = createQueryClient({ retry: false })
  const router = createRouter({ routeTree, context: { queryClient }, history: createMemoryHistory({ initialEntries: [path] }) })
  render(
    <MantineProvider theme={theme} cssVariablesResolver={cssVariablesResolver} defaultColorScheme="dark">
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </MantineProvider>,
  )
  return router
}

/** An answer the test gives when it wants to: `answer` goes to mockApi, `give` sends it. */
export function held(body: unknown = {}) {
  let give = () => {}
  const promise = new Promise((resolve) => (give = () => resolve(body)))
  return { answer: () => promise, give: () => act(async () => give()) }
}

export interface Call {
  method: string
  path: string
  body: unknown
  headers: Headers
}

type Handler = ((c: Call) => unknown) | object

/** The session document of a signed-in admin, the default answer to GET /auth/me. */
export const ADMIN_ME: Me = {
  authenticated: true,
  user: { id: 'acc_1', username: 'sam', name: 'Sam' },
  roles: ['admin'],
  permissions: [{ object: '*', action: '*' }],
  two_factor_enabled: false,
  has_password: true,
  limited: false,
  mfa_required: false,
  csrf_token: 'csrf-1',
  providers: [],
}

/** GET /auth/me with nobody signed in. */
export const SIGNED_OUT: Me = { ...ADMIN_ME, authenticated: false, user: null, roles: [], permissions: [], has_password: false, csrf_token: 'csrf-0' }

/**
 * Stubs fetch with handlers keyed by "METHOD /path" (the path after /api/v1, without the query). A handler is a JSON
 * body, or a function of the call that returns (or resolves to) one or a Response; anything unhandled answers 404 as a problem. GET
 * /auth/me answers ADMIN_ME unless a handler says otherwise. Returns the calls made.
 */
export function mockApi(handlers: Record<string, Handler>): Call[] {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = input instanceof Request ? input : new Request(new URL(String(input), 'http://localhost'), init)
    const url = new URL(req.url)
    const path = url.pathname.replace(/^\/api\/v1/, '')
    const text = req.method === 'GET' ? '' : await req.text()
    const call = { method: req.method, path: `${path}${url.search}`, body: text ? JSON.parse(text) : undefined, headers: req.headers }
    calls.push(call)
    const h = handlers[`${req.method} ${path}`] ?? (req.method === 'GET' && path === '/auth/me' ? ADMIN_ME : undefined)
    if (!h) return Response.json({ status: 404, title: 'Not Found', detail: `no mock for ${req.method} ${path}` }, { status: 404, headers: { 'Content-Type': 'application/problem+json' } })
    const out = await (typeof h === 'function' ? (h as (c: Call) => unknown)(call) : h)
    return out instanceof Response ? out : Response.json(out ?? {})
  }))
  return calls
}

/**
 * Runs `act` in the first DOM change after which it returns true: as soon as something is on screen, before React
 * has run that render's effects (findBy and waitFor may run them first). What a click sends at that instant must
 * already be what the page shows.
 */
export function atFirstSight(act: () => boolean): Promise<void> {
  const env = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }
  const before = env.IS_REACT_ACT_ENVIRONMENT
  env.IS_REACT_ACT_ENVIRONMENT = false // as in waitFor: React schedules as it does in a browser
  return new Promise((resolve) => {
    const seen = new MutationObserver(() => {
      if (!act()) return
      stop()
      resolve()
    })
    const stop = () => {
      seen.disconnect()
      env.IS_REACT_ACT_ENVIRONMENT = before
    }
    onTestFinished(stop) // a condition that never comes true must not reach the next test
    seen.observe(document.body, { subtree: true, childList: true, characterData: true, attributes: true })
  })
}

/** An EventSource the test drives: `emit` delivers a named event to the latest instance. */
export class FakeEventSource {
  static instances: FakeEventSource[] = []
  static readonly CONNECTING = 0
  static readonly OPEN = 1
  static readonly CLOSED = 2
  readyState = 0
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  private listeners = new Map<string, ((e: MessageEvent) => void)[]>()
  constructor(readonly url: string) {
    FakeEventSource.instances.push(this)
  }
  addEventListener(type: string, fn: (e: MessageEvent) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn])
  }
  open() {
    this.readyState = 1
    this.onopen?.()
  }
  emit(type: string, data: unknown) {
    for (const fn of this.listeners.get(type) ?? []) fn(new MessageEvent(type, { data: JSON.stringify(data) }))
  }
  close() {
    this.readyState = 2
  }
  static last(match: string) {
    return [...FakeEventSource.instances].reverse().find((e) => e.url.includes(match))
  }
}
