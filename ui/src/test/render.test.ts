// @vitest-environment jsdom
import { describe, expect, it, vi } from 'vitest'
import { atFirstSight } from './render'

const env = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }

// The second test looks at what the first left behind.
describe('atFirstSight with a condition that never comes true', () => {
  const act = vi.fn(() => false)

  it('watches until the test ends', () => {
    env.IS_REACT_ACT_ENVIRONMENT = true
    void atFirstSight(act)
    expect(env.IS_REACT_ACT_ENVIRONMENT).toBe(false)
  })

  it('then stops and restores the act environment', async () => {
    expect(env.IS_REACT_ACT_ENVIRONMENT).toBe(true)
    document.body.append('later')
    await new Promise((resolve) => setTimeout(resolve)) // observers are told in a microtask
    expect(act).not.toHaveBeenCalled()
  })
})
