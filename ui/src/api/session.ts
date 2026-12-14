import type { Middleware } from 'openapi-fetch'

/**
 * Browser session plumbing, as go-spaceman's. The session cookie is HttpOnly; the page holds only the session's CSRF
 * token (from GET /api/v1/auth/me or a sign-in response) and sends it as X-CSRF-Token on state-changing requests. A 401
 * outside /auth/ means the session is gone: the browser goes to sign-in and comes back afterwards.
 */

export const CSRF_HEADER = 'X-CSRF-Token'
export const API_PREFIX = '/api/v1'
const AUTH_PREFIX = `${API_PREFIX}/auth/`

let csrf = ''

export function setSession(token: string | undefined | null) {
  csrf = token ?? ''
}

export function csrfToken(): string {
  return csrf
}

/** Paths that render without a session. */
export const PUBLIC_PATHS = ['/sign-in']

export function isPublicPath(path: string): boolean {
  return PUBLIC_PATHS.includes(path)
}

export function signInUrl(returnTo: string): string {
  return returnTo && returnTo !== '/' && !isPublicPath(returnTo.split('?')[0]) ? `/sign-in?return_to=${encodeURIComponent(returnTo)}` : '/sign-in'
}

/** Only same-origin relative paths are followed after sign-in (no open redirects). */
export function safeReturnTo(v: unknown): string {
  if (typeof v !== 'string' || !v.startsWith('/') || v.startsWith('//') || v.startsWith('/\\')) return '/'
  return isPublicPath(v.split('?')[0]) ? '/' : v
}

/** Sends the browser to sign-in and back to the current page afterwards (no-op on public pages). */
export function toSignIn() {
  const here = `${window.location.pathname}${window.location.search}`
  if (!isPublicPath(window.location.pathname)) window.location.assign(signInUrl(here))
}

const SAFE = new Set(['GET', 'HEAD', 'OPTIONS'])

/** Adds the CSRF token to unsafe requests; on a lost session, goes to sign-in. */
export const sessionMiddleware: Middleware = {
  onRequest({ request }) {
    if (!SAFE.has(request.method) && csrf) request.headers.set(CSRF_HEADER, csrf)
    return request
  },
  onResponse({ request, response }) {
    if (response.status === 401 && !new URL(request.url, window.location.origin).pathname.startsWith(AUTH_PREFIX)) toSignIn()
    return response
  },
}
