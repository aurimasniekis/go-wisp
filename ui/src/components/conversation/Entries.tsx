import { Badge, Box, Button, Card, Collapse, Group, Stack, Text } from '@mantine/core'
import { IconAlertTriangle, IconBrain, IconChevronDown, IconChevronRight, IconMessages, IconTool } from '@tabler/icons-react'
import { lazy, Suspense, useState, type ReactNode } from 'react'
import type { Item } from '@/api/client'
import { AudioClip } from '@/components/AudioClip'
import { CodeView } from '@/components/CodeView'
import { prettyJSON } from '@/lib/highlight'
import { fmtCost, fmtMs } from '@/lib/format'
import { blockTitle, describe, toolName } from '@/lib/items'
import { dataOf, isProblem, str, type BrainThread, type BrainTurn, type FrontTurn } from '@/lib/timeline'
import { useConversationView } from './context'
import { ItemRow } from './ItemRow'
import classes from './Timeline.module.css'
import { MessageFiles } from '@/components/files/Files'
import { fileLines, type Attachment } from '@/lib/upload'

// The terminal (ghostty-web and its WebAssembly) loads only when a conversation has a worker.
const WorkerCard = lazy(() => import('@/components/terminal/WorkerCard').then((m) => ({ default: m.WorkerCard })))

/** A compact row: the item's title and text, and a session's system prompt behind a toggle. */
export function Line({ item }: { item: Item }) {
  const { title, text, lang } = describe(item)
  const bad = isProblem(item)
  const prompt = str(dataOf(item).prompt)
  return (
    <ItemRow item={item} compact>
      <Text size="xs" fw={600} c={bad ? 'urgent.4' : 'dimmed'}>{title}</Text>
      {text && (lang ? <CodeView code={text} lang={lang} /> : <pre className={classes.pre}>{text}</pre>)}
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
      <Collapse in={open}>{open && <CodeView code={prompt} lang="markdown" mah="70vh" label="System prompt" />}</Collapse>
    </>
  )
}

/** A tool's output: pretty JSON when it is JSON, else as it came. */
function ToolOutput({ text }: { text: string }) {
  if (!text) return <pre className={classes.pre}>—</pre>
  try {
    const v: unknown = JSON.parse(text)
    if (v && typeof v === 'object') return <CodeView code={prettyJSON(v)} lang="json" />
  } catch {
    // not JSON
  }
  return <pre className={classes.pre}>{text}</pre>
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
  const said = operator ? fileLines(str(d.text)) : { text: str(d.text), files: [] }
  return (
    <ItemRow item={item}>
      <Text size="xs" c="dimmed" mb={2}>
        {op ? `Operator · ${item.source || 'source'}` : `Brain note${d.kind ? ` · ${str(d.kind)}` : ''}${d.urgency ? ` · ${str(d.urgency)}` : ''}`}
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
            <Collapse in={open}>
              {open && <Stack gap={2} className={classes.rail}>{[...(turn.turn ? [turn.turn] : []), ...turn.details].map((i) => <Line key={i.id} item={i} />)}</Stack>}
            </Collapse>
          </>
        )}
      </Stack>
    </Card>
  )
}

function ToolCall({ item }: { item: Item }) {
  const { focus } = useConversationView()
  const d = dataOf(item)
  const [open, setOpen] = useState(focus === item.id)
  const err = d.is_error === true
  return (
    <ItemRow item={item} compact>
      <Group gap={6}>
        <Toggle open={open} onClick={() => setOpen((o) => !o)}>
          <Group gap={4} wrap="nowrap"><IconTool size={12} aria-hidden /><Text span size="xs" className="mono">{toolName(str(d.name))}</Text></Group>
        </Toggle>
        {err && <Badge color="urgent" size="xs">error</Badge>}
      </Group>
      <Collapse in={open}>
        {open && (
          <Stack gap={4} className={classes.rail} mt={4}>
            <Text size="xs" c="dimmed">Input</Text>
            <CodeView code={prettyJSON(d.input ?? {})} lang="json" />
            <Text size="xs" c={err ? 'urgent.4' : 'dimmed'}>Output</Text>
            <ToolOutput text={str(d.output)} />
          </Stack>
        )}
      </Collapse>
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
  return (
    <Stack gap={2} className={classes.rail}>
      <Group justify="space-between" gap="xs">
        <Text size="xs" fw={600}>Turn {n}{turn.turn && dataOf(turn.turn).resumed ? ' (resumed)' : ''}</Text>
        {end && <Text size="xs" c="dimmed">{fmtCost(r.cost_usd as number)}{typeof r.duration === 'number' ? ` · ${fmtMs(r.duration / 1e6)}` : ''} · {turn.tools.length} tool call{turn.tools.length === 1 ? '' : 's'}</Text>}
      </Group>
      {turn.turn && <Line item={turn.turn} />}
      {(turn.thinking.length > 0 || other.length > 0) && (
        <>
          <Group><Toggle open={thinking} onClick={() => setThinking((o) => !o)}>Thinking and more ({turn.thinking.length + other.length})</Toggle></Group>
          <Collapse in={thinking}>{thinking && [...turn.thinking, ...other].map((i) => <Line key={i.id} item={i} />)}</Collapse>
        </>
      )}
      {turn.tools.map((i) => <ToolCall key={i.id} item={i} />)}
      {workers.map((i) => <Suspense key={i.id} fallback={<Text size="xs" c="dimmed">Loading the terminal…</Text>}><WorkerCard id={str(dataOf(i).worker)} maxHeight="50vh" /></Suspense>)}
      {turn.notes.map((i) => <Input key={i.id} item={i} />)}
      {turn.problems.map((i) => <Line key={i.id} item={i} />)}
      {turn.end && <Line item={turn.end} />}
    </Stack>
  )
}

export function BrainThreadCard({ thread }: { thread: BrainThread }) {
  const s = thread.session ? dataOf(thread.session) : {}
  const problems = thread.problems.length + thread.turns.reduce((n, t) => n + t.problems.length + t.tools.filter(isProblem).length, 0)
  return (
    <Card p="sm" style={{ borderColor: 'var(--mantine-color-mcp-light)' }}>
      <Group justify="space-between" mb="xs" gap="xs">
        <Group gap="xs">
          <IconBrain size={16} aria-hidden />
          <Text size="sm" fw={600}>Brain session</Text>
          {!!s.origin && <Badge color="mcp">{str(s.origin)}</Badge>}
          {!!s.ability && <Badge variant="default">{str(s.ability)}</Badge>}
          {!!s.routine && <Badge variant="default">routine {str(s.routine)}</Badge>}
          {problems > 0 && <Badge color="urgent" leftSection={<IconAlertTriangle size={12} />}>{problems} problem{problems === 1 ? '' : 's'}</Badge>}
          {thread.end ? <Badge color="gray">ended</Badge> : <Badge color="location" variant="dot">running</Badge>}
        </Group>
        <Text size="xs" c="dimmed" className="mono" title={thread.thread}>thread {thread.thread.slice(-8)}</Text>
      </Group>
      <Stack gap={6}>
        {thread.session && <Line item={thread.session} />}
        {thread.events.map((i) => <Line key={i.id} item={i} />)}
        {thread.turns.map((t, i) => <BrainTurnView key={t.span} turn={t} n={i + 1} />)}
        {thread.problems.map((i) => <Line key={i.id} item={i} />)}
        {thread.end && <Line item={thread.end} />}
      </Stack>
    </Card>
  )
}
