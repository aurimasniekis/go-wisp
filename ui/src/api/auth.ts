import { ApiError, apiError } from './client'
import { API_PREFIX, CSRF_HEADER, csrfToken, doubtSession, setSession } from './session'

/**
 * The sign-in API (go-x auth/webapi at /api/v1/auth, docs/console.md "Accounts and sign-in"). It is not in the OpenAPI
 * description, so these calls are written by hand. Every response that changes the session carries a new CSRF token,
 * which is kept for the next unsafe request.
 */

export interface Permission {
  object: string
  action: string
}

/** The session document: GET /auth/me and every response that changes the session. */
export interface Me {
  authenticated: boolean
  user: { id: string; username: string; name: string } | null
  roles: string[]
  permissions: Permission[]
  two_factor_enabled: boolean
  has_password: boolean
  /** The second factor is still to be entered. */
  limited: boolean
  mfa_required: boolean
  csrf_token: string
  providers: { id: string; label: string }[]
}

export interface SessionInfo {
  id: string
  current: boolean
  method: string
  provider?: string
  /** The provider's label; absent when no configured provider matches. */
  provider_label?: string
  created_at: string
  last_seen_at: string
  expires_at: string
  ip?: string
  user_agent?: string
}

/** An SSO identity linked to the signed-in account (GET /auth/identities). */
export interface IdentityInfo {
  id: string
  issuer: string
  provider: string
  /** The provider's label; empty when no configured provider matches. */
  label: string
  linked_at: string
}

export interface TokenInfo {
  id: string
  name: string
  hint: string
  permissions: Permission[]
  created_at: string
  expires_at: string | null
  last_used_at: string | null
}

/** A token as issued: `token` is shown this once. */
export interface IssuedToken extends TokenInfo {
  token: string
}

const SAFE = new Set(['GET', 'HEAD'])

async function call<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (!SAFE.has(method) && csrfToken()) headers[CSRF_HEADER] = csrfToken()
  const res = await globalThis.fetch(`${API_PREFIX}/auth${path}`, {
    method,
    headers,
    credentials: 'same-origin',
    signal,
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const data: unknown = res.headers.get('content-type')?.includes('json') ? await res.json() : undefined
  if (!res.ok) {
    const e = apiError(data, res.status)
    // Not for the session document itself: reading it again would ask without end.
    if (e.status === 401 && e.code === 'unauthenticated' && path !== '/me') doubtSession()
    throw e
  }
  const tok = (data as { csrf_token?: string; me?: { csrf_token?: string } } | undefined)
  if (tok?.csrf_token) setSession(tok.csrf_token)
  else if (tok?.me?.csrf_token) setSession(tok.me.csrf_token)
  return data as T
}

/**
 * Ends the session of the account the page shows (its id). A 401 says that it has ended already; after any other
 * failure the browser is still signed in. A session that another account has meanwhile taken over is left alone.
 */
export async function signOut(account: string | undefined): Promise<void> {
  const end = () =>
    auth.logout().catch((e: unknown) => {
      if (!(e instanceof ApiError && e.status === 401)) throw e
    })
  try {
    await end().catch(async (e: unknown) => {
      if (!(e instanceof ApiError && e.code === 'csrf_failed')) throw e
      // Another tab changed the session: read the current token and try once more.
      const now = await auth.me()
      if (now.user && now.user.id !== account) return
      await end()
    })
  } catch (e) {
    throw new Error('Signing out failed. Try again.', { cause: e })
  }
}

export const auth = {
  me: (signal?: AbortSignal) => call<Me>('GET', '/me', undefined, signal),
  login: (username: string, password: string) => call<Me>('POST', '/login', { username, password }),
  /** The second step of a sign-in: a TOTP code or a recovery code. */
  secondFactor: (c: { code?: string; recovery_code?: string }) => call<Me>('POST', '/login/2fa', c),
  logout: () => call<void>('POST', '/logout'),
  logoutOthers: () => call<{ revoked: number }>('POST', '/logout/others'),
  /** Step-up: a password refreshes the sign-in time, a code the second factor. */
  reauth: (c: { password?: string; code?: string; recovery_code?: string }) => call<Me>('POST', '/reauth', c),
  changePassword: (current_password: string, new_password: string) => call<Me>('POST', '/password', { current_password, new_password }),
  enroll: () => call<{ secret: string; otpauth_uri: string }>('POST', '/2fa/enroll'),
  confirm: (code: string) => call<{ recovery_codes: string[]; me?: Me }>('POST', '/2fa/confirm', { code }),
  disable: () => call<void>('POST', '/2fa/disable'),
  newRecoveryCodes: () => call<{ recovery_codes: string[] }>('POST', '/2fa/recovery-codes'),
  sessions: () => call<SessionInfo[]>('GET', '/sessions'),
  revokeSession: (id: string) => call<void>('DELETE', `/sessions/${encodeURIComponent(id)}`),
  tokens: () => call<TokenInfo[]>('GET', '/tokens'),
  /** permissions omitted: everything the account holds; expires_in in seconds, 0 for the default (30 days). */
  issueToken: (b: { name: string; permissions?: Permission[]; expires_in?: number }) => call<IssuedToken>('POST', '/tokens', b),
  revokeToken: (id: string) => call<void>('DELETE', `/tokens/${encodeURIComponent(id)}`),
  identities: () => call<{ identities: IdentityInfo[] }>('GET', '/identities').then((r) => r.identities),
  /** Starts linking a provider identity: the answer is the provider's URL, to navigate to. */
  link: (provider: string, next: string) =>
    call<{ url: string }>('POST', `/sso/${encodeURIComponent(provider)}/link?next=${encodeURIComponent(next)}`),
  unlink: (id: string) => call<void>('DELETE', `/identities/${encodeURIComponent(id)}`),
}

/** Where an SSO button goes: the provider, then back to next. */
export function ssoStart(provider: string, next: string): string {
  return `${API_PREFIX}/auth/sso/${encodeURIComponent(provider)}/start?next=${encodeURIComponent(next)}`
}

/** What a failed SSO sign-in's flag means. */
export const SSO_ERRORS: Record<string, string> = {
  failed: 'Single sign-on failed. Try again, or sign in with your password.',
  denied: 'The sign-in was cancelled at the provider.',
  unavailable: 'The provider could not be reached. Try again later.',
  not_allowed: 'This identity has no account here, and the sign-in settings do not create one.',
  rate_limited: 'Too many sign-in attempts from this network. Wait a moment and try again.',
  linked_elsewhere: 'That identity is already linked to another account, so it was not linked to yours.',
}
