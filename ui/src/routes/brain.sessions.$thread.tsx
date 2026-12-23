import { Alert, Badge, Card, Grid, Group, Modal, SegmentedControl, Skeleton, Stack, Table, Text, Title, Tooltip } from '@mantine/core'
import { useQuery } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useMemo, useState } from 'react'
import { api, unwrap, type Item, type Schemas, type Thread } from '@/api/client'
import { useFeedback } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ConversationContext, type ConversationView } from '@/components/conversation/context'
import { BrainThreadCard, Line } from '@/components/conversation/Entries'
import { ErrorAlert } from '@/components/ErrorAlert'
import { jsonSummary, parseJSON } from '@/components/JsonView'
import { FeedbackForm } from '@/components/feedback/FeedbackForm'
import { PageHeader } from '@/components/PageHeader'
import { labelOptions } from '@/lib/feedback'
import { fmtCost, fmtDateTime, fmtMs, fmtTime } from '@/lib/format'
import { describe, toolName } from '@/lib/items'
import { buildTimeline } from '@/lib/timeline'

export const Route = createFileRoute('/brain/sessions/$thread')({
  validateSearch: (s: Record<string, unknown>): { item?: string } => ({ item: typeof s.item === 'string' && s.item ? s.item : undefined }),
  component: SessionPage,
})

const dataOf = (i: Item) => (i.data ?? {}) as Record<string, unknown>
const str = (v: unknown) => (typeof v === 'string' ? v : '')

function SessionPage() {
  const { thread } = Route.useParams()
  const { item: focus } = Route.useSearch()
  const q = useQuery<Schemas['BrainSessionDetail']>({
    queryKey: ['brain', 'session', thread],
    // An open session keeps changing: read it again while it runs.
    refetchInterval: (query) => (query.state.data && !query.state.data.session.ended_at ? 5_000 : false),
    queryFn: async ({ signal }): Promise<Schemas['BrainSessionDetail']> => unwrap(await api.GET('/brain/sessions/{thread}', { params: { path: { thread } }, signal })),
  })
  const d = q.data
  const conversation = d?.session.conversation ?? ''
  const fb = useFeedback({ conversation }, 200, !!conversation)
  const [commenting, setCommenting] = useState<string | null>(null)
  const [view, setView] = useState<'steps' | 'turns'>('steps')
  const threads = useMemo(() => fb.data?.pages.flatMap((p) => p.items) ?? [], [fb.data])
  const ctx = useMemo<ConversationView>(() => {
    const byItem = new Map<string, Thread[]>()
    for (const t of threads) if (t.item) byItem.set(t.item, [...(byItem.get(t.item) ?? []), t])
    return { conversation, operator: d?.session.operator, threads: byItem, focus, labels: labelOptions(threads.map((t) => t.labels)), comment: setCommenting }
  }, [threads, conversation, focus, d?.session.operator])
  const entries = useMemo(() => buildTimeline(d?.items ?? []), [d?.items])
  const s = d?.session
  return (
    <ConversationContext.Provider value={ctx}>
      <PageHeader
        title={<Group gap="xs">Brain session <Text span className="mono" c="dimmed" size="sm">{thread}</Text></Group>}
        description={
          <Group gap="md">
            <AnchorLink to="/brain" size="sm">Brain</AnchorLink>
            {conversation && <AnchorLink to="/conversations/$conversationId" params={{ conversationId: conversation }} search={{}} size="sm">Its conversation</AnchorLink>}
          </Group>
        } />
      <ErrorAlert error={q.error} />
      {q.isPending && <Skeleton h={400} />}
      {d && s && (
        <Grid gap="md">
          <Grid.Col span={{ base: 12, lg: 8 }}>
            <Stack gap="sm">
              <Card>
                <Group justify="space-between" align="flex-start" wrap="nowrap">
                  <Stack gap={4}>
                    <Text fw={600}>{s.purpose || '(no purpose)'}</Text>
                    {s.summary && <Text size="sm" c="dimmed">{s.summary}</Text>}
                  </Stack>
                  <SessionState s={s} live={d.live} />
                </Group>
              </Card>
              {d.more && <Alert color="time">This session has more items than shown; only the first {d.items.length} are here.</Alert>}
              <Group justify="space-between">
                <Title order={5}>{view === 'steps' ? 'Steps' : 'Turns'}</Title>
                <SegmentedControl size="xs" value={view} onChange={(v) => setView(v as 'steps' | 'turns')} aria-label="View"
                  data={[{ value: 'steps', label: 'Steps' }, { value: 'turns', label: 'Turns in full' }]} />
              </Group>
              {view === 'steps' ? <Steps items={d.items} started={s.started_at} /> : entries.map((e) =>
                e.kind === 'brain' ? <BrainThreadCard key={e.thread} thread={e} open />
                  : e.kind === 'item' ? <Card key={e.item.id} p="xs"><Line item={e.item} /></Card> : null,
              )}
            </Stack>
          </Grid.Col>
          <Grid.Col span={{ base: 12, lg: 4 }}>
            <Stack gap="sm" style={{ position: 'sticky', top: 56 }}>
              <Facts s={s} />
              {d.live && <Holds live={d.live} />}
              <ToolsUsed items={d.items} />
            </Stack>
          </Grid.Col>
        </Grid>
      )}
      <Modal opened={commenting !== null} onClose={() => setCommenting(null)} title="Feedback on this item">
        {commenting !== null && (conversation
          ? (
              <Stack gap="xs">
                <Text size="xs" c="dimmed" className="mono">{commenting}</Text>
                <FeedbackForm conversation={conversation} item={commenting || undefined} labels={ctx.labels} onDone={() => setCommenting(null)} autoFocus />
              </Stack>
            )
          : <Text size="sm" c="dimmed">This session belongs to no conversation, so it takes no feedback.</Text>)}
      </Modal>
    </ConversationContext.Provider>
  )
}

function SessionState({ s, live }: { s: Schemas['ConversationBrainSession']; live?: Schemas['BrainSessionView'] }) {
  if (live) {
    const color = live.state === 'active' ? 'location' : live.state === 'waiting' ? 'time' : 'gray'
    return <Badge variant="dot" color={color}>{live.state}</Badge>
  }
  if (!s.ended_at) return <Badge variant="dot" color="location">open</Badge>
  return <Badge variant="light" color={s.outcome === 'failed' ? 'urgent' : 'gray'}>{s.outcome === 'failed' ? 'failed' : 'ended'}</Badge>
}

function Facts({ s }: { s: Schemas['ConversationBrainSession'] }) {
  const ran = (s.ended_at ? Date.parse(s.ended_at) : Date.parse(s.last_at)) - Date.parse(s.started_at)
  const rows: [string, string][] = [
    ['Operator', s.operator],
    ['Origin', s.origin + (s.routine ? ` (routine ${s.routine})` : '')],
    ['Model', s.model || '—'],
    ['Started', fmtDateTime(s.started_at)],
    ['Last activity', fmtDateTime(s.last_at)],
    ['Ended', s.ended_at ? fmtDateTime(s.ended_at) : 'still open'],
    ['Lasted', ran > 0 ? fmtMs(ran) : '—'],
    ['Turns', `${s.turns} · ${s.turn_ms ? `${fmtMs(s.turn_ms)} working` : 'no time'}`],
    ['Tool calls', `${s.tools}${s.tool_errors ? ` · ${s.tool_errors} failed` : ''}`],
    ['Notes', String(s.notes)],
    ['Workers', String(s.workers)],
    ['Cost', fmtCost(s.cost_usd)],
    ['Problems', String(s.problems)],
  ]
  return (
    <Card>
      <Title order={5} mb="xs">Session</Title>
      <Stack gap={2}>
        {rows.map(([k, v]) => (
          <Group key={k} gap="xs" wrap="nowrap" align="flex-start">
            <Text size="xs" c="dimmed" w={96}>{k}</Text>
            <Text size="xs" style={{ flex: 1 }}>{v}</Text>
          </Group>
        ))}
        {s.playground && <Badge size="xs" color="mcp" variant="light" mt={4}>playground</Badge>}
      </Stack>
    </Card>
  )
}

/** What the running session holds: timers, subscriptions, watches, its question and workers. */
function Holds({ live }: { live: Schemas['BrainSessionView'] }) {
  const none = !live.timers?.length && !live.subs?.length && !live.watches?.length && !live.question && !live.workers?.length
  return (
    <Card>
      <Title order={5} mb="xs">Waiting on</Title>
      {none && <Text size="sm" c="dimmed">Nothing: the session ends when its turn does.</Text>}
      <Stack gap={4}>
        {live.timers?.map((t) => (
          <Text key={t.id} size="xs"><Badge size="xs" variant="light" color="location" mr={6}>timer</Badge>{t.cron ? <span className="mono">{t.cron} </span> : null}next {fmtDateTime(t.at)}: {t.note}</Text>
        ))}
        {live.subs?.map((h) => <Text key={h.id} size="xs"><Badge size="xs" variant="outline" mr={6}>event</Badge><span className="mono">{h.subject}</span>{h.once ? ' (once)' : ''}: {h.note}</Text>)}
        {live.watches?.map((h) => <Text key={h.id} size="xs"><Badge size="xs" variant="outline" mr={6}>state</Badge><span className="mono">{h.name} {h.cond}</span>{h.once ? ' (once)' : ''}: {h.note}</Text>)}
        {live.question && <Text size="xs"><Badge size="xs" variant="light" color="time" mr={6}>asked</Badge>{live.question.text} (until {fmtTime(live.question.expires)})</Text>}
        {live.workers?.map((w) => (
          <Text key={w} size="xs"><Badge size="xs" variant="outline" mr={6}>worker</Badge><AnchorLink size="xs" className="mono" to="/workers/$workerId" params={{ workerId: w }}>{w}</AnchorLink></Text>
        ))}
        {live.error && <Text size="xs" c="urgent.4">{live.error}</Text>}
      </Stack>
    </Card>
  )
}

/** The session's tools, by name: calls, failures and time. */
function ToolsUsed({ items }: { items: Item[] }) {
  const rows = useMemo(() => {
    const by = new Map<string, { calls: number; errors: number; ms: number }>()
    for (const i of items) {
      if (i.type !== 'brain.tool_call') continue
      const d = dataOf(i)
      const r = by.get(str(d.name)) ?? { calls: 0, errors: 0, ms: 0 }
      r.calls++
      if (d.is_error === true) r.errors++
      if (typeof d.duration_ms === 'number') r.ms += d.duration_ms
      by.set(str(d.name), r)
    }
    return [...by.entries()].sort((a, b) => b[1].calls - a[1].calls)
  }, [items])
  if (rows.length === 0) return null
  return (
    <Card>
      <Title order={5} mb="xs">Tools</Title>
      <Stack gap={2}>
        {rows.map(([name, r]) => (
          <Group key={name} gap="xs" wrap="nowrap">
            <Text size="xs" className="mono" style={{ flex: 1 }} lineClamp={1}>{toolName(name)}</Text>
            <Text size="xs">{r.calls}×</Text>
            {r.errors > 0 && <Text size="xs" c="urgent.4">{r.errors} failed</Text>}
            {r.ms > 0 && <Text size="xs" c="dimmed">{fmtMs(r.ms)}</Text>}
          </Group>
        ))}
      </Stack>
    </Card>
  )
}

const STEP_TYPES = new Set(['brain.session', 'brain.wake', 'brain.route', 'brain.turn', 'brain.tool_call', 'brain.turn_end', 'brain.note', 'brain.hold',
  'brain.ask_end', 'brain.problem', 'brain.advice', 'brain.worker', 'brain.paused', 'brain.restored', 'brain.end'])

const KIND: Record<string, { label: string; color: string }> = {
  'brain.session': { label: 'start', color: 'mcp' },
  'brain.wake': { label: 'wake', color: 'mcp' },
  'brain.route': { label: 'route', color: 'gray' },
  'brain.turn': { label: 'turn', color: 'gray' },
  'brain.tool_call': { label: 'tool', color: 'blue' },
  'brain.turn_end': { label: 'turn end', color: 'gray' },
  'brain.note': { label: 'note', color: 'location' },
  'brain.hold': { label: 'hold', color: 'time' },
  'brain.ask_end': { label: 'answer', color: 'time' },
  'brain.problem': { label: 'problem', color: 'urgent' },
  'brain.advice': { label: 'advice', color: 'time' },
  'brain.worker': { label: 'worker', color: 'mcp' },
  'brain.paused': { label: 'waits', color: 'gray' },
  'brain.restored': { label: 'restored', color: 'gray' },
  'brain.end': { label: 'end', color: 'gray' },
}

/** How long a step took, when the item says. */
function took(i: Item): number | undefined {
  const d = dataOf(i)
  if (i.type === 'brain.tool_call' && typeof d.duration_ms === 'number') return d.duration_ms
  const r = (d.result ?? {}) as Record<string, unknown>
  if (i.type === 'brain.turn_end' && typeof r.duration === 'number') return r.duration / 1e6
  return undefined
}

function failed(i: Item): boolean {
  const d = dataOf(i)
  return i.type === 'brain.problem' || d.is_error === true || (i.type === 'brain.turn_end' && !!str(d.error)) || (i.type === 'brain.advice' && !!str(d.error))
}

/**
 * When a step happened: a tool call's item is written when the call or its turn ends, so the call's own `at` (when the
 * model asked for it) says when it ran.
 */
function stepAt(i: Item): number {
  const at = i.type === 'brain.tool_call' ? Date.parse(str(dataOf(i).at)) : NaN
  return Number.isNaN(at) ? Date.parse(i.ts) : at
}

/** A step's second line: what a tool was given and gave back, what woke a turn, or the item's text. */
function stepText(i: Item, text?: string): string | undefined {
  const d = dataOf(i)
  if (i.type === 'brain.turn') {
    const n = Array.isArray(d.wakes) ? d.wakes.length : 0
    return `${n} wake${n === 1 ? '' : 's'}${d.resumed ? ' · resumed its claude session' : ''}`
  }
  if (i.type === 'brain.tool_call') {
    // In a few words: the whole input when it is short, and the output's shape.
    const input = d.input && typeof d.input === 'object' && Object.keys(d.input).length ? JSON.stringify(d.input) : ''
    const out = str(d.output)
    const json = out ? parseJSON(out) : undefined
    const said = json !== undefined ? jsonSummary(json) : out.length > 160 ? `${out.slice(0, 160)}…` : out
    return [input.length > 160 ? jsonSummary(d.input) : input, said && `→ ${said}`].filter(Boolean).join('   ') || undefined
  }
  return text
}

const nowrap = { whiteSpace: 'nowrap', width: '1%' } as const

/** Every step of the session in order: when, how long after the start, what, how long it took. */
function Steps({ items, started }: { items: Item[]; started: string }) {
  const t0 = Date.parse(started)
  const steps = useMemo(() => items.filter((i) => STEP_TYPES.has(i.type)).map((i) => ({ i, at: stepAt(i) })).sort((a, b) => a.at - b.at), [items])
  const [open, setOpen] = useState<string | null>(null)
  if (steps.length === 0) return <Text size="sm" c="dimmed">No steps recorded.</Text>
  return (
    <Card p={0}>
      <Table.ScrollContainer minWidth={720}>
        <Table verticalSpacing="xs" horizontalSpacing="sm" highlightOnHover>
          <Table.Thead>
            <Table.Tr>
              <Table.Th style={nowrap}>Time</Table.Th>
              <Table.Th style={nowrap}>After</Table.Th>
              <Table.Th style={nowrap}>Step</Table.Th>
              <Table.Th>What</Table.Th>
              <Table.Th style={{ ...nowrap, textAlign: 'right' }}>Took</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {steps.map(({ i, at }, n) => {
              const gap = n > 0 ? at - steps[n - 1].at : 0
              const k = KIND[i.type] ?? { label: i.type, color: 'gray' }
              const { title, text } = describe(i)
              const more = stepText(i, text)
              const ms = took(i)
              const bad = failed(i)
              const shown = open === i.id
              return [
                gap >= 60_000 && (
                  <Table.Tr key={`${i.id}-gap`}>
                    <Table.Td colSpan={5} py={4}><Text size="xs" c="dimmed" ta="center">— {fmtMs(gap)} later —</Text></Table.Td>
                  </Table.Tr>
                ),
                <Table.Tr key={i.id} id={`step-${i.id}`} bg={i.type === 'brain.turn' ? 'var(--mantine-color-default-hover)' : undefined} style={{ cursor: 'pointer', verticalAlign: 'top' }} onClick={() => setOpen(shown ? null : i.id)} aria-expanded={shown}>
                  <Table.Td style={nowrap}><Tooltip label={fmtDateTime(at)}><Text size="xs" className="mono">{fmtTime(at)}</Text></Tooltip></Table.Td>
                  <Table.Td style={nowrap}><Text size="xs" c="dimmed">+{fmtMs(Math.max(0, at - t0))}</Text></Table.Td>
                  <Table.Td style={nowrap}><Badge size="sm" variant="light" color={bad ? 'urgent' : k.color} styles={{ root: { minWidth: 'max-content' } }}>{k.label}</Badge></Table.Td>
                  <Table.Td style={{ minWidth: 0 }}>
                    <Text size="sm" fw={500} c={bad ? 'urgent.4' : undefined} lineClamp={shown ? undefined : 1}>{title}</Text>
                    {more && <Text size="xs" c="dimmed" mt={2} lineClamp={shown ? undefined : 2} style={{ overflowWrap: 'anywhere' }}>{more}</Text>}
                  </Table.Td>
                  <Table.Td style={{ ...nowrap, textAlign: 'right' }}><Text size="xs" fw={ms !== undefined && ms >= 5000 ? 600 : undefined}>{ms !== undefined ? fmtMs(ms) : ''}</Text></Table.Td>
                </Table.Tr>,
                shown && (
                  <Table.Tr key={`${i.id}-open`}>
                    <Table.Td colSpan={5} px="md" py="sm" bg="var(--mantine-color-default-hover)"><Line item={i} /></Table.Td>
                  </Table.Tr>
                ),
              ]
            })}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
      <Text size="xs" c="dimmed" p="sm">{steps.length} steps. Click one for its full record.</Text>
    </Card>
  )
}
