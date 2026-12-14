import createClient from 'openapi-fetch'
import type { components, paths } from './schema.gen'
import { API_PREFIX, sessionMiddleware } from './session'

/**
 * Typed API client; the types are generated from api/openapi.json (`pnpm gen:api`). The base URL is absolute (Request
 * needs one outside the browser) and fetch is looked up per call, so tests can stub it.
 */
export const api = createClient<paths>({
  baseUrl: `${typeof window === 'undefined' ? 'http://localhost' : window.location.origin}${API_PREFIX}`,
  credentials: 'same-origin',
  fetch: (req) => globalThis.fetch(req),
})
api.use(sessionMiddleware)

export type Schemas = components['schemas']
export type Resource = Schemas['ConfigResource']
export type Conversation = Schemas['Conversation']
export type ConversationDetail = Schemas['ConversationDetail']
export type Item = Schemas['TraceItem']
export type Feedback = Schemas['Feedback']
export type Thread = Schemas['Thread']
export type FeedbackState = Feedback['state']
export type Prompt = Schemas['PromptsPrompt']
export type PromptVersion = Schemas['PromptsVersion']
export type DiffLine = Schemas['PromptsLine']
export type Secret = Schemas['SecretsSecret']
export type System = Schemas['System']

/**
 * The signed-in account (GET /api/v1/auth/me). Written by hand until the API's OpenAPI document exists; it will come
 * from Schemas then.
 */
export interface Me {
  user?: { id: string; name: string; email?: string }
  roles: string[]
  /** The second factor is still to be entered: only sign-in pages work. */
  limited?: boolean
  csrf_token?: string
}

/** Problem details (RFC 9457) with a stable `code`, as go-x humakit writes them. */
export interface Problem {
  title?: string
  status?: number
  detail?: string
  code?: string
  errors?: { field?: string; location?: string; message?: string }[]
}

/** An API error with its HTTP status, stable code and field errors. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code: string = '',
    readonly fields: Record<string, string> = {},
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

export function apiError(problem: unknown, status: number): ApiError {
  const p = (problem ?? {}) as Problem
  const msg = p.detail || p.title || `HTTP ${status}`
  const fields: Record<string, string> = {}
  for (const e of p.errors ?? []) {
    const f = e.field ?? e.location
    if (f && e.message) fields[f] = e.message
  }
  return new ApiError(msg, status, p.code ?? '', fields)
}

/** Unwraps an openapi-fetch result or throws an ApiError. */
export function unwrap<T>(res: { data?: T; error?: unknown; response: Response }): T {
  if (res.error !== undefined || res.data === undefined) throw apiError(res.error, res.response.status)
  return res.data
}

/** Throws an ApiError for a failed result without a body (204 endpoints). */
export function check(res: { error?: unknown; response: Response }): void {
  if (res.error !== undefined || !res.response.ok) throw apiError(res.error, res.response.status)
}

/** A fresh idempotency key for one create attempt (retries of the same attempt reuse it). */
export function idempotencyKey(): string {
  return crypto.randomUUID()
}

/** The If-Match value for a resource revision. */
export function ifMatch(revision: number | string): string {
  return `"${revision}"`
}

/** GET a JSON document outside the typed client (endpoints the generated types do not have yet). */
export async function getJSON<T>(path: string, signal?: AbortSignal): Promise<T> {
  const res = await fetch(`${API_PREFIX}${path}`, { credentials: 'same-origin', headers: { Accept: 'application/json' }, signal })
  const body: unknown = res.headers.get('content-type')?.includes('json') ? await res.json() : undefined
  if (!res.ok) throw apiError(body, res.status)
  return body as T
}
