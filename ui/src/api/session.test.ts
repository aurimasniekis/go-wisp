import { describe, expect, it } from 'vitest'
import { sessionLost } from '@/api/session'

const problem = (status: number, code?: string) =>
  Response.json({ status, title: 'x', ...(code ? { code } : {}) }, { status, headers: { 'Content-Type': 'application/problem+json' } })
const req = (path: string) => new Request(`http://localhost/api/v1${path}`, { method: 'POST' })

describe('sessionLost', () => {
  it('is a 401 outside /auth/ that is not a step-up', async () => {
    expect(await sessionLost(req('/telegram/login'), problem(401, 'unauthenticated'))).toBe(true)
    expect(await sessionLost(req('/telegram/login'), new Response('', { status: 401 }))).toBe(true)
    // A step-up asks for the password in place: going to sign-in reloaded the page and the action never ran.
    expect(await sessionLost(req('/telegram/login'), problem(401, 'reauth_required'))).toBe(false)
    expect(await sessionLost(req('/accounts'), problem(401, 'mfa_required'))).toBe(false)
    expect(await sessionLost(req('/auth/reauth'), problem(401, 'invalid_credentials'))).toBe(false)
    expect(await sessionLost(req('/telegram/login'), problem(403, 'forbidden'))).toBe(false)
  })

  it('leaves the body for the caller', async () => {
    const res = problem(401, 'reauth_required')
    await sessionLost(req('/telegram/login'), res)
    expect(((await res.json()) as { code: string }).code).toBe('reauth_required')
  })
})
