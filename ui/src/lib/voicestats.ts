import type { Item } from '@/api/client'
import { dataOf, str } from './timeline'

/** A live call's timings, from its items (all in ms). */
export interface CallStats {
  /** From the call connecting to the greeting starting to play, and to the operator's first words being heard. */
  greeting?: number
  firstHeard?: number
  /** One per thing the operator said that got a spoken answer: from the final transcript to the answer's audio. */
  answers: number[]
  /** How long after the operator's last partial words the final transcript came (the recognizer's end of turn). */
  commits: number[]
  /** How long each answer's audio took to start: to its first streamed audio, or to make whole (0 for a stored line). */
  tts: number[]
}

const ms = (it: Item) => Date.parse(it.ts)

/**
 * When a spoken line started playing. A streamed line is recorded once it has all arrived, but played from its first
 * audio; a whole line is recorded as it starts playing.
 */
function playedAt(it: Item): number {
  const d = dataOf(it)
  if (str(d.mode) === 'stream' && typeof d.took_ms === 'number' && typeof d.first_audio_ms === 'number') return ms(it) - d.took_ms + d.first_audio_ms
  return ms(it)
}

/**
 * The timings of a call conversation, or undefined when it has no live speech. An answer is the first speech.spoken
 * after a speech.heard, before the next one; spoken lines with no heard before them (a greeting) are not answers.
 */
export function callStats(items: Item[]): CallStats | undefined {
  const sorted = [...items].sort((a, b) => ms(a) - ms(b))
  const heard = sorted.filter((i) => i.type === 'speech.heard' && str(dataOf(i).mode) === 'live')
  if (!heard.length) return undefined
  const connected = sorted.find((i) => i.type === 'telegram.call' && str(dataOf(i).state) === 'connected')
  const out: CallStats = { answers: [], commits: [], tts: [] }
  const spoken = sorted.filter((i) => i.type === 'speech.spoken').sort((a, b) => playedAt(a) - playedAt(b))
  if (connected) {
    const t0 = ms(connected)
    out.firstHeard = ms(heard[0]) - t0
    const first = spoken[0]
    if (first && playedAt(first) < ms(heard[0])) out.greeting = playedAt(first) - t0
  }
  for (const [n, h] of heard.entries()) {
    const d = dataOf(h)
    if (typeof d.commit_ms === 'number') out.commits.push(d.commit_ms)
    const next = heard[n + 1] ? ms(heard[n + 1]) : Infinity
    const answer = spoken.find((s) => playedAt(s) >= ms(h) && playedAt(s) < next)
    if (answer) out.answers.push(playedAt(answer) - ms(h))
  }
  for (const s of spoken) {
    const d = dataOf(s)
    const took = typeof d.first_audio_ms === 'number' ? d.first_audio_ms : d.took_ms
    if (typeof took === 'number') out.tts.push(d.cached ? 0 : took)
  }
  return out
}

/** The median and the largest of some timings. */
export function spread(xs: number[]): { median: number; max: number } | undefined {
  if (!xs.length) return undefined
  const s = [...xs].sort((a, b) => a - b)
  const mid = Math.floor(s.length / 2)
  return { median: s.length % 2 ? s[mid] : (s[mid - 1] + s[mid]) / 2, max: s[s.length - 1] }
}
