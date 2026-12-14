import { describe, expect, it } from 'vitest'
import { ApiError, apiError } from '@/api/client'
import { problemKind, problemLines } from './problem'

describe('problem', () => {
  it('classifies statuses', () => {
    expect(problemKind(apiError({ code: 'precondition_failed', detail: 'changed' }, 412))).toBe('conflict')
    expect(problemKind(apiError({ code: 'validation_failed' }, 422))).toBe('invalid')
    expect(problemKind(apiError({}, 403))).toBe('forbidden')
    expect(problemKind(apiError({}, 503))).toBe('unavailable')
    expect(problemKind(new ApiError('x', 409, 'conflict'))).toBe('other')
    expect(problemKind(new Error('network'))).toBe('other')
  })

  it('splits a whole-setup validation detail into findings', () => {
    const e = apiError({ detail: 'front: source "a": bad\n\nfront: settings: quiet_to "a" is unknown\n' }, 422)
    expect(problemLines(e)).toEqual(['front: source "a": bad', 'front: settings: quiet_to "a" is unknown'])
  })
})
