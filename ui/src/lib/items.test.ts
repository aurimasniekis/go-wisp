import { describe, expect, it } from 'vitest'
import type { Item } from '@/api/client'
import { describe as describeItem, noteOf, toolName } from './items'

const item = (type: string, data: unknown, extra: Partial<Item> = {}): Item => ({ id: 'x', ts: '', trace: 't', actor: { kind: 'front' }, type, data, ...extra })

describe('items', () => {
  it('reads blocks', () => {
    expect(describeItem(item('brain.note', { kind: 'tell', text: 'The menu.', content: 'Cepelinai 7.90' })).text).toBe('The menu.\n\nCepelinai 7.90')
    expect(describeItem(item('brain.worker', { event: 'report', report: 'result', worker: 'w-1', text: 'Cepelinai', files: ['menu.png'] }))).toEqual({ title: 'Worker w-1 reported its result', text: 'Cepelinai\n\nFiles: menu.png' })
    expect(describeItem(item('brain.advice', { problem: 'gh is not logged in', advice: 'Create a task in go-x.', cost_usd: 0.2, withdrawn: ['n1'] })))
      .toEqual({ title: 'Advice · $0.20 · 1 note withdrawn', text: 'Stuck: gh is not logged in\n\nCreate a task in go-x.' })
    expect(describeItem(item('front.fallback', { re: 'n5', kind: 'send', target: 'telegram_chat', text: 'The item is in the inbox.' })))
      .toEqual({ title: 'Fallback send → telegram_chat', text: 'The item is in the inbox.' })
    expect(describeItem(item('front.block', { kind: 'reply', target: 'web_chat', text: 'hi' }))).toEqual({ title: 'reply → web_chat', text: 'hi' })
    expect(describeItem(item('front.block', { kind: 'none', why: 'nothing to say' })).text).toBe('nothing to say')
    expect(describeItem(item('front.block', { kind: 'task', ability: 'lookup' })).title).toBe('Task for the brain (lookup)')
  })
  it('reads guards and tool names', () => {
    const g = describeItem(item('runtime.guard', { rule: 'quiet', before: { kind: 'call', target: 'a' }, after: { kind: 'send', target: 'b' } }))
    expect(g.text).toBe('call → a became send → b')
    expect(toolName('mcp__reminders__create')).toBe('reminders · create')
    expect(toolName('Bash')).toBe('Bash')
  })
  it('reads a restored brain session', () => {
    const r = describeItem(item('brain.restored', { state: 'idle', interrupted: true, workers: ['w-1'] }))
    expect(r.title).toBe('Session restored after a restart (idle)')
    expect(r.text).toBe('Its last turn was cut short.\nWorkers stopped: w-1')
    expect(describeItem(item('brain.restored', { state: 'waiting' })).text).toBeUndefined()
  })
  it('reads what a brain session waits for', () => {
    expect(describeItem(item('brain.paused', { waits_for: ['answer', 'timer'] })).title).toBe('Waits for: answer, timer')
    expect(describeItem(item('brain.paused', {})).title).toBe('Waits for a message')
  })
  it('reads dropped wakes', () => {
    expect(describeItem(item('brain.dropped', { wakes: ['a'], why: 'the session had ended' }))).toEqual({ title: 'A wake dropped, without a turn', text: 'the session had ended' })
    expect(describeItem(item('brain.dropped', { wakes: ['a', 'b'], why: 'too many waited for a start' })).title).toBe('2 wakes dropped, without a turn')
  })
  it('reads a failed brain turn', () => {
    expect(describeItem(item('brain.turn_failed', { retry: true })).title).toBe('Turn failed, tried again at once')
    expect(describeItem(item('brain.turn_failed', { retry: false })).title).toBe('Turn failed')
  })
  it('reads a Front restart', () => {
    expect(describeItem(item('front.restart', { reason: 'compacted', recap: 6 })).title).toBe('Front session compacted its context: the next turn starts a fresh one, with a recap of 6 lines')
    expect(describeItem(item('front.turn', { envelope: '<msg/>', retry: true })).title).toBe('Envelope, retried on a fresh session')
  })
  it('reads a check', () => {
    expect(describeItem(item('front.check', { check: 'style', mode: 'report', kind: 'reply', target: 'telegram_call', problems: ['4 sentences, at most 3'] })))
      .toEqual({ title: 'Check style (report): reply → telegram_call', text: '4 sentences, at most 3' })
  })
  it('reads a kept file', () => {
    expect(describeItem(item('telegram.file', { kind: 'photo', name: 'photo.jpg', size: 123456, attachment: 'f-1' })).title).toBe('Telegram: kept a photo, photo.jpg (120 KB)')
  })
  it('reads a gateway inbox', () => {
    expect(describeItem(item('gateway.inbox', { message: 'tg-1', kind: 'voice', user: 1 })).title).toBe('Telegram: a voice message is waiting to be taken in')
    expect(describeItem(item('gateway.inbox', { message: 'tg-1', done: true })).title).toBe('Telegram: done with a received message')
  })
  it('reads a redirected delivery, with the send that failed', () => {
    expect(describeItem(item('gateway.redirect', { target: 'telegram_chat', text: 'Hi.' })).text).toBe('Hi.')
    expect(describeItem(item('gateway.redirect', { target: 'telegram_chat', text: 'Hi.', error: 'td: closed' })).text).toBe('Hi.\n\nThe send failed: td: closed')
  })
  it('falls back to the type', () => {
    expect(describeItem(item('something.new', null)).title).toBe('something.new')
  })
})

describe('noteOf', () => {
  it('reads the note the brain wrote (Go keys) and the one the Front was handed', () => {
    const mine = { id: 'i1', ts: '2026-01-01T00:00:00Z', trace: 'op', actor: { kind: 'brain' }, type: 'brain.note', data: { ID: 'n-1', Kind: 'tell', Text: 'Liked it.', Content: 'DANCE' } }
    const theirs = { ...mine, id: 'i2', data: { id: 'n-1', short: 'n1', kind: 'tell', urgency: 'normal', text: 'Liked it.' } }
    expect(noteOf(mine)).toMatchObject({ text: 'Liked it.', kind: 'tell', content: 'DANCE', written: true })
    expect(describeItem(mine).title).toBe('Note written (tell)')
    expect(describeItem(theirs).title).toBe('Note to the Front (tell, normal)')
  })
})
