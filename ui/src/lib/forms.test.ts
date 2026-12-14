import { describe, expect, it } from 'vitest'
import { blank, fmtDuration, FORMS, formOf, isEmpty, parseDuration } from './forms'
import { KINDS, SETTINGS } from './kinds'

describe('forms', () => {
  it('has a form for every kind and settings document', () => {
    for (const k of Object.keys(KINDS)) expect(formOf(k), k).toBeDefined()
    for (const s of SETTINGS) expect(formOf('settings', s.id), s.id).toBeDefined()
    expect(FORMS['settings/brain'].fields?.find((f) => f.key === 'turn_timeout')?.type).toBe('duration')
  })

  it('reads and writes durations as Go does', () => {
    expect(fmtDuration(90_000_000_000)).toBe('1m30s')
    expect(fmtDuration(3_600_000_000_000 + 500_000_000)).toBe('1h500ms')
    expect(fmtDuration(0)).toBe('')
    expect(parseDuration('1m30s')).toBe(90_000_000_000)
    expect(parseDuration('1.5h')).toBe(5_400_000_000_000)
    expect(parseDuration(' 250ms ')).toBe(250_000_000)
    expect(parseDuration('')).toBe(0)
    expect(parseDuration('5 minutes')).toBeNull()
    expect(parseDuration('10')).toBeNull()
  })

  it('knows empty values and new ones', () => {
    expect([undefined, '', 0, false, [], {}].every(isEmpty)).toBe(true)
    expect(isEmpty('x') || isEmpty([1]) || isEmpty({ a: 1 })).toBe(false)
    expect(blank(FORMS.source.fields!.find((f) => f.key === 'in')!)).toBe('text')
  })
})
