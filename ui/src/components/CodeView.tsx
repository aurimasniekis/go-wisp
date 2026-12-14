import { ScrollArea } from '@mantine/core'
import { useMemo } from 'react'
import { tokenize, type CodeLang } from '@/lib/highlight'

/** Read-only code, highlighted: React elements from tokens, so no HTML is ever parsed. */
export function CodeView({ code, lang, mah = 360, label }: { code: string; lang: CodeLang; mah?: number | string; label?: string }) {
  const tokens = useMemo(() => tokenize(code, lang), [code, lang])
  return (
    <ScrollArea.Autosize mah={mah} type="auto">
      <pre className="wisp-code" aria-label={label}>
        <code>{tokens.map((t, i) => (t.className ? <span key={i} className={`th-${t.className}`}>{t.value}</span> : t.value))}</code>
      </pre>
    </ScrollArea.Autosize>
  )
}
