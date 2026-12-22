import type { Item, Schemas } from '@/api/client'
import type { Attachment } from '@/lib/upload'

/** The playground (docs/console.md, "Playground"): how a source's pane looks, and the page's record of a run. */

export type PgEvent = Schemas['PlaygroundEvent']
export type PgInfo = Schemas['PlaygroundInfo']
export type PgSession = Schemas['BrainSessionView']
export type PgPrompts = Schemas['PlaygroundPrompts']

const ACRONYMS: Record<string, string> = { api: 'API', sms: 'SMS', tv: 'TV', ui: 'UI' }

/** A source's short name for people, from its id: "telegram_voice" is "Telegram voice", "api" is "API". */
export function sourceLabel(id: string): string {
  const s = id.split(/[_-]+/).filter(Boolean).map((w) => ACRONYMS[w.toLowerCase()] ?? w.toLowerCase()).join(' ')
  return s.charAt(0).toUpperCase() + s.slice(1)
}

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
  from: 'operator' | 'assistant' | 'system' | 'task' | 'brain'
  text: string
  /** The brain's item, for its lines. */
  item?: Item
  /** The brain thread a task or a brain line belongs to. */
  thread?: string
  /** Whether a task ran (the brain is on). */
  ran?: boolean
  /** Delivery kind (reply, send, call), for the assistant's lines. */
  kind?: string
  bubble?: string
  /** The delivery answers a brain note rather than a message. */
  note?: boolean
  sttConf?: number
  /** The operator's line stands for what speech to text heard (simulated: typed). */
  heard?: boolean
  /** The delivery spoken by text to speech: its audio, or why there is none. */
  speech?: { audio?: string; duration_ms?: number; cached?: boolean; error?: string }
  /** Shown as sent, until the run's record of it comes back. */
  pending?: boolean
  /** The files sent with it, or delivered with it. */
  files?: Attachment[]
}

export interface PgState {
  /** Sequence numbers already applied (a turn's event arrives both as the POST's answer and on the stream). */
  seen: Record<number, true>
  /** Lines by source id. */
  panes: Record<string, PaneLine[]>
  /** The brain's lines, oldest first; each shows in the chat its thread came from (chatLines). */
  brain: PaneLine[]
  /** The source each brain thread came from: where the operator asked for the task. */
  threads: Record<string, string>
  /** Every event since the last clear, oldest first. */
  events: PgEvent[]
  /** The last clear, with the conversations it saved. */
  cleared?: { at: string; conversations: string[] }
  ended: boolean
}

export const initialPg: PgState = { seen: {}, panes: {}, brain: [], threads: {}, events: [], ended: false }

export type PgAction =
  | { type: 'sent'; source: string; text: string; sttConf?: number; at: string; key: string; files?: Attachment[] }
  | { type: 'unsent'; source: string; key: string }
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
      return { ...s, panes: push(s.panes, a.source, { key: a.key, at: a.at, from: 'operator', text: a.text, sttConf: a.sttConf, pending: true, files: a.files }) }
    // The request failed: the line goes. If the server did get the message, its event puts it back.
    case 'unsent':
      return { ...s, panes: { ...s.panes, [a.source]: (s.panes[a.source] ?? []).filter((l) => l.key !== a.key) } }
    case 'event': {
      const ev = a.ev
      if (s.seen[ev.seq]) return s
      // A clear starts the record again (its conversations are saved: the page links them).
      if (ev.kind === 'system' && ev.cause === 'clear') {
        return { ...initialPg, seen: { [ev.seq]: true }, events: [ev], cleared: { at: ev.at, conversations: ev.conversations ?? [] } }
      }
      let panes = s.panes
      let brain = s.brain
      let threads = s.threads
      // The run records what the page sent, so a page that comes back shows it again; a line shown as sent is
      // replaced where it stands.
      if (ev.message) {
        const m = ev.message
        const line: PaneLine = { key: `e${ev.seq}.in`, at: m.at, from: 'operator', text: m.text, sttConf: m.stt_conf || undefined, heard: m.spoken || undefined, files: m.files ?? undefined }
        const lines = panes[m.source] ?? []
        const i = lines.findIndex((l) => l.pending && l.text === m.text)
        panes = i < 0 ? push(panes, m.source, line) : { ...panes, [m.source]: lines.map((l, j) => (j === i ? line : l)) }
      }
      // A setup change shows in every chat with lines: the session goes on with the old one.
      if (ev.kind === 'system') {
        for (const src of Object.keys(panes)) {
          panes = push(panes, src, { key: `e${ev.seq}.sys.${src}`, at: ev.at, from: 'system', text: ev.note ? ev.note.charAt(0).toUpperCase() + ev.note.slice(1) : 'The setup changed' })
        }
      }
      if (ev.kind === 'brain' && ev.item) {
        brain = [...brain, { key: `e${ev.seq}.b`, at: ev.at, from: 'brain', text: '', item: ev.item, thread: ev.item.thread || undefined }]
      }
      if (ev.live) {
        panes = push(panes, ev.live.source, { key: `e${ev.seq}.live`, at: ev.at, from: 'system', text: ev.live.active ? 'Call started' : 'Call ended' })
      }
      ev.deliveries.forEach((d, i) => {
        panes = push(panes, d.target, { key: `e${ev.seq}.${i}`, at: ev.at, from: 'assistant', text: d.text, kind: d.kind, bubble: d.bubble, note: d.note, speech: d.speech ?? undefined, files: d.files ?? undefined })
      })
      // The tasks a turn gave the brain show where they were asked for, and their threads' lines follow them there.
      const asked = ev.message?.source ?? ev.deliveries[0]?.target
      if (asked) {
        for (const [i, t] of ev.tasks.entries()) {
          if (!threads[t.thread]) threads = { ...threads, [t.thread]: asked }
          panes = push(panes, asked, { key: `e${ev.seq}.t${i}`, at: ev.at, from: 'task', text: t.text, thread: t.thread, ran: t.ran, note: !t.new })
        }
      }
      return { ...s, seen: { ...s.seen, [ev.seq]: true }, panes, brain, threads, events: [...s.events, ev].sort((x, y) => x.seq - y.seq) }
    }
  }
}

/**
 * A source's chat: its lines with the brain's in between, by time. A brain line shows in the chat its thread's task
 * was asked in; one whose thread came from elsewhere (an event, a routine, a wake) shows in every chat.
 */
export function chatLines(s: PgState, source: string): PaneLine[] {
  const own = s.panes[source] ?? []
  const brain = s.brain.filter((l) => !l.thread || !s.threads[l.thread] || s.threads[l.thread] === source)
  if (brain.length === 0) return own
  const t = (l: PaneLine) => Date.parse(l.at) || 0
  // Stable: lines at the same time keep their order, and the brain's come after the turn that started them.
  return [...own.map((l, i) => ({ l, i, k: 0 })), ...brain.map((l, i) => ({ l, i, k: 1 }))]
    .sort((a, b) => t(a.l) - t(b.l) || a.k - b.k || a.i - b.i)
    .map((x) => x.l)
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
