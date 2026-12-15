import { describe, expect, it } from 'vitest'
import type { Item } from '@/api/client'
import { callStats, spread } from './voicestats'

const at = (s: number, type: string, data: Record<string, unknown>): Item => ({
  id: `i${s}`, ts: new Date(Date.UTC(2026, 0, 1) + s * 1000).toISOString(), trace: 'op', actor: { kind: 'runtime' }, type, data,
})

describe('callStats', () => {
  it('times the greeting, the first words and each answer', () => {
    const s = callStats([
      at(0, 'telegram.call', { state: 'connected' }),
      at(2.5, 'speech.spoken', { took_ms: 0, cached: true }),
      at(6, 'speech.heard', { mode: 'live', commit_ms: 900 }),
      at(9, 'speech.spoken', { took_ms: 500 }),
      at(20, 'speech.heard', { mode: 'live', commit_ms: 700 }),
      at(30, 'speech.heard', { mode: 'live' }),
      at(32, 'speech.spoken', { took_ms: 300 }),
    ])
    expect(s).toEqual({ greeting: 2500, firstHeard: 6000, answers: [3000, 2000], commits: [900, 700], tts: [0, 500, 300] })
  })
  it('is undefined without live speech', () => {
    expect(callStats([at(0, 'speech.heard', { mode: 'whole' })])).toBeUndefined()
  })
  it('spreads', () => {
    expect(spread([3, 1, 2, 10])).toEqual({ median: 2.5, max: 10 })
  })
})
