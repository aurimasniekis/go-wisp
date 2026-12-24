import type { Item } from '@/api/client'
import { fmtBytes, fmtCost, fmtMs } from './format'
import type { CodeLang } from './highlight'
import { dataOf, str } from './timeline'

/**
 * A one-line title and an optional text for any item, for the timeline's compact rows; `lang` highlights the text (the
 * Front's and the brain's envelopes and outputs are tag-shaped).
 */
/**
 * A brain.note item's note. The brain records the note it wrote as its Go struct (Text, Kind, ID); the Front records
 * the note it was handed (text, kind, short) when the turn's notes reach it.
 */
export function noteOf(it: Item): { text: string; kind: string; urgency: string; content: string; via: string; written: boolean } {
  const d = dataOf(it)
  const pick = (k: string) => str(d[k]) || str(d[k[0].toUpperCase() + k.slice(1)])
  return { text: pick('text'), kind: pick('kind'), urgency: pick('urgency'), content: pick('content'), via: pick('via'), written: 'ID' in d || 'Text' in d }
}

export function describe(it: Item): { title: string; text?: string; lang?: CodeLang } {
  const d = dataOf(it)
  switch (it.type) {
    case 'operator.message':
      return { title: `Operator on ${it.source || 'a source'}`, text: str(d.text) }
    case 'brain.note': {
      const n = noteOf(it)
      const how = n.kind ? ` (${n.kind}${n.urgency ? `, ${n.urgency}` : ''})` : ''
      return { title: n.written ? `Note written${how}` : `Note to the Front${how}`, text: n.content ? `${n.text}\n\n${n.content}` : n.text }
    }
    case 'speech.heard': {
      const live = str(d.mode) === 'live'
      // A live transcript: how long the speech took and how long after the last words it came (older items: took_ms
      // ran from the recognizer's start, so it is left out). A voice note: how long transcribing took.
      const timing = live
        ? `${typeof d.speech_ms === 'number' ? ` · ${fmtMs(d.speech_ms)} of speech` : ''}${typeof d.commit_ms === 'number' ? ` · transcript ${fmtMs(d.commit_ms)} after the last words` : ''}`
        : typeof d.took_ms === 'number' ? ` · ${fmtMs(d.took_ms)}` : ''
      return { title: `Heard${d.simulated ? ' (simulated)' : ''}${d.provider && !d.simulated ? ` · ${str(d.provider)}` : ''}${timing}`, text: str(d.text) }
    }
    case 'speech.spoken':
      return { title: `Spoken${d.cached ? ' (stored voice line)' : str(d.mode) === 'stream' ? ' (streamed)' : ''} · ${str(d.provider)}${d.voice ? ` · voice ${str(d.voice)}` : ''}${typeof d.first_audio_ms === 'number' ? ` · first audio ${fmtMs(d.first_audio_ms)}` : ''}${typeof d.took_ms === 'number' ? ` · ${typeof d.first_audio_ms === 'number' ? 'all ' : ''}${fmtMs(d.took_ms)}` : ''}`, text: str(d.text) }
    case 'speech.problem':
      return { title: `Speech problem · ${str(d.side) === 'tts' ? 'text to speech' : 'speech to text'}${d.provider ? ` · ${str(d.provider)}` : ''}`, text: `${str(d.error)}${d.action ? ` (${str(d.action)})` : ''}` }
    case 'telegram.message':
      return { title: `Telegram ${str(d.direction) === 'out' ? 'sent' : 'received'} ${str(d.kind) || 'message'}${typeof d.chars === 'number' ? ` · ${d.chars} characters` : ''}${typeof d.duration_s === 'number' ? ` · ${d.duration_s} s` : ''}` }
    case 'telegram.call':
      return { title: `Call ${str(d.direction) === 'out' ? 'out' : 'in'}: ${str(d.state).replace('_', ' ')}${d.side ? ` (${str(d.side) === 'tts' ? 'text to speech' : 'speech to text'})` : ''}${typeof d.duration_s === 'number' && d.duration_s > 0 ? ` · ${d.duration_s} s` : ''}`, text: str(d.reason) || str(d.opening) || undefined }
    case 'telegram.file':
      return { title: `Telegram: kept a ${str(d.kind)}, ${str(d.name)} (${fmtBytes(d.size)})`, text: str(d.attachment) }
    case 'telegram.ignored':
      return { title: `Telegram: ignored a ${str(d.kind) || 'message'} from user ${str(d.user)}`, text: str(d.why) }
    case 'gateway.inbox':
      return { title: d.done ? 'Telegram: done with a received message' : `Telegram: a ${str(d.kind) || 'received'} message is waiting to be taken in` }
    case 'telegram.unheard':
      return { title: `Telegram: a voice note without words (${str(d.reason)})`, text: str(d.line) }
    case 'gateway.untaken':
      return { title: 'A message that no assistant took', text: str(d.text) }
    case 'gateway.companion':
      return { title: `A call's text, sent to ${str(d.target)} instead`, text: str(d.text) }
    case 'gateway.redirect':
      return { title: `Shown in the web chat, meant for ${str(d.target)}`, text: [str(d.text), d.error ? `The send failed: ${str(d.error)}` : ''].filter(Boolean).join('\n\n') }
    case 'telegram.problem':
    case 'gateway.problem':
      return { title: `Gateway problem${d.what ? `: ${str(d.what)}` : d.target ? ` → ${str(d.target)}` : ''}`, text: str(d.error) }
    case 'front.session':
      return { title: `Front session started: ${str(d.model)}${d.prompt_ref ? `, prompt ${str(d.prompt_ref)}` : ''}${d.persona ? `, persona ${str(d.persona)}` : ''}` }
    case 'front.turn':
      return { title: d.retry ? 'Envelope, retried on a fresh session' : 'Envelope', text: str(d.envelope), lang: 'html' }
    case 'front.restart':
      return { title: `Front session ${d.reason === 'compacted' ? 'compacted its context' : 'failed'}: the next turn starts a fresh one, with a recap of ${str(d.recap)} lines` }
    case 'front.thinking':
    case 'brain.thinking':
      return { title: 'Thinking', text: str(d.text) }
    case 'front.output': {
      const parts = [`first text ${fmtMs(d.ttft_ms)}`, `total ${fmtMs(d.total_ms)}`, fmtCost(d.cost_usd as number)]
      return { title: `Output · ${parts.join(' · ')}`, text: str(d.raw), lang: 'html' }
    }
    case 'front.rejected':
      return { title: 'Answer sent back', text: Array.isArray(d.problems) ? d.problems.map(str).join('\n') : str(d.raw) }
    case 'front.problem':
      return { title: 'Problem', text: str(d.problem) }
    case 'front.check':
      return { title: `Check ${str(d.check)} (${str(d.mode)}): ${str(d.kind)} → ${str(d.target)}`, text: Array.isArray(d.problems) ? d.problems.map(str).join('\n') : '' }
    case 'runtime.guard': {
      const b = (d.before ?? {}) as Record<string, unknown>
      const a = (d.after ?? {}) as Record<string, unknown>
      if (!d.before) {
        // A delivery the runtime added (the files of a note the Front only called about).
        const n = Array.isArray(d.files) ? d.files.length : 0
        return { title: `Guard: ${str(d.rule)}`, text: `${n} file${n === 1 ? '' : 's'} sent on their own → ${str(a.target)}` }
      }
      return { title: `Guard: ${str(d.rule)}`, text: `${str(b.kind)} → ${str(b.target)} became ${str(a.kind)} → ${str(a.target)}` }
    }
    case 'front.block':
      return { title: blockTitle(d), text: str(d.kind) === 'none' ? str(d.why) : str(d.text) }
    case 'operator.status':
      return { title: 'Status changed', text: Object.entries((d.status ?? {}) as Record<string, unknown>).map(([k, v]) => `${k}=${str(v)}`).join(', ') }
    case 'source.status':
      return { title: `${it.source || 'Source'} ${d.active ? 'went live' : 'ended'}` }
    case 'brain.session':
      return { title: `Session started (${str(d.origin) || 'brain'}${d.ability ? `, ${str(d.ability)}` : ''}${d.routine ? `, routine ${str(d.routine)}` : ''})`, text: str(d.purpose) }
    case 'brain.wake':
      return { title: `Woken by ${str(d.origin) || 'something'}${d.subject ? `: ${str(d.subject)}` : ''}${d.ref ? ` (${str(d.ref)})` : ''}`, text: str(d.text) || str(d.note) }
    case 'brain.route':
      return { title: `Routed: ${str(d.rule)}` }
    case 'brain.dropped': {
      const n = Array.isArray(d.wakes) ? d.wakes.length : 0
      return { title: `${n > 1 ? `${n} wakes` : 'A wake'} dropped, without a turn`, text: str(d.why) }
    }
    case 'brain.unrouted':
      return { title: 'Wake not routed', text: str(d.why) }
    case 'brain.hold': {
      const h = (d.hold ?? {}) as Record<string, unknown>
      return { title: `Hold ${str(d.event)}: ${str(d.kind)}`, text: str(h.note) || str(h.subject) || str(h.name) }
    }
    case 'brain.ask_end':
      return { title: `Question ${str(d.outcome)}`, text: [str(d.question), d.answer ? `Answer: ${str(d.answer)}` : ''].filter(Boolean).join('\n') }
    case 'brain.turn':
      return { title: d.resumed ? 'Turn (resumed)' : 'Turn', text: str(d.envelope), lang: 'html' }
    case 'brain.tool_call':
      return { title: toolName(str(d.name)), text: str(d.output) }
    case 'brain.turn_end': {
      const r = (d.result ?? {}) as Record<string, unknown>
      return { title: `Turn ended · ${fmtCost(r.cost_usd as number)}${typeof r.duration === 'number' ? ` · ${fmtMs(r.duration / 1e6)}` : ''}`, text: str(d.error) || str(r.text) }
    }
    case 'brain.turn_failed':
      return { title: d.retry ? 'Turn failed, tried again at once' : 'Turn failed' }
    case 'brain.problem':
      return { title: 'Problem', text: [str(d.error) || str(d.refused), Array.isArray(d.mcp) ? d.mcp.map(str).join(', ') : ''].filter(Boolean).join(': ') }
    case 'brain.worker':
      return { title: workerTitle(d), text: str(d.event) === 'started' ? str(d.goal) : str(d.event) === 'report' ? [str(d.text), Array.isArray(d.files) && d.files.length ? `Files: ${d.files.map(str).join(', ')}` : ''].filter(Boolean).join('\n\n') : str(((d.permission ?? {}) as Record<string, unknown>).summary) || undefined }
    case 'brain.restored':
      return { title: `Session restored after a restart (${str(d.state)})`, text: [d.interrupted ? 'Its last turn was cut short.' : '', Array.isArray(d.workers) && d.workers.length ? `Workers stopped: ${d.workers.map(str).join(', ')}` : ''].filter(Boolean).join('\n') || undefined }
    case 'brain.paused':
      return { title: Array.isArray(d.waits_for) ? `Waits for: ${d.waits_for.map(str).join(', ')}` : 'Waits for a message' }
    case 'front.advice':
      return { title: `${d.error ? 'No advice' : 'Advice'} for the Front · ${fmtCost(d.cost_usd as number)}`, text: [Array.isArray(d.problems) ? d.problems.map(str).join('\n') : '', str(d.advice) || str(d.error)].filter(Boolean).join('\n\n') }
    case 'front.fallback':
      return { title: `Fallback ${str(d.kind)}${d.target ? ` → ${str(d.target)}` : ''}`, text: str(d.text) }
    case 'brain.advice':
      return {
        title: `${d.error ? 'No advice' : 'Advice'}${d.rescue ? ' (rescue)' : ''} · ${fmtCost(d.cost_usd as number)}${Array.isArray(d.withdrawn) && d.withdrawn.length ? ` · ${d.withdrawn.length} note${d.withdrawn.length === 1 ? '' : 's'} withdrawn` : ''}`,
        text: [`Stuck: ${str(d.problem)}`, str(d.advice) || str(d.error)].filter(Boolean).join('\n\n'),
      }
    case 'brain.end':
      return { title: `Session ended${d.outcome === 'failed' ? ' (failed)' : ''} · ${str(d.turns)} turn${d.turns === 1 ? '' : 's'} · ${fmtCost(d.cost_usd as number)}`, text: str(d.summary) }
    default:
      return { title: it.type }
  }
}

/** A brain.worker item: what the worker did. */
function workerTitle(d: Record<string, unknown>): string {
  const w = `Worker ${str(d.worker)}`
  switch (str(d.event)) {
    case 'started': return `${w} started`
    case 'turn': return `${w} ended turn ${str(d.turn)}`
    case 'blocked': return `${w} waits on a ${str(d.blocked_on) || 'dialog'}`
    case 'permission': return `${w} asks permission`
    case 'decided': return `${w}: permission ${d.allowed ? 'allowed' : 'denied'}`
    case 'report': return `${w} ${str(d.report) === 'result' ? 'reported its result' : str(d.report) === 'question' ? 'asks a question' : 'reports progress'}`
    case 'finished': return `${w} ended (${str(d.reason) || 'finished'}${typeof d.exit_code === 'number' ? `, exit ${d.exit_code}` : ''})`
    default: return `${w}: ${str(d.event)}`
  }
}

export function blockTitle(d: Record<string, unknown>): string {
  const kind = str(d.kind)
  if (kind === 'task') return `Task for the brain${d.ability ? ` (${str(d.ability)})` : ''}`
  const end = d.hangup ? ', then hung up' : ''
  if (kind === 'none') return `No reply${end}`
  return `${kind || 'block'}${d.target ? ` → ${str(d.target)}` : ''}${end}`
}

/** mcp__server__tool reads as server · tool. */
export function toolName(n: string): string {
  const m = /^mcp__(.+?)__(.+)$/.exec(n)
  return m ? `${m[1]} · ${m[2]}` : n || 'tool'
}
