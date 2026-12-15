import generated from './forms.gen.json'

/**
 * A configuration form (internal/setup/formgen): one per kind and settings document, derived from the Go types the
 * setup decodes into, so the inputs always match what is checked.
 */
export interface FormField {
  key?: string
  label: string
  doc?: string
  type: 'string' | 'text' | 'int' | 'number' | 'bool' | 'duration' | 'object' | 'list' | 'map' | 'json'
  /** Left out of the document when empty. */
  optional?: boolean
  enum?: string[]
  /** Names for enum values, for people. */
  labels?: Record<string, string>
  /** Usual values; others are allowed. */
  suggest?: string[]
  /** A kind (or "secret") whose ids the input offers. */
  ref?: string
  /** The value must be a ${NAME} secret reference. */
  secret?: boolean
  fields?: FormField[]
  item?: FormField
  keys?: string[]
}

export const FORMS = generated as unknown as Record<string, FormField>

/** The form of a kind, or of a settings document (`settings/<id>`). */
export function formOf(kind: string, id?: string): FormField | undefined {
  return FORMS[kind === 'settings' && id ? `settings/${id}` : kind]
}

const NS = { h: 3_600_000_000_000, m: 60_000_000_000, s: 1_000_000_000, ms: 1_000_000 } as const

/** Nanoseconds as Go prints a duration, shortest first: 90_000_000_000 is "1m30s". */
export function fmtDuration(ns: number): string {
  if (!ns) return ''
  let rest = Math.round(ns)
  let out = ''
  for (const u of ['h', 'm', 's'] as const) {
    const n = Math.floor(rest / NS[u])
    if (n) out += `${n}${u}`
    rest -= n * NS[u]
  }
  const ms = Math.round(rest / NS.ms)
  if (ms) out += `${ms}ms`
  return out || `${ns}ns`
}

/** "1m30s", "2h", "500ms", "1.5h" as nanoseconds; null when it is not a duration. */
export function parseDuration(text: string): number | null {
  const t = text.trim().replace(/\s+/g, '')
  if (t === '' || t === '0') return 0
  const re = /(\d+(?:\.\d+)?)(ms|h|m|s)/gy
  let total = 0
  let at = 0
  for (let m = re.exec(t); m; m = re.exec(t)) {
    total += Number(m[1]) * NS[m[2] as keyof typeof NS]
    at = re.lastIndex
  }
  return at === t.length && at > 0 ? Math.round(total) : null
}

/** Whether a value is empty: what an optional field leaves out of the document. */
export function isEmpty(v: unknown): boolean {
  if (v === undefined || v === null || v === '' || v === 0 || v === false) return true
  if (Array.isArray(v)) return v.length === 0
  if (typeof v === 'object') return Object.keys(v).length === 0
  return false
}

/** A new value of a field's type, for adding a list item or a map entry. */
export function blank(f: FormField): unknown {
  switch (f.type) {
    case 'string': case 'text': return f.enum?.[0] ?? ''
    case 'int': case 'number': case 'duration': return 0
    case 'bool': return false
    case 'list': return []
    case 'map': case 'json': return {}
    case 'object': return Object.fromEntries((f.fields ?? []).filter((c) => !c.optional && c.key).map((c) => [c.key!, blank(c)]))
  }
}

/** A ${NAME} secret reference's name, or null. */
export const secretName = (v: string) => /^\$\{([A-Z0-9_]+)\}$/.exec(v)?.[1] ?? null
