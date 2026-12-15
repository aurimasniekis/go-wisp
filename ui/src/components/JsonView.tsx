import { ActionIcon, Box, CopyButton, Group, ScrollArea, SegmentedControl, Tooltip, UnstyledButton } from '@mantine/core'
import { IconCheck, IconChevronDown, IconChevronRight, IconCopy } from '@tabler/icons-react'
import { useState } from 'react'
import { CodeView } from '@/components/CodeView'
import { prettyJSON } from '@/lib/highlight'
import classes from './JsonView.module.css'

type Json = null | boolean | number | string | Json[] | { [k: string]: Json }

/** A string that holds JSON (an object or an array), parsed; tools often return their JSON as text. */
function inner(s: string): Json | undefined {
  const t = s.trim()
  if (!(t.startsWith('{') && t.endsWith('}')) && !(t.startsWith('[') && t.endsWith(']'))) return undefined
  try {
    return JSON.parse(t) as Json
  } catch {
    return undefined
  }
}

/**
 * Text as JSON, when it is an object or an array, with JSON inside strings (an MCP result's text) opened too;
 * undefined when it is not JSON.
 */
export function parseJSON(text: string): Json | undefined {
  const v = inner(text)
  return v === undefined ? undefined : open(v, 0)
}

function open(v: Json, depth: number): Json {
  if (depth > 4) return v
  if (typeof v === 'string') {
    const j = v.length > 1 ? inner(v) : undefined
    return j === undefined ? v : open(j, depth + 1)
  }
  if (Array.isArray(v)) return v.map((x) => open(x, depth + 1))
  if (v && typeof v === 'object') return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, open(x, depth + 1)]))
  return v
}

/**
 * JSON laid out with line breaks and indents even when it does not parse: a record cut short ("…" at its end) still
 * reads as JSON. Strings are kept as they are.
 */
export function formatPartialJSON(text: string): string {
  let out = ''
  let depth = 0
  let inStr = false
  let esc = false
  const nl = () => `\n${'  '.repeat(Math.max(0, depth))}`
  for (const c of text.trim()) {
    if (inStr) {
      out += c
      if (esc) esc = false
      else if (c === '\\') esc = true
      else if (c === '"') inStr = false
      continue
    }
    switch (c) {
      case '"': inStr = true; out += c; break
      case '{': case '[': depth++; out += c + nl(); break
      case '}': case ']': depth--; out += nl() + c; break
      case ',': out += c + nl(); break
      case ':': out += ': '; break
      case ' ': case '\n': case '\r': case '\t': break
      default: out += c
    }
  }
  return out
}

/** JSON in a few words: an object's first keys, an array's length, a short value as it is. */
export function jsonSummary(v: unknown, max = 6): string {
  if (Array.isArray(v)) return `[${v.length} item${v.length === 1 ? '' : 's'}]`
  if (v && typeof v === 'object') {
    const keys = Object.keys(v)
    return `{ ${keys.slice(0, max).join(', ')}${keys.length > max ? `, … ${keys.length - max} more` : ''} }`
  }
  const s = JSON.stringify(v) ?? ''
  return s.length > 80 ? `${s.slice(0, 80)}…` : s
}

const LONG = 240

function Leaf({ v }: { v: Json }) {
  const [all, setAll] = useState(false)
  if (typeof v === 'string') {
    const cut = !all && v.length > LONG
    return (
      <span className="th-string">
        "{cut ? v.slice(0, LONG) : v}"
        {cut && <UnstyledButton component="span" className={classes.more} onClick={() => setAll(true)}> … {(v.length - LONG).toLocaleString()} more</UnstyledButton>}
      </span>
    )
  }
  if (typeof v === 'number') return <span className="th-number">{v}</span>
  return <span className="th-keyword">{String(v)}</span>
}

function Node({ name, v, depth, open: startOpen }: { name?: string; v: Json; depth: number; open: number }) {
  const branch = v !== null && typeof v === 'object'
  const [open, setOpen] = useState(depth < startOpen)
  const key = name !== undefined && <span className="th-property">{name}</span>
  if (!branch) {
    return (
      <div className={classes.row}>
        {key}{key && <span className="th-operator">: </span>}<Leaf v={v} />
      </div>
    )
  }
  const entries: [string, Json][] = Array.isArray(v) ? v.map((x, i) => [String(i), x]) : Object.entries(v)
  const [l, r] = Array.isArray(v) ? ['[', ']'] : ['{', '}']
  if (entries.length === 0) {
    return <div className={classes.row}>{key}{key && <span className="th-operator">: </span>}<span className="th-operator">{l}{r}</span></div>
  }
  return (
    <div>
      <UnstyledButton className={classes.toggle} onClick={() => setOpen((o) => !o)} aria-expanded={open}>
        {open ? <IconChevronDown size={12} /> : <IconChevronRight size={12} />}
        {key}{key && <span className="th-operator">: </span>}
        <span className="th-operator">{l}</span>
        {!open && <span className={classes.summary}>{Array.isArray(v) ? `${entries.length} item${entries.length === 1 ? '' : 's'}` : entries.map(([k]) => k).slice(0, 5).join(', ') + (entries.length > 5 ? ', …' : '')}</span>}
        {!open && <span className="th-operator">{r}</span>}
      </UnstyledButton>
      {open && (
        <>
          <div className={classes.children}>
            {entries.map(([k, x]) => <Node key={k} name={Array.isArray(v) ? undefined : k} v={x} depth={depth + 1} open={startOpen} />)}
          </div>
          <div className={classes.row}><span className="th-operator">{r}</span></div>
        </>
      )}
    </div>
  )
}

/**
 * A JSON value as a tree (objects and arrays fold, long strings clip) or as formatted JSON, with a copy button.
 * `open` is how many levels start unfolded.
 */
export function JsonView({ value, open = 2, mah = 360, label }: { value: unknown; open?: number; mah?: number | string; label?: string }) {
  const [mode, setMode] = useState<'tree' | 'json'>('tree')
  const text = prettyJSON(value)
  return (
    <Box className={classes.box}>
      <Group gap={4} className={classes.tools}>
        <SegmentedControl size="xs" value={mode} onChange={(m) => setMode(m as 'tree' | 'json')} aria-label={label ? `${label} view` : 'View'}
          data={[{ value: 'tree', label: 'Tree' }, { value: 'json', label: 'JSON' }]} />
        <CopyButton value={text} timeout={1500}>
          {({ copied, copy }) => (
            <Tooltip label={copied ? 'Copied' : 'Copy the JSON'}>
              <ActionIcon size="sm" variant="subtle" color={copied ? 'location' : 'gray'} onClick={copy} aria-label="Copy the JSON">
                {copied ? <IconCheck size={14} /> : <IconCopy size={14} />}
              </ActionIcon>
            </Tooltip>
          )}
        </CopyButton>
      </Group>
      {mode === 'json'
        ? <CodeView code={text} lang="json" mah={mah} label={label} />
        : (
            <ScrollArea.Autosize mah={mah} type="auto">
              <div className={`wisp-code ${classes.tree}`} aria-label={label}><Node v={value as Json} depth={0} open={open} /></div>
            </ScrollArea.Autosize>
          )}
    </Box>
  )
}
