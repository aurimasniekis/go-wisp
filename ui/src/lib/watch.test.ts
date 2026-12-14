import { describe, expect, it, vi } from 'vitest'
import { batcher, keysForChange } from './watch'

describe('keysForChange', () => {
  it('maps configuration kinds to their family', () => {
    expect(keysForChange({ type: 'operator', id: 'me' })).toEqual([['config', 'operator']])
    expect(keysForChange({ type: 'phrase_list', id: 'register' })).toEqual([['config', 'phrase_list']])
    expect(keysForChange({ type: 'settings', id: 'front' })).toEqual([['config', 'settings']])
  })

  it('maps prompts, secrets, conversations and feedback', () => {
    expect(keysForChange({ type: 'prompt', id: 'front' })).toEqual([['prompts']])
    expect(keysForChange({ type: 'secret', id: 'X' })).toEqual([['secrets']])
    expect(keysForChange({ type: 'conversation', id: 'c1' })).toEqual([['conversations'], ['conversation', 'c1']])
    expect(keysForChange({ type: 'feedback', id: 'f1' })).toEqual([['feedback'], ['conversation'], ['conversations']])
    expect(keysForChange({ type: '', id: 'x' })).toEqual([])
  })
})

describe('batcher', () => {
  it('invalidates each key once per burst', () => {
    vi.useFakeTimers()
    const invalidateQueries = vi.fn(async () => {})
    const b = batcher({ invalidateQueries } as never, 100)
    b.add([['prompts']])
    b.add([['prompts'], ['secrets']])
    expect(invalidateQueries).not.toHaveBeenCalled()
    vi.advanceTimersByTime(100)
    expect(invalidateQueries.mock.calls).toEqual([[{ queryKey: ['prompts'] }], [{ queryKey: ['secrets'] }]])
    vi.useRealTimers()
  })

  it('invalidates everything after a gap', () => {
    const invalidateQueries = vi.fn(async () => {})
    const b = batcher({ invalidateQueries } as never)
    b.add([['prompts'], []])
    b.flush()
    expect(invalidateQueries).toHaveBeenCalledTimes(1)
    expect(invalidateQueries).toHaveBeenCalledWith()
  })
})
