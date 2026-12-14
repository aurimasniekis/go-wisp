import type { QueryKey } from '@tanstack/react-query'

/**
 * Query keys. Each starts with the change feed's type (or the family it invalidates), so lib/watch.ts can invalidate
 * by prefix: ['config', kind] covers a kind's list and each of its resources.
 */
export const keys = {
  system: ['system'] as const,
  config: (kind: string) => ['config', kind] as const,
  resource: (kind: string, id: string) => ['config', kind, id] as const,
  prompts: ['prompts'] as const,
  prompt: (id: string) => ['prompts', id] as const,
  promptDiff: (id: string, from: string, to: string) => ['prompts', id, 'diff', from, to] as const,
  secrets: ['secrets'] as const,
  conversations: (filters: object) => ['conversations', filters] as const,
  conversation: (id: string) => ['conversation', id] as const,
  feedback: (filters: object) => ['feedback', filters] as const,
} satisfies Record<string, QueryKey | ((...a: never[]) => QueryKey)>
