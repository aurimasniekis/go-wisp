import { describe, expect, it } from 'vitest'
import { apiError, ifMatch } from './client'
import { CSRF_HEADER, safeReturnTo, sessionMiddleware, setSession, signInUrl } from './session'

describe('apiError', () => {
  it('reads a problem document', () => {
    const e = apiError({ title: 'Invalid', detail: 'name is taken', code: 'conflict', errors: [{ location: 'body.name', message: 'taken' }] }, 409)
    expect(e.message).toBe('name is taken')
    expect(e.code).toBe('conflict')
    expect(e.fields).toEqual({ 'body.name': 'taken' })
  })
  it('falls back to the status', () => {
    expect(apiError(undefined, 502).message).toBe('HTTP 502')
  })
})

describe('session', () => {
  it('sends the CSRF token on unsafe requests only', async () => {
    setSession('tok')
    const call = (method: string) =>
      sessionMiddleware.onRequest!({ request: new Request('http://localhost/api/v1/x', { method }) } as never) as Request
    expect((await call('POST')).headers.get(CSRF_HEADER)).toBe('tok')
    expect((await call('GET')).headers.get(CSRF_HEADER)).toBeNull()
    setSession(null)
  })
  it('follows only same-origin paths after sign-in', () => {
    expect(safeReturnTo('/conversations')).toBe('/conversations')
    expect(safeReturnTo('//evil.example')).toBe('/')
    expect(safeReturnTo('https://evil.example')).toBe('/')
    expect(signInUrl('/feedback')).toBe('/sign-in?return_to=%2Ffeedback')
  })
  it('formats If-Match', () => {
    expect(ifMatch(3)).toBe('"3"')
  })
})
