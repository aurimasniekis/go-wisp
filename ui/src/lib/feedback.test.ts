import { describe, expect, it } from 'vitest'
import { labelOptions, needsNote, nextStates } from './feedback'

describe('feedback', () => {
  it('offers the state changes that make sense', () => {
    expect(nextStates('open')).toEqual(['acknowledged', 'resolved', 'wont_fix'])
    expect(nextStates('resolved')).toEqual(['open'])
    expect(needsNote('resolved')).toBe(true)
    expect(needsNote('acknowledged')).toBe(false)
  })
  it('suggests labels without repeats', () => {
    const l = labelOptions([['tone', 'late'], ['late']])
    expect(l.filter((x) => x === 'tone')).toHaveLength(1)
    expect(l.at(-1)).toBe('late')
  })
})
