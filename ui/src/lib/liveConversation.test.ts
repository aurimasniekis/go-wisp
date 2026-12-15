import { describe, expect, it } from 'vitest'
import type { ConversationDetail, Item } from '@/api/client'
import { mergeLive, pollAfter } from './liveConversation'

const item = (id: string, ts: string): Item => ({ id, ts, type: 'operator.message', trace: 'me', span: '', actor: { kind: 'operator', id: 'me' }, data: {} }) as unknown as Item
const conv = (items: Item[], extra: Partial<ConversationDetail> = {}): ConversationDetail =>
  ({ id: 'c1', items, sessions: [], feedback_items: [], more: false, live: false, last_at: '2026-01-01T10:00:00Z', summary: {}, ...extra }) as unknown as ConversationDetail

describe('pollAfter', () => {
  it('reaches back past the overlap, or asks for everything', () => {
    expect(pollAfter([])).toBe('')
    expect(pollAfter([item('a', '2026-01-01T10:00:05Z'), item('b', '2026-01-01T10:00:09Z')])).toBe('')
    expect(pollAfter([item('a', '2026-01-01T10:00:00Z'), item('b', '2026-01-01T10:00:20Z'), item('c', '2026-01-01T10:00:25Z')])).toBe('a')
  })
})

describe('mergeLive', () => {
  const a = item('01A', '2026-01-01T10:00:00Z')
  const c = item('01C', '2026-01-01T10:00:02Z')
  it('keeps the same object when nothing changed', () => {
    const old = conv([a, c])
    expect(mergeLive(old, conv([c]))).toBe(old)
  })
  it('adds new and late items in id order, without duplicates, and takes the new header', () => {
    const old = conv([a, c])
    const b = item('01B', '2026-01-01T10:00:01Z')
    const d = item('01D', '2026-01-01T10:00:03Z')
    const got = mergeLive(old, conv([b, c, d], { ended_at: '2026-01-01T10:05:00Z', last_at: '2026-01-01T10:00:03Z' }))
    expect(got.items.map((i) => i.id)).toEqual(['01A', '01B', '01C', '01D'])
    expect(got.ended_at).toBe('2026-01-01T10:05:00Z')
  })
  it('notices a conversation that ended with no new items', () => {
    const old = conv([a])
    expect(mergeLive(old, conv([a], { ended_at: '2026-01-01T10:05:00Z' })).ended_at).toBe('2026-01-01T10:05:00Z')
  })
})
