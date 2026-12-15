/** Query keys of an operator's memory: everything under memoryKey(operator), so one invalidation refreshes it all. */
export const memoryKey = (operator: string) => ['memory', operator] as const
export const noteKey = (operator: string, path: string) => ['memory', operator, 'note', path] as const
export const logKey = (operator: string) => ['memory', operator, 'log'] as const
export const dreamsKey = (operator: string) => ['memory', operator, 'dreams'] as const
export const dreamKey = (operator: string, id: string) => ['memory', operator, 'dream', id] as const

/** Who made a revision, in words: the dreamer, or the account that edited it. */
export function authorLabel(author: string | undefined): string {
  if (!author) return 'unknown'
  if (author === 'dreamer') return 'a dream'
  return author
}

/** A new note's text: the frontmatter to fill in. */
export const NEW_NOTE = `---
name: 
description: 
type: user
pinned: true
---

`
