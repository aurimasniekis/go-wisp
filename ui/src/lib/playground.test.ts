import { describe, expect, it } from 'vitest'
import { audioParts, initialPg, lastSeq, paneStyle, pgReducer, type PgEvent } from './playground'

const ev = (seq: number, deliveries: PgEvent['deliveries'] = []): PgEvent => ({
  seq, at: '2026-01-01T00:00:00Z', kind: 'turn', cause: 'message', deliveries, tasks: [], problems: [],
})

describe('playground', () => {
  it('styles panes by their source', () => {
    expect(paneStyle({ live: true, in: 'speech' })).toBe('call')
    expect(paneStyle({ channel: 'desktop', in: 'speech' })).toBe('desktop')
    expect(paneStyle({ channel: 'telegram', in: 'speech' })).toBe('voice')
    expect(paneStyle({ channel: 'api' })).toBe('api')
    expect(paneStyle({ channel: 'telegram', in: 'text' })).toBe('chat')
    expect(paneStyle(undefined)).toBe('chat')
  })

  it('routes deliveries to their target pane once', () => {
    let s = pgReducer(initialPg, { type: 'sent', source: 'chat', text: 'hi', at: 't', key: 'k1' })
    const e = ev(1, [{ kind: 'reply', target: 'chat', text: 'hello', note: false }, { kind: 'send', target: 'voice', text: '[laughs] ok', note: false }])
    s = pgReducer(s, { type: 'event', ev: e })
    s = pgReducer(s, { type: 'event', ev: e }) // again from the stream
    expect(s.panes.chat.map((l) => [l.from, l.text])).toEqual([['operator', 'hi'], ['assistant', 'hello']])
    expect(s.panes.voice).toHaveLength(1)
    expect(s.events).toHaveLength(1)
    expect(lastSeq(s)).toBe(1)
  })

  it('replaces a message shown as sent with the record of it, where it stands', () => {
    let s = pgReducer(initialPg, { type: 'sent', source: 'chat', text: 'first', at: 't1', key: 'k1' })
    s = pgReducer(s, { type: 'event', ev: { ...ev(1, [{ kind: 'send', target: 'chat', text: 'a note', note: true }]), cause: 'note' } })
    s = pgReducer(s, { type: 'event', ev: { ...ev(2, [{ kind: 'reply', target: 'chat', text: 'reply', note: false }]),
      message: { at: 't0', source: 'chat', text: 'first' } } })
    expect(s.panes.chat.map((l) => [l.from, l.text, !!l.pending])).toEqual([
      ['operator', 'first', false], ['assistant', 'a note', false], ['assistant', 'reply', false]])
    // A page that comes back has no lines of its own: the record adds the message.
    const back = pgReducer(initialPg, { type: 'event', ev: { ...ev(2), message: { at: 't0', source: 'chat', text: 'first' } } })
    expect(back.panes.chat.map((l) => l.text)).toEqual(['first'])
  })

  it('keeps events in order whichever arrives first', () => {
    let s = pgReducer(initialPg, { type: 'event', ev: ev(2) })
    s = pgReducer(s, { type: 'event', ev: ev(1) })
    expect(s.events.map((e) => e.seq)).toEqual([1, 2])
    expect(pgReducer(s, { type: 'reset' })).toBe(initialPg)
  })

  it('splits audio tags out of spoken text', () => {
    expect(audioParts('[laughs] Sure. [whispers]ok')).toEqual([{ tag: 'laughs' }, { text: ' Sure. ' }, { tag: 'whispers' }, { text: 'ok' }])
    expect(audioParts('plain')).toEqual([{ text: 'plain' }])
  })
})
