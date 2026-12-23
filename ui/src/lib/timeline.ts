import type { Item } from '@/api/client'

/**
 * A conversation's items (in id order) arranged for reading (docs/console.md, "Conversations"): each Front turn with
 * what came in, what it delivered and the rest of its span; each brain session, by thread, with its turns and their
 * tool calls; and the items that belong to neither.
 */

/** A Front turn: everything in one span the Front worked on. */
export interface FrontTurn {
  kind: 'turn'
  span: string
  /** The front.turn item (its envelope), if it was recorded. */
  turn?: Item
  /** What the turn answered: the operator's messages and the brain's notes. */
  inputs: Item[]
  /** What it delivered or handed over (front.block). */
  blocks: Item[]
  /** What went wrong or was changed: rejected answers, guards and problems. */
  notices: Item[]
  /** Thinking, raw output and anything else in the span. */
  details: Item[]
  /** Speech heard (speech to text) and spoken (text to speech), with their audio. */
  speech: Item[]
  first: Item
}

/** One brain turn (the span a brain.turn item starts). */
export interface BrainTurn {
  span: string
  turn?: Item
  thinking: Item[]
  tools: Item[]
  notes: Item[]
  problems: Item[]
  end?: Item
  other: Item[]
}

/** A brain session, by thread. */
export interface BrainThread {
  kind: 'brain'
  thread: string
  session?: Item
  /** Wakes, routes, holds and questions outside a turn. */
  events: Item[]
  turns: BrainTurn[]
  problems: Item[]
  end?: Item
  first: Item
}

export interface Loose {
  kind: 'item'
  item: Item
}

export type Entry = FrontTurn | BrainThread | Loose

const NOTICES = new Set(['front.rejected', 'front.problem', 'runtime.guard', 'speech.problem', 'telegram.problem', 'gateway.problem', 'gateway.redirect'])

/**
 * `sessions` are the Front sessions the turns ran in (they belong to no one conversation, so they are not among the
 * items): each goes before the first turn that ran in it.
 */
export function buildTimeline(items: Item[], sessions: Item[] = []): Entry[] {
  // Spans a brain.turn started, and spans the Front or the operator worked in.
  const brainSpans = new Map<string, string>()
  const frontSpans = new Set<string>()
  for (const it of items) {
    if (!it.span) continue
    if (it.type === 'brain.turn') brainSpans.set(it.span, it.thread ?? '')
    // A session's span holds only its front.session item: it reads as one line, not as a turn.
    else if (it.type !== 'front.session' && (it.type.startsWith('front.') || it.type.startsWith('operator.'))) frontSpans.add(it.span)
  }

  const out: Entry[] = []
  const turns = new Map<string, FrontTurn>()
  const threads = new Map<string, BrainThread>()

  const thread = (key: string, first: Item): BrainThread => {
    let t = threads.get(key)
    if (!t) {
      t = { kind: 'brain', thread: key, events: [], turns: [], problems: [], first }
      threads.set(key, t)
      out.push(t)
    }
    return t
  }

  for (const it of items) {
    const span = it.span ?? ''
    if (span && brainSpans.has(span)) {
      const t = thread(it.thread || brainSpans.get(span) || '', it)
      // The session's start and end belong to it, even when a turn recorded them.
      if (it.type === 'brain.end') { t.end = it; continue }
      if (it.type === 'brain.session') { t.session = it; continue }
      let bt = t.turns.find((x) => x.span === span)
      if (!bt) {
        bt = { span, thinking: [], tools: [], notes: [], problems: [], other: [] }
        t.turns.push(bt)
      }
      switch (it.type) {
        case 'brain.turn': bt.turn = it; break
        case 'brain.thinking': bt.thinking.push(it); break
        case 'brain.tool_call': bt.tools.push(it); break
        case 'brain.note': bt.notes.push(it); break
        case 'brain.problem': bt.problems.push(it); break
        case 'brain.turn_end': bt.end = it; break
        default: bt.other.push(it)
      }
      continue
    }
    if (span && frontSpans.has(span)) {
      let ft = turns.get(span)
      if (!ft) {
        ft = { kind: 'turn', span, inputs: [], blocks: [], notices: [], details: [], speech: [], first: it }
        turns.set(span, ft)
        out.push(ft)
      }
      if (it.type === 'front.turn') ft.turn = it
      else if (it.type === 'operator.message' || it.type === 'brain.note') ft.inputs.push(it)
      else if (it.type === 'front.block') ft.blocks.push(it)
      else if (it.type === 'speech.heard' || it.type === 'speech.spoken') ft.speech.push(it)
      else if (NOTICES.has(it.type)) ft.notices.push(it)
      else ft.details.push(it)
      continue
    }
    if (it.type === 'brain.paused') continue // what a session waits for is on its own page
    if (it.thread && it.type.startsWith('brain.')) {
      const t = thread(it.thread, it)
      if (it.type === 'brain.session') t.session = it
      else if (it.type === 'brain.end') t.end = it
      else if (it.type === 'brain.problem') t.problems.push(it)
      else t.events.push(it)
      continue
    }
    out.push({ kind: 'item', item: it })
  }
  attachHeard(out)
  if (!sessions.length) return out
  const bySpan = new Map(sessions.map((s) => [s.span ?? '', s]))
  const placed = new Set<string>()
  return out.flatMap((e): Entry[] => {
    const parent = e.kind === 'turn' ? e.turn?.parent : undefined
    const s = parent ? bySpan.get(parent) : undefined
    if (!s || !parent || placed.has(parent)) return [e]
    placed.add(parent)
    return [{ kind: 'item', item: s }, e]
  })
}

/** The item's data as an object (items read back hold it as JSON). */
export function dataOf(it: Item): Record<string, unknown> {
  const d = it.data
  return d && typeof d === 'object' && !Array.isArray(d) ? (d as Record<string, unknown>) : {}
}

export const str = (v: unknown): string => (typeof v === 'string' ? v : v === undefined || v === null ? '' : String(v))

/** Whether an item reports something that went wrong. */
export function isProblem(it: Item): boolean {
  if (it.type === 'front.problem' || it.type === 'brain.problem' || it.type === 'brain.unrouted') return true
  const d = dataOf(it)
  return (it.type === 'brain.tool_call' && d.is_error === true) || (it.type === 'brain.turn_end' && !!str(d.error))
}

/** Every item id inside an entry, for counting the feedback on it. */
export function entryItems(e: Entry): Item[] {
  switch (e.kind) {
    case 'item':
      return [e.item]
    case 'turn':
      return [...(e.turn ? [e.turn] : []), ...e.inputs, ...e.speech, ...e.blocks, ...e.notices, ...e.details]
    case 'brain':
      return [
        ...(e.session ? [e.session] : []), ...e.events, ...e.problems, ...(e.end ? [e.end] : []),
        ...e.turns.flatMap((t) => [...(t.turn ? [t.turn] : []), ...t.thinking, ...t.tools, ...t.notes, ...t.problems, ...(t.end ? [t.end] : []), ...t.other]),
      ]
  }
}

/**
 * A call's transcripts are recorded before the Front turn they start (they have no span): each joins the next turn
 * whose operator message is its text.
 */
function attachHeard(out: Entry[]) {
  for (let i = 0; i < out.length; i++) {
    const e = out[i]
    if (e.kind !== 'item' || e.item.type !== 'speech.heard') continue
    const text = str(dataOf(e.item).text)
    const turn = out.slice(i + 1, i + 6).find((t): t is FrontTurn => t.kind === 'turn' && t.inputs.some((m) => m.type === 'operator.message' && str(dataOf(m).text) === text))
    if (!turn) continue
    turn.speech.unshift(e.item)
    out.splice(i, 1)
    i--
  }
}
