import { JsonInput, type JsonInputProps } from '@mantine/core'

/** Parses an editor's text as a JSON object: the document, or why it is not one. */
export function parseDoc(text: string): { doc?: Record<string, unknown>; error?: string } {
  try {
    const v: unknown = JSON.parse(text)
    if (!v || typeof v !== 'object' || Array.isArray(v)) return { error: 'The document must be a JSON object ({ … }).' }
    return { doc: v as Record<string, unknown> }
  } catch (e) {
    return { error: `Not valid JSON: ${e instanceof Error ? e.message : String(e)}` }
  }
}

/** A monospace JSON editor that checks the text as it is typed and formats it when it loses focus. */
export function JsonEditor(props: Omit<JsonInputProps, 'validationError' | 'formatOnBlur' | 'autosize'>) {
  return (
    <JsonInput className="mono" validationError="Not valid JSON" formatOnBlur autosize minRows={10} maxRows={32} spellCheck={false}
      styles={{ input: { fontSize: 'var(--mantine-font-size-xs)', lineHeight: 1.5 } }} {...props} />
  )
}
