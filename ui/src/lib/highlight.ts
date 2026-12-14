import { createHighlighter, type HighlightToken } from '@tanstack/highlight/core'
import { html } from '@tanstack/highlight/languages/html'
import { json } from '@tanstack/highlight/languages/json'
import { markdown } from '@tanstack/highlight/languages/markdown'

/**
 * Syntax highlighting with @tanstack/highlight (as go-spaceman): JSON for records, Markdown for prompts, and HTML for
 * the Front's tag-shaped envelopes and outputs. Tokens get `th-<kind>` classes, coloured in theme/global.css.
 */
export type CodeLang = 'json' | 'markdown' | 'html'

const highlighter = createHighlighter({ languages: [json, markdown, html] })

/** Past this, text is shown plain: tokenizing is synchronous. */
const MAX = 200_000

export function tokenize(code: string, lang: CodeLang): HighlightToken[] {
  if (code.length > MAX) return [{ value: code }]
  return highlighter.tokenize(code, { lang }).tokens
}

/** A value as pretty JSON. */
export const prettyJSON = (v: unknown) => JSON.stringify(v ?? null, null, 2)
