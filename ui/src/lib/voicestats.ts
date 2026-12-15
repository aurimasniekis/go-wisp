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
  /** How long each answer's audio took to make (0 for a stored line). */
  tts: number[]
}

const ms = (it: Item) => Date.parse(it.ts)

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
  const spoken = sorted.filter((i) => i.type === 'speech.spoken')
  if (connected) {
    const t0 = ms(connected)
    out.firstHeard = ms(heard[0]) - t0
    const first = spoken[0]
    if (first && ms(first) < ms(heard[0])) out.greeting = ms(first) - t0
  }
  for (const [n, h] of heard.entries()) {
    const d = dataOf(h)
    if (typeof d.commit_ms === 'number') out.commits.push(d.commit_ms)
    const next = heard[n + 1] ? ms(heard[n + 1]) : Infinity
    const answer = spoken.find((s) => ms(s) >= ms(h) && ms(s) < next)
    if (answer) out.answers.push(ms(answer) - ms(h))
  }
  for (const s of spoken) {
    const d = dataOf(s)
    if (typeof d.took_ms === 'number') out.tts.push(d.cached ? 0 : d.took_ms)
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
