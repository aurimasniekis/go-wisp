import type { Schemas } from '@/api/client'

/** The playground (docs/console.md, "Playground"): how a source's pane looks, and the page's record of a run. */

export type PgEvent = Schemas['PlaygroundEvent']
export type PgInfo = Schemas['PlaygroundInfo']
export type PgSession = Schemas['BrainSessionView']

/**
 * How a pane looks and what it sends, from the source's document: a call (live), a voice note (speech in), the
 * desktop companion, an API client, or a chat.
 */
export type PaneStyle = 'call' | 'voice' | 'desktop' | 'api' | 'chat'

export function paneStyle(doc: Record<string, unknown> | undefined): PaneStyle {
  const d = doc ?? {}
  if (d.live === true) return 'call'
  if (d.channel === 'desktop') return 'desktop'
  if (d.in === 'speech') return 'voice'
  if (d.channel === 'api') return 'api'
  return 'chat'
}

export interface PaneLine {
  key: string
  at: string
  from: 'operator' | 'assistant' | 'system'
  text: string
  /** Delivery kind (reply, send, call), for the assistant's lines. */
  kind?: string
  bubble?: string
  /** The delivery answers a brain note rather than a message. */
  note?: boolean
  sttConf?: number
  /** Shown as sent, until the run's record of it comes back. */
  pending?: boolean
}

export interface PgState {
  /** Sequence numbers already applied (a turn's event arrives both as the POST's answer and on the stream). */
  seen: Record<number, true>
  /** Lines by source id. */
  panes: Record<string, PaneLine[]>
  /** Every event, oldest first. */
  events: PgEvent[]
  ended: boolean
}

export const initialPg: PgState = { seen: {}, panes: {}, events: [], ended: false }

export type PgAction =
  | { type: 'sent'; source: string; text: string; sttConf?: number; at: string; key: string }
  | { type: 'event'; ev: PgEvent }
  | { type: 'ended' }
  | { type: 'reset' }

const push = (panes: PgState['panes'], source: string, line: PaneLine) => ({ ...panes, [source]: [...(panes[source] ?? []), line] })

export function pgReducer(s: PgState, a: PgAction): PgState {
  switch (a.type) {
    case 'reset':
      return initialPg
    case 'ended':
      return { ...s, ended: true }
    case 'sent':
      return { ...s, panes: push(s.panes, a.source, { key: a.key, at: a.at, from: 'operator', text: a.text, sttConf: a.sttConf, pending: true }) }
    case 'event': {
      const ev = a.ev
      if (s.seen[ev.seq]) return s
      let panes = s.panes
      // The run records what the page sent, so a page that comes back shows it again; a line shown as sent is
      // replaced where it stands.
      if (ev.message) {
        const m = ev.message
        const line: PaneLine = { key: `e${ev.seq}.in`, at: m.at, from: 'operator', text: m.text, sttConf: m.stt_conf || undefined }
        const lines = panes[m.source] ?? []
        const i = lines.findIndex((l) => l.pending && l.text === m.text)
        panes = i < 0 ? push(panes, m.source, line) : { ...panes, [m.source]: lines.map((l, j) => (j === i ? line : l)) }
      }
      // A restart shows in every chat with lines: the Front's next reply starts a new session.
      if (ev.kind === 'system') {
        for (const src of Object.keys(panes)) {
          panes = push(panes, src, { key: `e${ev.seq}.sys.${src}`, at: ev.at, from: 'system', text: `Restarted: ${ev.note ?? 'the playground restarted'}` })
        }
      }
      if (ev.live) {
        panes = push(panes, ev.live.source, { key: `e${ev.seq}.live`, at: ev.at, from: 'system', text: ev.live.active ? 'Call started' : 'Call ended' })
      }
      ev.deliveries.forEach((d, i) => {
        panes = push(panes, d.target, { key: `e${ev.seq}.${i}`, at: ev.at, from: 'assistant', text: d.text, kind: d.kind, bubble: d.bubble, note: d.note })
      })
      return { ...s, seen: { ...s.seen, [ev.seq]: true }, panes, events: [...s.events, ev].sort((x, y) => x.seq - y.seq) }
    }
  }
}

/** The newest sequence number applied, to resume the stream after. */
export const lastSeq = (s: PgState) => s.events.at(-1)?.seq ?? 0

/** Text with its audio tags ([laughs], [whispers]) split out, so a voice note shows how it is said. */
export function audioParts(text: string): { tag?: string; text?: string }[] {
  const out: { tag?: string; text?: string }[] = []
  const re = /\[([a-z][a-z ]{0,30})\]/gi
  let at = 0
  for (let m = re.exec(text); m; m = re.exec(text)) {
    if (m.index > at) out.push({ text: text.slice(at, m.index) })
    out.push({ tag: m[1] })
    at = m.index + m[0].length
  }
  if (at < text.length) out.push({ text: text.slice(at) })
  return out
}
