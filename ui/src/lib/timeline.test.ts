import { describe, expect, it } from 'vitest'
import type { Item } from '@/api/client'
import { buildTimeline, entryItems, isProblem, type BrainThread, type FrontTurn } from './timeline'

let n = 0
const item = (type: string, extra: Partial<Item> = {}): Item => ({
  id: `i${String(++n).padStart(3, '0')}`, ts: '2026-01-01T00:00:00Z', trace: 'op', actor: { kind: 'front' }, type, ...extra,
})

describe('buildTimeline', () => {
  it('nests a Front turn, a brain session by thread and loose items', () => {
    n = 0
    const items = [
      item('front.session', { span: 'S' }),
      item('operator.message', { span: 'A', data: { text: 'hi' } }),
      item('front.turn', { span: 'A', parent: 'S' }),
      item('front.thinking', { span: 'A' }),
      item('front.output', { span: 'A' }),
      item('front.block', { span: 'A', data: { kind: 'task' } }),
      item('front.block', { span: 'A', data: { kind: 'reply' } }),
      item('brain.session', { thread: 'T' }),
      item('brain.wake', { thread: 'T' }),
      item('brain.turn', { span: 'B', thread: 'T' }),
      item('brain.tool_call', { span: 'B', thread: 'T', data: { name: 'x', is_error: true } }),
      item('brain.note', { span: 'B', thread: 'T' }),
      item('brain.turn_end', { span: 'B', thread: 'T' }),
      item('brain.end', { thread: 'T' }),
      item('brain.note', { span: 'C', thread: 'T' }),
      item('front.turn', { span: 'C' }),
      item('runtime.guard', { span: 'C' }),
      item('front.block', { span: 'C' }),
      item('operator.status'),
    ]
    const tl = buildTimeline(items)
    expect(tl.map((e) => e.kind)).toEqual(['item', 'turn', 'brain', 'turn', 'item'])

    const a = tl[1] as FrontTurn
    expect(a.turn?.type).toBe('front.turn')
    expect(a.inputs.map((i) => i.type)).toEqual(['operator.message'])
    expect(a.blocks).toHaveLength(2)
    expect(a.details.map((i) => i.type)).toEqual(['front.thinking', 'front.output'])

    const b = tl[2] as BrainThread
    expect(b.thread).toBe('T')
    expect(b.session?.type).toBe('brain.session')
    expect(b.events.map((i) => i.type)).toEqual(['brain.wake'])
    expect(b.turns).toHaveLength(1)
    expect(b.turns[0].tools).toHaveLength(1)
    expect(b.turns[0].notes).toHaveLength(1)
    expect(b.turns[0].end?.type).toBe('brain.turn_end')
    expect(b.end?.type).toBe('brain.end')

    // The note the Front relayed belongs to the Front's turn, not the brain's.
    const c = tl[3] as FrontTurn
    expect(c.inputs.map((i) => i.type)).toEqual(['brain.note'])
    expect(c.notices.map((i) => i.type)).toEqual(['runtime.guard'])

    expect(tl.flatMap(entryItems)).toHaveLength(items.length)
  })

  it('puts each Front session before the first turn that ran in it', () => {
    const s = item('front.session', { span: 'S', data: { prompt: 'You are the Front.' } })
    const tl = buildTimeline([
      item('operator.message', { span: 'A' }), item('front.turn', { span: 'A', parent: 'S' }),
      item('operator.message', { span: 'B' }), item('front.turn', { span: 'B', parent: 'S' }),
    ], [s])
    expect(tl.map((e) => e.kind)).toEqual(['item', 'turn', 'turn'])
    expect(tl[0]).toEqual({ kind: 'item', item: s })
  })

  it('groups a turn whose front.turn item came after its message', () => {
    const tl = buildTimeline([item('operator.message', { span: 'X' }), item('front.problem', { span: 'X' })])
    expect(tl).toHaveLength(1)
    expect((tl[0] as FrontTurn).notices).toHaveLength(1)
  })

  it('gives a session its end when a turn recorded it', () => {
    n = 0
    const items = [
      item('brain.session', { thread: 'T' }),
      item('brain.turn', { span: 'B', thread: 'T' }),
      item('brain.turn_end', { span: 'B', thread: 'T' }),
      item('brain.end', { span: 'B', thread: 'T' }),
    ]
    const t = buildTimeline(items)[0] as BrainThread
    expect(t.end?.type).toBe('brain.end')
    expect(t.turns[0].other).toEqual([])
  })

  it('flags problems', () => {
    expect(isProblem(item('front.problem'))).toBe(true)
    expect(isProblem(item('brain.tool_call', { data: { is_error: true } }))).toBe(true)
    expect(isProblem(item('brain.turn_end', { data: { error: '' } }))).toBe(false)
    expect(isProblem(item('front.block'))).toBe(false)
  })
})

describe('a call transcript', () => {
  it('joins the turn its words started', () => {
    n = 0
    const items = [
      item('speech.heard', { source: 'telegram_call', data: { text: 'is it raining', mode: 'live' } }),
      item('operator.message', { span: 'A', data: { text: 'is it raining' } }),
      item('front.turn', { span: 'A' }),
      item('speech.heard', { source: 'telegram_call', data: { text: 'never answered', mode: 'live' } }),
    ]
    const out = buildTimeline(items, [])
    expect(out.map((e) => e.kind)).toEqual(['turn', 'item'])
    expect((out[0] as FrontTurn).speech.map((i) => i.id)).toEqual(['i001'])
  })
})
