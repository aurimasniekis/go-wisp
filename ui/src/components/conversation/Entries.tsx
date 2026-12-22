import { Alert, Badge, Box, Button, Card, Collapse, Group, SimpleGrid, Stack, Text } from '@mantine/core'
import { IconAlertTriangle, IconBrain, IconChevronDown, IconChevronRight, IconMessages, IconTool } from '@tabler/icons-react'
import { lazy, Suspense, useState, type ReactNode } from 'react'
import type { Item } from '@/api/client'
import { AudioClip } from '@/components/AudioClip'
import { CodeView } from '@/components/CodeView'
import { formatPartialJSON, JsonView, parseJSON } from '@/components/JsonView'
import { fmtCost, fmtMs, fmtTime } from '@/lib/format'
import { AnchorLink } from '@/components/AnchorLink'
import { blockTitle, describe, noteOf, toolName } from '@/lib/items'
import { dataOf, isProblem, str, type BrainThread, type BrainTurn, type FrontTurn } from '@/lib/timeline'
import { useConversationView } from './context'
import { ItemRow } from './ItemRow'
import classes from './Timeline.module.css'
import { MessageFiles } from '@/components/files/Files'
import { fileLines, type Attachment } from '@/lib/upload'

// The terminal (ghostty-web and its WebAssembly) loads only when a conversation has a worker.
const WorkerCard = lazy(() => import('@/components/terminal/WorkerCard').then((m) => ({ default: m.WorkerCard })))

/** A compact row: the item's title and text, and a session's system prompt behind a toggle. */
// Items whose text is code or a raw record rather than prose.
const CODE_TEXT = new Set(['front.output', 'front.rejected', 'brain.tool_call', 'telegram.file'])

export function Line({ item }: { item: Item }) {
  if (item.type === 'brain.tool_call') {
    return (
      <ItemRow item={item} compact>
        <Text size="sm" fw={500} c="dimmed" className="mono">{toolName(str(dataOf(item).name))}</Text>
        <ToolCallDetail item={item} />
      </ItemRow>
    )
  }
  return <PlainLine item={item} />
}

function PlainLine({ item }: { item: Item }) {
  const { title, text, lang } = describe(item)
  const bad = isProblem(item)
  const prompt = str(dataOf(item).prompt)
  const body = text && (lang ? <CodeView code={text} lang={lang} /> : <Text component="div" size="sm" className={CODE_TEXT.has(item.type) ? classes.pre : classes.prose}>{text}</Text>)
  if (bad) {
    return (
      <ItemRow item={item} compact>
        <Alert variant="light" color="urgent" p="xs" icon={<IconAlertTriangle size={14} />} title={<Text size="sm" fw={500}>{title}</Text>}>{body}</Alert>
      </ItemRow>
    )
  }
  return (
    <ItemRow item={item} compact>
      <Text size="sm" fw={500} c="dimmed">{title}</Text>
      {body}
      {prompt && <SystemPrompt prompt={prompt} />}
    </ItemRow>
  )
}

/** The system prompt a session ran with, as recorded when it started. */
function SystemPrompt({ prompt }: { prompt: string }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Group><Toggle open={open} onClick={() => setOpen((o) => !o)}>System prompt ({prompt.length.toLocaleString()} characters)</Toggle></Group>
      <Collapse expanded={open}>{open && <CodeView code={prompt} lang="markdown" mah="70vh" label="System prompt" />}</Collapse>
    </>
  )
}

/** A tool's output: a JSON tree when it is JSON (JSON inside its text opened too), else as it came. */
function ToolOutput({ text }: { text: string }) {
  if (!text) return <pre className={classes.pre}>—</pre>
  const v = parseJSON(text)
  if (v !== undefined) return <JsonView value={v} mah={420} label="Output" />
  // JSON cut short when it was recorded: laid out and highlighted as far as it goes.
  const t = text.trim()
  if ((t.startsWith('{') || t.startsWith('[')) && t.endsWith('…')) {
    return (
      <Stack gap={2}>
        <Text size="xs" c="time.4">Cut at {t.length.toLocaleString()} characters when it was recorded, so it shows as text.</Text>
        <CodeView code={formatPartialJSON(t)} lang="json" mah={420} label="Output" />
      </Stack>
    )
  }
  return <pre className={classes.pre}>{text}</pre>
}

/** A tool call's input and output side by side (one above the other when narrow). */
export function ToolCallDetail({ item }: { item: Item }) {
  const d = dataOf(item)
  const err = d.is_error === true
  const input = d.input && typeof d.input === 'object' && Object.keys(d.input).length ? d.input : undefined
  return (
    <SimpleGrid cols={{ base: 1, md: 2 }} spacing="xs" mt={4} className={err ? classes.railBad : classes.rail}>
      <Stack gap={2} style={{ minWidth: 0 }}>
        <Text size="xs" c="dimmed">Input</Text>
        {input ? <JsonView value={input} mah={420} label="Input" /> : <pre className={classes.pre}>—</pre>}
      </Stack>
      <Stack gap={2} style={{ minWidth: 0 }}>
        <Text size="xs" c={err ? 'urgent.4' : 'dimmed'}>{err ? 'Error' : 'Output'}</Text>
        <ToolOutput text={str(d.output)} />
      </Stack>
    </SimpleGrid>
  )
}

function Toggle({ open, onClick, children }: { open: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <Button size="compact-xs" variant="subtle" color="gray" onClick={onClick} aria-expanded={open}
      leftSection={open ? <IconChevronDown size={12} /> : <IconChevronRight size={12} />}>{children}</Button>
  )
}

const has = (items: Item[], id?: string) => !!id && items.some((i) => i.id === id)

/** The files an item's data names (a note's, a delivery's). */
const filesOf = (v: unknown) =>
  Array.isArray(v) ? v.filter((f): f is Attachment => !!f && typeof f === 'object' && typeof (f as Attachment).id === 'string') : undefined

/** What came in: the operator's words, prominent, or a note from the brain. */
function Input({ item }: { item: Item }) {
  const d = dataOf(item)
  const op = item.type === 'operator.message'
  const conf = typeof d.stt_conf === 'number' && d.stt_conf > 0 && d.stt_conf < 1 ? d.stt_conf : undefined
  const { operator } = useConversationView()
  // The files a message names ([photo f-…: name, size]) show as the files.
  const note = op ? undefined : noteOf(item)
  const body = note ? (note.content ? `${note.text}\n\n${note.content}` : note.text) : str(d.text)
  const said = operator ? fileLines(body) : { text: body, files: [] }
  return (
    <ItemRow item={item}>
      <Text size="xs" c="dimmed" mb={2}>
        {note ? `${note.written ? 'Note written' : 'Note to the Front'}${note.kind ? ` · ${note.kind}` : ''}${note.urgency ? ` · ${note.urgency}` : ''}${note.via ? ` · via ${note.via}` : ''}` : `Operator · ${item.source || 'source'}`}
        {conf !== undefined && ` · heard with ${Math.round(conf * 100)}% confidence`}
      </Text>
      <Box className={classes.bubbleIn}>
        {operator && <MessageFiles operator={operator} files={said.files.length ? said.files : filesOf(d.files)} />}
        {said.text && <Text size="sm" style={{ whiteSpace: 'pre-wrap' }}>{said.text}</Text>}
      </Box>
    </ItemRow>
  )
}

/** What the turn delivered, prominent: the words that went out and where. */
function Block({ item }: { item: Item }) {
  const d = dataOf(item)
  const { operator } = useConversationView()
  const kind = str(d.kind)
  if (kind === 'none') {
    return <ItemRow item={item}><Text size="sm" c="dimmed" fs="italic">No reply{d.why ? `: ${str(d.why)}` : ''}</Text></ItemRow>
  }
  return (
    <ItemRow item={item}>
      <Text size="xs" c="dimmed" ta="right" mb={2}>{blockTitle(d)}</Text>
      <Box className={kind === 'task' ? classes.bubbleTask : classes.bubbleOut}>
        {operator && <MessageFiles operator={operator} files={filesOf(d.files)} />}
        {(!!d.text || !d.files) && <Text size="sm">{str(d.text)}</Text>}
        {!!d.bubble && <Text size="xs" c="dimmed" mt={4}>Bubble: {str(d.bubble)}</Text>}
      </Box>
    </ItemRow>
  )
}

/** Speech heard or spoken: the text, the audio, and how it was made. */
function Speech({ item }: { item: Item }) {
  const d = dataOf(item)
  const { title } = describe(item)
  const heard = item.type === 'speech.heard'
  return (
    <ItemRow item={item} compact>
      <Box ta={heard ? 'left' : 'right'}>
        <Text size="xs" c="dimmed">{title}{typeof d.duration_ms === 'number' ? ` · ${(d.duration_ms / 1000).toFixed(1)} s audio` : ''}</Text>
        {!!d.audio && <Box style={{ display: 'inline-block', width: '100%', maxWidth: 360 }}><AudioClip id={str(d.audio)} label={`${heard ? 'Heard' : 'Spoken'}: ${str(d.text)}`} /></Box>}
      </Box>
    </ItemRow>
  )
}

export function FrontTurnCard({ turn }: { turn: FrontTurn }) {
  const { focus } = useConversationView()
  const [open, setOpen] = useState(() => has(turn.details, focus) || has(turn.turn ? [turn.turn] : [], focus))
  const outputs = turn.details.filter((i) => i.type === 'front.output')
  const last = outputs.length ? dataOf(outputs[outputs.length - 1]) : undefined
  const cost = outputs.reduce((s, o) => s + (Number(dataOf(o).cost_usd) || 0), 0)
  const actor = turn.turn?.actor ?? turn.first.actor
  return (
    <Card p="sm">
      <Group justify="space-between" mb="xs" gap="xs">
        <Group gap="xs">
          <IconMessages size={16} aria-hidden />
          <Text size="sm" fw={600}>Front turn</Text>
          {actor.model && <Badge variant="default">{actor.model}</Badge>}
          {turn.notices.some(isProblem) && <Badge color="urgent" leftSection={<IconAlertTriangle size={12} />}>problem</Badge>}
        </Group>
        {last && <Text size="xs" c="dimmed">first text {fmtMs(last.ttft_ms)} · total {fmtMs(last.total_ms)} · {fmtCost(cost)}{outputs.length > 1 ? ` · ${outputs.length} answers` : ''}</Text>}
      </Group>
      <Stack gap={4}>
        {turn.inputs.map((i) => <Input key={i.id} item={i} />)}
        {turn.speech.filter((i) => i.type === 'speech.heard').map((i) => <Speech key={i.id} item={i} />)}
        {turn.blocks.map((i) => <Block key={i.id} item={i} />)}
        {turn.speech.filter((i) => i.type === 'speech.spoken').map((i) => <Speech key={i.id} item={i} />)}
        {turn.notices.map((i) => <Line key={i.id} item={i} />)}
        {(turn.details.length > 0 || turn.turn) && (
          <>
            <Group><Toggle open={open} onClick={() => setOpen((o) => !o)}>Details: envelope, thinking, output ({turn.details.length + (turn.turn ? 1 : 0)})</Toggle></Group>
            <Collapse expanded={open}>
              {open && <Stack gap={2} className={classes.rail}>{[...(turn.turn ? [turn.turn] : []), ...turn.details].map((i) => <Line key={i.id} item={i} />)}</Stack>}
            </Collapse>
          </>
        )}
      </Stack>
    </Card>
  )
}

/** A tool call's inputs in a few words: its first scalar arguments. */
function argSummary(input: unknown): string {
  if (!input || typeof input !== 'object') return ''
  return Object.entries(input as Record<string, unknown>)
    .filter(([, v]) => v !== null && v !== '' && typeof v !== 'object')
    .slice(0, 2)
    .map(([k, v]) => `${k}: ${String(v).slice(0, 60)}`)
    .join(' · ')
}

// The brain's own bookkeeping tools read dimmer than the ones that do the work.
const QUIET_TOOLS = new Set(['mcp__brain__note', 'mcp__brain__finish', 'mcp__brain__list_mine', 'ToolSearch'])

/** One tool call on one line (name, arguments, status, time); its input and output open below. */
function ToolCall({ item }: { item: Item }) {
  const { focus } = useConversationView()
  const d = dataOf(item)
  const err = d.is_error === true
  const [open, setOpen] = useState(focus === item.id || err)
  const name = str(d.name)
  const args = argSummary(d.input)
  return (
    <ItemRow item={item} compact>
      <Group gap={6} wrap="nowrap" style={{ minWidth: 0, opacity: QUIET_TOOLS.has(name) && !err ? 0.7 : 1 }}>
        <Toggle open={open} onClick={() => setOpen((o) => !o)}>
          <Group gap={4} wrap="nowrap"><IconTool size={12} aria-hidden /><Text span size="xs" className="mono">{toolName(name)}</Text></Group>
        </Toggle>
        {args && <Text size="xs" c="dimmed" truncate style={{ flex: 1, minWidth: 0 }}>{args}</Text>}
        {!args && <Box style={{ flex: 1 }} />}
        {err ? <Badge color="urgent" size="xs">error</Badge> : null}
        {typeof d.duration_ms === 'number' && <Text size="xs" c="dimmed" className={classes.num}>{fmtMs(d.duration_ms)}</Text>}
      </Group>
      <Collapse expanded={open}>{open && <ToolCallDetail item={item} />}</Collapse>
    </ItemRow>
  )
}

/** A turn's envelope (what the model was given), behind a toggle: it is long and repeats what the wakes say. */
function Envelope({ item }: { item: Item }) {
  const { focus } = useConversationView()
  const [open, setOpen] = useState(focus === item.id)
  const env = str(dataOf(item).envelope)
  const wakes = (env.match(/<wake\b/g) ?? []).length
  return (
    <ItemRow item={item} compact>
      <Group><Toggle open={open} onClick={() => setOpen((o) => !o)}>Envelope · {wakes} wake{wakes === 1 ? '' : 's'} · {env.length.toLocaleString()} characters</Toggle></Group>
      <Collapse expanded={open}>{open && <CodeView code={env} lang="html" />}</Collapse>
    </ItemRow>
  )
}

/** What a turn came to: its final text, prominent; or its error. */
function TurnResult({ item }: { item: Item }) {
  const d = dataOf(item)
  const r = (d.result ?? {}) as Record<string, unknown>
  const err = str(d.error)
  if (err) return <Line item={item} />
  if (!str(r.text)) return null
  return (
    <ItemRow item={item}>
      <Text size="xs" c="dimmed" mb={2}>Result</Text>
      <Box className={classes.result}><Text size="sm" className={classes.prose}>{str(r.text)}</Text></Box>
    </ItemRow>
  )
}

function BrainTurnView({ turn, n }: { turn: BrainTurn; n: number }) {
  const { focus } = useConversationView()
  // A worker the turn started shows its terminal (live while it runs, a replay after); its other items stay below.
  const started = (i: Item) => i.type === 'brain.worker' && str(dataOf(i).event) === 'started'
  const workers = turn.other.filter(started)
  const other = turn.other.filter((i) => !started(i))
  const [thinking, setThinking] = useState(() => has(turn.thinking, focus) || has(other, focus))
  const end = turn.end ? dataOf(turn.end) : undefined
  const r = (end?.result ?? {}) as Record<string, unknown>
  const when = turn.turn ?? turn.tools[0] ?? turn.end
  return (
    <Stack gap={4} className={classes.turn}>
      <Group justify="space-between" gap="xs">
        <Text size="sm" fw={600}>
          Turn {n}{turn.turn && dataOf(turn.turn).resumed ? ' (resumed)' : ''}
          {when && <Text span size="xs" c="dimmed" fw={400} className={classes.num}> · {fmtTime(when.ts)}</Text>}
        </Text>
        <Text size="xs" c="dimmed" className={classes.num}>
          {[typeof r.duration === 'number' ? fmtMs(r.duration / 1e6) : '', end ? fmtCost(r.cost_usd as number) : '', `${turn.tools.length} tool call${turn.tools.length === 1 ? '' : 's'}`].filter(Boolean).join(' · ')}
        </Text>
      </Group>
      {turn.turn && <Envelope item={turn.turn} />}
      {(turn.thinking.length > 0 || other.length > 0) && (
        <>
          <Group><Toggle open={thinking} onClick={() => setThinking((o) => !o)}>Thinking and more ({turn.thinking.length + other.length})</Toggle></Group>
          <Collapse expanded={thinking}>{thinking && [...turn.thinking, ...other].map((i) => <Line key={i.id} item={i} />)}</Collapse>
        </>
      )}
      {turn.tools.map((i) => <ToolCall key={i.id} item={i} />)}
      {workers.map((i) => <Suspense key={i.id} fallback={<Text size="xs" c="dimmed">Loading the terminal…</Text>}><WorkerCard id={str(dataOf(i).worker)} maxHeight="50vh" /></Suspense>)}
      {turn.notes.map((i) => <Input key={i.id} item={i} />)}
      {turn.problems.map((i) => <Line key={i.id} item={i} />)}
      {turn.end && <TurnResult item={turn.end} />}
    </Stack>
  )
}

type ThreadPart =
  | { at: string; kind: 'turn'; turn: BrainTurn; n: number }
  | { at: string; kind: 'item'; item: Item }
  | { at: string; kind: 'restored'; items: Item[] }

/**
 * A session's wakes, notes, problems and turns in the order they happened (item ids sort by time). Restores in a row
 * read as one line.
 */
function inOrder(thread: BrainThread, skip: Set<string>): ThreadPart[] {
  const parts: ThreadPart[] = [
    ...thread.events.filter((i) => !skip.has(i.id)).map((item) => ({ at: item.id, kind: 'item' as const, item })),
    ...thread.problems.map((item) => ({ at: item.id, kind: 'item' as const, item })),
    ...thread.turns.map((turn, i) => ({ at: (turn.turn ?? turn.tools[0] ?? turn.end ?? turn.other[0])?.id ?? '', kind: 'turn' as const, turn, n: i + 1 })),
  ].sort((a, b) => (a.at < b.at ? -1 : a.at > b.at ? 1 : 0))
  const out: ThreadPart[] = []
  for (const p of parts) {
    const last = out[out.length - 1]
    if (p.kind === 'item' && p.item.type === 'brain.restored' && !dataOf(p.item).interrupted) {
      if (last?.kind === 'restored') last.items.push(p.item)
      else out.push({ at: p.at, kind: 'restored', items: [p.item] })
      continue
    }
    out.push(p)
  }
  return out
}

/** How the session started, on one line: by what, how it was routed, and when; the wake's text only if it adds to the purpose. */
function Preamble({ thread, purpose }: { thread: BrainThread; purpose: string }) {
  const session = thread.session
  if (!session) return null
  const s = dataOf(session)
  const wake = thread.events.find((i) => i.type === 'brain.wake')
  const route = thread.events.find((i) => i.type === 'brain.route')
  const text = wake ? str(dataOf(wake).text) : ''
  return (
    <ItemRow item={session} compact>
      <Text size="xs" c="dimmed">
        Started by {str(s.origin) || 'brain'}{s.routine ? ` (routine ${str(s.routine)})` : ''}{route ? ` · routed ${str(dataOf(route).rule)}` : ''}
      </Text>
      {text && text !== purpose && <Text size="sm" className={classes.prose} mt={2}>{text}</Text>}
      {!!s.prompt && <SystemPrompt prompt={str(s.prompt)} />}
    </ItemRow>
  )
}

/** A brain session's last word: the last turn's text, or the session's summary. */
function lastWord(thread: BrainThread): string {
  for (let i = thread.turns.length - 1; i >= 0; i--) {
    const end = thread.turns[i].end
    const text = end ? str(((dataOf(end).result ?? {}) as Record<string, unknown>).text) : ''
    if (text) return text
  }
  return thread.end ? str(dataOf(thread.end).summary) : ''
}

/**
 * A brain session: its purpose, state and numbers, then (open) how it started and its turns, wakes and notes in order.
 * Closed, it shows its last word; `open` is how it starts (the conversation page starts it closed).
 */
export function BrainThreadCard({ thread, open: startOpen = false }: { thread: BrainThread; open?: boolean }) {
  const { focus } = useConversationView()
  const s = thread.session ? dataOf(thread.session) : {}
  const purpose = str(s.purpose)
  const problems = thread.problems.length + thread.turns.reduce((n, t) => n + t.problems.length + t.tools.filter(isProblem).length, 0)
  const all = [thread.first, ...thread.events, ...thread.problems, ...thread.turns.flatMap((t) => [t.turn, ...t.tools, ...t.thinking, ...t.notes, ...t.problems, ...t.other, t.end])]
  const [open, setOpen] = useState(() => startOpen || has(all.filter((i): i is Item => !!i), focus))
  const tools = thread.turns.reduce((n, t) => n + t.tools.length, 0)
  const cost = thread.turns.reduce((n, t) => n + (Number(((t.end ? dataOf(t.end).result : undefined) as Record<string, unknown> | undefined)?.cost_usd) || 0), 0)
  const ms = thread.turns.reduce((n, t) => n + (Number(((t.end ? dataOf(t.end).result : undefined) as Record<string, unknown> | undefined)?.duration) || 0) / 1e6, 0)
  const failed = thread.end && dataOf(thread.end).outcome === 'failed'
  const wake = thread.events.find((i) => i.type === 'brain.wake')
  const skip = new Set([wake?.id ?? '', thread.events.find((i) => i.type === 'brain.route')?.id ?? ''])
  const word = lastWord(thread)
  return (
    <Card p="md" className={classes.brainCard}>
      <Group justify="space-between" gap="xs" wrap="nowrap" align="flex-start" mb={open || word ? 'xs' : 0}>
        <Group gap="xs" wrap="nowrap" style={{ minWidth: 0 }}>
          <IconBrain size={16} aria-hidden style={{ flexShrink: 0 }} />
          <Text size="sm" fw={500} lineClamp={2}>{purpose || 'Brain session'}</Text>
        </Group>
        <Group gap={6} wrap="nowrap" style={{ flexShrink: 0 }}>
          {problems > 0 && <Badge color="urgent" variant="light" leftSection={<IconAlertTriangle size={12} />}>{problems}</Badge>}
          {thread.end ? <Badge color={failed ? 'urgent' : 'gray'} variant="dot">{failed ? 'failed' : 'done'}</Badge> : <Badge color="location" variant="dot">running</Badge>}
        </Group>
      </Group>
      <Group justify="space-between" gap="xs" mb={open ? 'sm' : 4}>
        <Text size="xs" c="dimmed" className={classes.num}>
          {[str(s.origin) || 'brain', s.routine ? `routine ${str(s.routine)}` : '', `${thread.turns.length} turn${thread.turns.length === 1 ? '' : 's'}`, `${tools} tool${tools === 1 ? '' : 's'}`,
            ms ? fmtMs(ms) : '', cost ? fmtCost(cost) : ''].filter(Boolean).join(' · ')}
        </Text>
        <Group gap="xs">
          <Toggle open={open} onClick={() => setOpen((o) => !o)}>{open ? 'Hide the turns' : 'Show the turns'}</Toggle>
          <AnchorLink size="xs" to="/brain/sessions/$thread" params={{ thread: thread.thread }} className="mono" title={thread.thread}>session {thread.thread.slice(-8)}</AnchorLink>
        </Group>
      </Group>
      {!open && word && <Box className={classes.result}><Text size="sm" className={classes.prose} lineClamp={4}>{word}</Text></Box>}
      <Collapse expanded={open}>
        {open && (
          <Stack gap="sm">
            <Preamble thread={thread} purpose={purpose} />
            {inOrder(thread, skip).map((p) =>
              p.kind === 'turn' ? <BrainTurnView key={p.turn.span} turn={p.turn} n={p.n} />
                : p.kind === 'restored' ? <Restored key={p.at} items={p.items} />
                  : p.item.type === 'brain.note' ? <Input key={p.item.id} item={p.item} /> : <Line key={p.item.id} item={p.item} />,
            )}
            {thread.end && <Line item={thread.end} />}
          </Stack>
        )}
      </Collapse>
    </Card>
  )
}

/** Restores after restarts in a row, as one line. */
function Restored({ items }: { items: Item[] }) {
  if (items.length === 1) return <Line item={items[0]} />
  return (
    <ItemRow item={items[items.length - 1]} compact>
      <Text size="xs" c="dimmed">Restored after {items.length} restarts ({items.map((i) => fmtTime(i.ts)).join(', ')})</Text>
    </ItemRow>
  )
}
