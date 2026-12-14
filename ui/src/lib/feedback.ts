import type { FeedbackState } from '@/api/client'

/**
 * Suggested labels (docs/console.md, "Feedback"). The API takes any label (lower case, at most 40 characters, no
 * commas); there is no stored list yet, so these are offered next to the ones already used.
 */
export const DEFAULT_LABELS = ['tone', 'too long', 'wrong source', 'wrong fact', 'should not have asked', 'missed it', 'too slow']

export const STATE_LABEL: Record<FeedbackState, string> = {
  open: 'Open',
  acknowledged: 'Acknowledged',
  resolved: 'Resolved',
  wont_fix: "Won't fix",
}

export const STATE_COLOR: Record<FeedbackState, string> = {
  open: 'time',
  acknowledged: 'indigo',
  resolved: 'location',
  wont_fix: 'gray',
}

/** The state changes offered from a state; resolved and won't fix take a resolution note. */
export function nextStates(s: FeedbackState): FeedbackState[] {
  switch (s) {
    case 'open':
      return ['acknowledged', 'resolved', 'wont_fix']
    case 'acknowledged':
      return ['resolved', 'wont_fix', 'open']
    default:
      return ['open']
  }
}

export const needsNote = (s: FeedbackState) => s === 'resolved' || s === 'wont_fix'

/** Label suggestions: the defaults, then those in use, without repeats. */
export function labelOptions(used: string[][]): string[] {
  return [...new Set([...DEFAULT_LABELS, ...used.flat()])]
}
