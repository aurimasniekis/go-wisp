import {
  ActionIcon, Autocomplete, Button, Card, Checkbox, Fieldset, Group, JsonInput, MultiSelect, NumberInput, Select, Stack, Switch, Tabs, TagsInput, Text, Textarea,
  TextInput, Tooltip,
} from '@mantine/core'
import { IconArrowDown, IconArrowUp, IconPlus, IconTrash } from '@tabler/icons-react'
import { useState } from 'react'
import { useResources, useSecrets } from '@/api/queries'
import { blank, fmtDuration, isEmpty, parseDuration, secretName, type FormField } from '@/lib/forms'
import { useUnsaved } from '@/lib/unsaved'

type Obj = Record<string, unknown>
const asObj = (v: unknown): Obj => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Obj) : {})
const asList = (v: unknown): unknown[] => (Array.isArray(v) ? v : [])

/**
 * A configuration document as a form (lib/forms.ts). Keys the form doesn't know are kept as they are; an optional
 * field left empty is taken out of the document.
 */
/**
 * A document's form. A document with groups (objects, and lists or maps of objects) shows each group on its own tab,
 * after a General tab with the plain fields, rather than all of them in one long column.
 */
export function DocForm({ form, value, onChange }: { form: FormField; value: Obj; onChange: (v: Obj) => void }) {
  const fields = form.fields ?? []
  const groups = fields.filter(isGroup)
  const plain = fields.filter((f) => !isGroup(f))
  const first = plain.length > 0 ? GENERAL : groups[0]?.key ?? GENERAL
  const [tab, setTab] = useState<string>(first)
  if (groups.length === 0 || fields.length < 3) return <ObjectFields fields={fields} value={value} onChange={onChange} />
  return (
    <Tabs value={tab} onChange={(v) => setTab(v ?? first)} keepMounted={false}>
      <Tabs.List mb="sm">
        {plain.length > 0 && <Tabs.Tab value={GENERAL}>General</Tabs.Tab>}
        {groups.map((g) => <Tabs.Tab key={g.key} value={g.key!}>{g.label}</Tabs.Tab>)}
      </Tabs.List>
      {plain.length > 0 && (
        <Tabs.Panel value={GENERAL}>
          <ObjectFields fields={plain} value={value} onChange={onChange} />
        </Tabs.Panel>
      )}
      {groups.map((g) => (
        <Tabs.Panel key={g.key} value={g.key!}>
          <Stack gap="sm">
            {g.doc && <Text size="sm" c="dimmed">{g.doc}</Text>}
            <ObjectFields fields={[{ ...g, doc: undefined }]} value={value} onChange={onChange} bare />
          </Stack>
        </Tabs.Panel>
      ))}
    </Tabs>
  )
}

const GENERAL = '__general'

/** A field that gets a tab of its own: an object, or a list or map of objects. */
function isGroup(f: FormField): boolean {
  return f.type === 'object' || ((f.type === 'list' || f.type === 'map') && f.item?.type === 'object')
}

function ObjectFields({ fields, value, onChange, bare = false }: { fields: FormField[]; value: Obj; onChange: (v: Obj) => void; bare?: boolean }) {
  return (
    <Stack gap="sm">
      {fields.map((f) => (
        <FieldInput key={f.key} f={f} bare={bare} value={value[f.key!]} onChange={(v) => {
          const next = { ...value }
          if (f.optional && isEmpty(v)) delete next[f.key!]
          else next[f.key!] = v
          onChange(next)
        }} />
      ))}
    </Stack>
  )
}

interface InputProps {
  f: FormField
  value: unknown
  onChange: (v: unknown) => void
  /** Without its label and description (inside a list or map row). */
  bare?: boolean
}

function FieldInput({ f, value, onChange, bare = false }: InputProps) {
  const label = bare ? undefined : f.label
  const description = bare ? undefined : f.doc
  switch (f.type) {
    case 'bool':
      return <Switch label={label ?? ''} description={description} checked={value === true} onChange={(e) => onChange(e.currentTarget.checked)} />
    case 'int':
    case 'number':
      return <NumberInput label={label} description={description} value={typeof value === 'number' ? value : ''} allowDecimal={f.type === 'number'}
        onChange={(v) => onChange(typeof v === 'number' ? v : 0)} />
    case 'duration':
      return <DurationInput label={label} description={description} value={typeof value === 'number' ? value : 0} onChange={onChange} />
    case 'text':
      return <Textarea label={label} description={description} autosize minRows={2} maxRows={12} value={typeof value === 'string' ? value : ''}
        onChange={(e) => onChange(e.currentTarget.value)} />
    case 'string':
      return <StringInput f={f} label={label} description={description} value={typeof value === 'string' ? value : ''} onChange={onChange} />
    case 'object':
      if (bare) return <ObjectFields fields={f.fields ?? []} value={asObj(value)} onChange={onChange} />
      return (
        <Fieldset legend={f.label} variant="filled">
          {f.doc && <Text size="xs" c="dimmed" mb="xs">{f.doc}</Text>}
          <ObjectFields fields={f.fields ?? []} value={asObj(value)} onChange={onChange} />
        </Fieldset>
      )
    case 'list':
      return <ListInput f={f} label={label} description={description} value={asList(value)} onChange={onChange} />
    case 'map':
      return <MapInput f={f} label={label} description={description} value={asObj(value)} onChange={onChange} />
    case 'json':
      return <JsonField label={label} description={description} value={value} onChange={onChange} />
  }
}

function StringInput({ f, label, description, value, onChange }: { f: FormField; label?: string; description?: string; value: string; onChange: (v: string) => void }) {
  if (f.enum) {
    return <Select label={label} description={description} data={withValue(f.enum, value)} value={value || null} clearable={f.optional}
      onChange={(v) => onChange(v ?? '')} />
  }
  if (f.secret) return <SecretInput label={label} description={description} value={value} onChange={onChange} />
  if (f.ref) return <RefSelect kind={f.ref} label={label} description={description} value={value} onChange={onChange} clearable={f.optional} />
  if (f.suggest) return <Autocomplete label={label} description={description} data={f.suggest} value={value} onChange={onChange} />
  return <TextInput label={label} description={description} value={value} onChange={(e) => onChange(e.currentTarget.value)} />
}

/** The options, with the current value kept when it is not among them (so nothing is lost by opening a form). */
const withValue = (data: string[], v: string) => (v && !data.includes(v) ? [...data, v] : data)

function useIds(kind: string): string[] {
  const q = useResources(kind)
  return (q.data ?? []).map((r) => r.id)
}

function RefSelect({ kind, label, description, value, onChange, clearable }: {
  kind: string; label?: string; description?: string; value: string; onChange: (v: string) => void; clearable?: boolean
}) {
  const ids = useIds(kind)
  return <Select label={label} description={description} data={withValue(ids, value)} value={value || null} searchable clearable={clearable}
    onChange={(v) => onChange(v ?? '')} />
}

function SecretInput({ label, description, value, onChange }: { label?: string; description?: string; value: string; onChange: (v: string) => void }) {
  const secrets = useSecrets()
  const refs = (secrets.data ?? []).map((s) => `\${${s.name}}`)
  const bad = value !== '' && !secretName(value)
  return <Autocomplete label={label} description={description ?? 'A secret reference, ${NAME}; set the value on the Secrets page.'}
    className="mono" data={refs} value={value} onChange={onChange} placeholder="${NAME}" error={bad ? 'Must be a secret reference, ${NAME}' : undefined} />
}

function DurationInput({ label, description, value, onChange }: { label?: string; description?: string; value: number; onChange: (v: number) => void }) {
  const [text, setText] = useState(fmtDuration(value))
  const parsed = parseDuration(text)
  // Follow outside changes (undo, reload) while the text matches nothing typed.
  if (parsed !== null && parsed !== value && fmtDuration(value) !== text) setText(fmtDuration(value))
  return <TextInput label={label} description={description} placeholder="e.g. 90s, 5m, 1h30m" value={text} className="mono"
    error={parsed === null ? 'A duration such as 90s, 5m or 1h30m' : undefined}
    onChange={(e) => {
      const t = e.currentTarget.value
      setText(t)
      const ns = parseDuration(t)
      if (ns !== null) onChange(ns)
    }} />
}

/** The value of a JSON text; undefined when it is not JSON. */
function parseJSON(text: string): unknown {
  try {
    return JSON.parse(text)
  } catch {
    return undefined
  }
}

function JsonField({ label, description, value, onChange }: { label?: string; description?: string; value: unknown; onChange: (v: unknown) => void }) {
  const [text, setText] = useState(() => (value === undefined ? '' : JSON.stringify(value, null, 2)))
  // Text that is not JSON yet is only here: the document has the last value that was.
  useUnsaved(text.trim() !== '' && parseJSON(text) === undefined)
  return <JsonInput label={label} description={description} className="mono" autosize minRows={3} formatOnBlur value={text} validationError="Not valid JSON"
    onChange={(t) => {
      setText(t)
      if (t.trim() === '') return onChange(undefined)
      try { onChange(JSON.parse(t)) } catch { /* shown by the input */ }
    }} />
}

function ListInput({ f, label, description, value, onChange }: { f: FormField; label?: string; description?: string; value: unknown[]; onChange: (v: unknown[]) => void }) {
  const item = f.item!
  if (item.type === 'string' && item.ref) return <RefMulti kind={item.ref} label={label} description={description} value={value as string[]} onChange={onChange} />
  if (item.type === 'string' && item.enum && item.enum.length <= 4) {
    return (
      <Checkbox.Group label={label} description={description} value={value as string[]} onChange={onChange}>
        <Group gap="md" mt={4}>{item.enum.map((v) => <Checkbox key={v} value={v} label={item.labels?.[v] ?? v} />)}</Group>
      </Checkbox.Group>
    )
  }
  if (item.type === 'string' && item.enum) {
    return <MultiSelect label={label} description={description} data={item.enum} value={value as string[]} onChange={onChange} />
  }
  if (item.type === 'string') {
    return <TagsInput label={label} description={description ?? 'Press Enter after each value.'} value={value as string[]} onChange={onChange} clearable />
  }
  const set = (i: number, v: unknown) => onChange(value.map((x, j) => (j === i ? v : x)))
  const move = (i: number, d: number) => {
    const next = [...value]
    ;[next[i], next[i + d]] = [next[i + d], next[i]]
    onChange(next)
  }
  const rows = value.map((v, i) => {
    const controls = (
      <Group gap={2} wrap="nowrap">
        <Tooltip label="Move up"><ActionIcon variant="subtle" size="sm" disabled={i === 0} onClick={() => move(i, -1)} aria-label="Move up"><IconArrowUp size={14} /></ActionIcon></Tooltip>
        <Tooltip label="Move down"><ActionIcon variant="subtle" size="sm" disabled={i === value.length - 1} onClick={() => move(i, 1)} aria-label="Move down"><IconArrowDown size={14} /></ActionIcon></Tooltip>
        <Tooltip label="Remove"><ActionIcon variant="subtle" size="sm" color="urgent" onClick={() => onChange(value.filter((_, j) => j !== i))} aria-label="Remove"><IconTrash size={14} /></ActionIcon></Tooltip>
      </Group>
    )
    if (item.type === 'object') {
      return (
        <Card key={i} withBorder p="xs">
          <Group justify="space-between" mb={6}>
            <Text size="sm" fw={500}>{itemTitle(item, v, i)}</Text>
            {controls}
          </Group>
          <FieldInput f={item} value={v} onChange={(x) => set(i, x)} bare />
        </Card>
      )
    }
    return (
      <Group key={i} align="flex-start" wrap="nowrap" gap="xs">
        <div style={{ flex: 1 }}><FieldInput f={item} value={v} onChange={(x) => set(i, x)} bare /></div>
        {controls}
      </Group>
    )
  })
  return (
    <Stack gap={6}>
      {label && <Text size="sm" fw={500}>{label}</Text>}
      {description && <Text size="xs" c="dimmed" mt={-4}>{description}</Text>}
      {rows}
      <Group><Button size="xs" variant="light" leftSection={<IconPlus size={14} />} onClick={() => onChange([...value, blank(item)])}>Add</Button></Group>
    </Stack>
  )
}

/** A list item's heading: its name, id or first text, else its position. */
function itemTitle(item: FormField, v: unknown, i: number): string {
  const o = asObj(v)
  for (const k of ['name', 'id', 'to', 'subject']) if (typeof o[k] === 'string' && o[k]) return String(o[k])
  const first = item.fields?.find((c) => c.type === 'string' && typeof o[c.key!] === 'string' && o[c.key!])
  return first ? String(o[first.key!]) : `#${i + 1}`
}

function RefMulti({ kind, label, description, value, onChange }: { kind: string; label?: string; description?: string; value: string[]; onChange: (v: string[]) => void }) {
  const ids = useIds(kind)
  return <MultiSelect label={label} description={description} data={[...new Set([...ids, ...value])]} value={value} onChange={onChange} searchable clearable />
}

function MapInput({ f, label, description, value, onChange }: { f: FormField; label?: string; description?: string; value: Obj; onChange: (v: Obj) => void }) {
  const item = f.item!
  const entries = Object.entries(value)
  const rename = (from: string, to: string) => onChange(Object.fromEntries(entries.map(([k, v]) => [k === from ? to : k, v])))
  const unused = (f.keys ?? []).filter((k) => !(k in value))
  const add = () => {
    let k = unused[0] ?? ''
    for (let n = 1; k in value; n++) k = `key${n}`
    onChange({ ...value, [k]: blank(item) })
  }
  return (
    <Stack gap={6}>
      {label && <Text size="sm" fw={500}>{label}</Text>}
      {description && <Text size="xs" c="dimmed" mt={-4}>{description}</Text>}
      {entries.map(([k, v]) => (
        <Group key={k} align="flex-start" wrap="nowrap" gap="xs">
          <div style={{ width: 200 }}>
            <MapKey f={f} value={k} taken={entries.map(([x]) => x)} onChange={(to) => rename(k, to)} />
          </div>
          <div style={{ flex: 1 }}><FieldInput f={item} value={v} onChange={(x) => onChange({ ...value, [k]: x })} bare /></div>
          <Tooltip label="Remove">
            <ActionIcon variant="subtle" color="urgent" mt={4} aria-label={`Remove ${k}`} onClick={() => onChange(Object.fromEntries(entries.filter(([x]) => x !== k)))}>
              <IconTrash size={14} />
            </ActionIcon>
          </Tooltip>
        </Group>
      ))}
      <Group><Button size="xs" variant="light" leftSection={<IconPlus size={14} />} onClick={add}>Add</Button></Group>
    </Stack>
  )
}

/** A map entry's key: committed when it loses focus, so typing doesn't move the row. */
function MapKey({ f, value, taken, onChange }: { f: FormField; value: string; taken: string[]; onChange: (v: string) => void }) {
  const [text, setText] = useState(value)
  const ids = useIds(f.ref ?? '')
  const options = [...new Set([...(f.keys ?? []), ...(f.ref ? ids : [])])].filter((k) => k === value || !taken.includes(k))
  const commit = () => {
    const t = text.trim()
    if (t && t !== value && !taken.includes(t)) onChange(t)
    else setText(value)
  }
  return <Autocomplete aria-label="Key" className="mono" data={options} value={text} onChange={setText} onBlur={commit}
    onOptionSubmit={(v) => { setText(v); if (v !== value && !taken.includes(v)) onChange(v) }} />
}
