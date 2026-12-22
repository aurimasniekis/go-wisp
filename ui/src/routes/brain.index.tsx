import { Accordion, Badge, Box, Button, Card, Grid, Group, SegmentedControl, Select, SimpleGrid, Stack, Switch, Table, Text, TextInput, Title, Tooltip } from '@mantine/core'
import { IconAlertTriangle, IconCalendarClock, IconEye, IconMessages } from '@tabler/icons-react'
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useId, useMemo, useState, type ReactNode } from 'react'
import { api, check, unwrap, type Schemas } from '@/api/client'
import { useLiveBrains, useMe } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { ProblemAlert } from '@/components/ProblemAlert'
import { PulseWorld } from '@/components/PulseWorld'
import { SaveLock } from '@/components/SaveLock'
import { toolName } from '@/lib/items'
import { fmtAgo, fmtCost, fmtDateTime, fmtMs, shortId } from '@/lib/format'
import { notifyOk } from '@/lib/notify'

export const Route = createFileRoute('/brain/')({ component: Brain })

const liveKey = ['brain', 'live'] as const

type Range = '24' | '168' | '720'

function Brain() {
  const live = useLiveBrains()
  const [range, setRange] = useState<Range>('24')
  const stats = useQuery({
    queryKey: ['brain', 'stats', range],
    refetchInterval: 30_000,
    queryFn: async ({ signal }) => unwrap(await api.GET('/brain/stats', { params: { query: { hours: Number(range) } }, signal })),
  })
  const brains = live.data ?? []
  return (
    <>
      <PageHeader title="Brain" description="What the brain is doing, has scheduled and has done: sessions, triggers, tools, times and problems."
        actions={
          <SegmentedControl size="xs" value={range} onChange={(v) => setRange(v as Range)} aria-label="Period"
            data={[{ value: '24', label: '24 hours' }, { value: '168', label: '7 days' }, { value: '720', label: '30 days' }]} />
        } />
      <Stack gap="md">
        <ErrorAlert error={live.error ?? stats.error} />
        {live.data?.length === 0 && (
          <Card>
            <Text size="sm" c="dimmed">
              No live assistants are running: they start with a gateway (<AnchorLink to="/telegram">Telegram</AnchorLink>). The{' '}
              <AnchorLink to="/playground">playground</AnchorLink> runs its own brain.
            </Text>
          </Card>
        )}
        {stats.data && <Tiles stats={stats.data} />}
        <Grid gap="md">
          <Grid.Col span={{ base: 12, lg: 7 }}>
            <Stack gap="md">
              <Schedule brains={brains} />
              <OpenSessions brains={brains} />
            </Stack>
          </Grid.Col>
          <Grid.Col span={{ base: 12, lg: 5 }}>
            <Stack gap="md">
              {stats.data && <Activity stats={stats.data} />}
              {stats.data && <Recent stats={stats.data} />}
            </Stack>
          </Grid.Col>
        </Grid>
        {stats.data && <Tools stats={stats.data} />}
        <History />
        {brains.map((b) => <LiveBrain key={b.operator} brain={b} />)}
      </Stack>
    </>
  )
}

function Tile({ label, value, sub, color }: { label: string; value: ReactNode; sub?: ReactNode; color?: string }) {
  return (
    <Card p="sm">
      <Text size="xs" c="dimmed">{label}</Text>
      <Text size="xl" fw={600} c={color}>{value}</Text>
      {sub && <Text size="xs" c="dimmed">{sub}</Text>}
    </Card>
  )
}

/** The period's numbers. */
function Tiles({ stats: s }: { stats: Schemas['ConversationBrainStats'] }) {
  const origins = Object.entries(s.by_origin ?? {}).sort((a, b) => b[1] - a[1]).map(([k, v]) => `${v} ${k || '?'}`).join(' · ')
  const toolCalls = s.tools.reduce((n, t) => n + t.calls, 0)
  const toolErrors = s.tools.reduce((n, t) => n + t.errors, 0)
  return (
    <SimpleGrid cols={{ base: 2, sm: 3, lg: 6 }} spacing="sm">
      <Tile label="Sessions" value={s.sessions} sub={origins || 'none started'} />
      <Tile label="Turns" value={s.turns} sub={s.turn_errors ? `${s.turn_errors} failed` : 'none failed'} color={s.turn_errors ? 'urgent.4' : undefined} />
      <Tile label="Turn time" value={s.turns ? fmtMs(s.turn_avg_ms) : '—'} sub={s.turns ? `longest ${fmtMs(s.turn_max_ms)}` : undefined} />
      <Tile label="Tool calls" value={toolCalls} sub={toolErrors ? `${toolErrors} failed` : `${s.tools.length} tools`} color={toolErrors ? 'urgent.4' : undefined} />
      <Tile label="Cost" value={fmtCost(s.cost_usd)} sub={`${s.notes} notes · ${s.workers} workers`} />
      <Tile label="Problems" value={s.problems} sub={s.advice ? `${s.advice} advice` : 'no advice asked'} color={s.problems ? 'urgent.4' : undefined} />
    </SimpleGrid>
  )
}

interface Planned {
  at: number
  kind: 'timer' | 'routine' | 'question'
  label: string
  detail: string
  thread?: string
  repeat?: string
}

interface Waiting {
  key: string
  kind: string
  what: string
  note: string
  thread: string
  purpose: string
}

/** What will happen on its own: session timers, cron routines and questions' deadlines, by time; and what sessions wait on. */
function Schedule({ brains }: { brains: Schemas['LiveBrain'][] }) {
  const { planned, waiting } = useMemo(() => {
    const planned: Planned[] = []
    const waiting: Waiting[] = []
    for (const b of brains) {
      for (const s of b.sessions) {
        for (const t of s.timers ?? []) {
          planned.push({ at: Date.parse(t.at), kind: 'timer', label: s.purpose, detail: t.note, thread: s.thread, repeat: t.cron || undefined })
        }
        if (s.question) {
          planned.push({ at: Date.parse(s.question.expires), kind: 'question', label: s.purpose,
            detail: `Question expires: ${s.question.text}${s.question.default ? ` (then: ${s.question.default})` : ''}`, thread: s.thread })
        }
        for (const h of s.subs ?? []) waiting.push({ key: s.thread + h.id, kind: 'event', what: h.subject + (h.once ? ' (once)' : ''), note: h.note, thread: s.thread, purpose: s.purpose })
        for (const h of s.watches ?? []) waiting.push({ key: s.thread + h.id, kind: 'state', what: `${h.name} ${h.cond}${h.once ? ' (once)' : ''}`, note: h.note, thread: s.thread, purpose: s.purpose })
        for (const w of s.workers ?? []) waiting.push({ key: s.thread + w, kind: 'worker', what: w, note: 'its report', thread: s.thread, purpose: s.purpose })
      }
      for (const r of b.routines ?? []) {
        if (r.next) planned.push({ at: Date.parse(r.next), kind: 'routine', label: r.id, detail: r.description, repeat: r.cron })
      }
    }
    planned.sort((a, b) => a.at - b.at)
    return { planned, waiting }
  }, [brains])
  const eventRoutines = brains.flatMap((b) => (b.routines ?? []).filter((r) => !r.cron))
  return (
    <Card>
      <Group gap="xs" mb="xs">
        <IconCalendarClock size={16} aria-hidden />
        <Title order={5}>Scheduled</Title>
        <Badge variant="default">{planned.length}</Badge>
      </Group>
      {planned.length === 0 && <Text size="sm" c="dimmed">Nothing scheduled. A session schedules itself with wake_at ("at 19:00, remind me…"); a routine runs on its cron.</Text>}
      {planned.length > 0 && (
        <Table verticalSpacing={4}>
          <Table.Tbody>
            {planned.map((p, i) => (
              <Table.Tr key={i}>
                <Table.Td style={{ whiteSpace: 'nowrap', width: '1%' }}>
                  <Tooltip label={fmtDateTime(p.at)}><Text size="sm" fw={500}>{fmtWhen(p.at)}</Text></Tooltip>
                  {p.repeat && <Text size="xs" c="dimmed" className="mono">{p.repeat}</Text>}
                </Table.Td>
                <Table.Td style={{ width: '1%' }}><Badge size="xs" variant="light" color={p.kind === 'routine' ? 'mcp' : p.kind === 'question' ? 'time' : 'location'}>{p.kind}</Badge></Table.Td>
                <Table.Td>
                  {p.thread
                    ? <AnchorLink size="sm" to="/brain/sessions/$thread" params={{ thread: p.thread }} lineClamp={1}>{p.label}</AnchorLink>
                    : <Text size="sm" className="mono">{p.label}</Text>}
                  <Text size="xs" c="dimmed" lineClamp={2}>{p.detail}</Text>
                </Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      )}
      {waiting.length > 0 && (
        <>
          <Group gap="xs" mt="md" mb={4}><IconEye size={14} aria-hidden /><Text size="sm" fw={600}>Waiting on</Text></Group>
          <Stack gap={4}>
            {waiting.map((w) => (
              <Group key={w.key} gap="xs" wrap="nowrap">
                <Badge size="xs" variant="outline" w={60}>{w.kind}</Badge>
                <Text size="xs" className="mono" lineClamp={1}>{w.what}</Text>
                <Text size="xs" c="dimmed" lineClamp={1} style={{ flex: 1 }}>
                  {w.note} · <AnchorLink size="xs" to="/brain/sessions/$thread" params={{ thread: w.thread }}>{w.purpose.slice(0, 50)}</AnchorLink>
                </Text>
              </Group>
            ))}
          </Stack>
        </>
      )}
      {eventRoutines.length > 0 && (
        <Text size="xs" c="dimmed" mt="sm">Routines on events and states: {eventRoutines.map((r) => `${r.id} (${r.subject || `${r.state ?? ''} ${r.cond ?? ''}`.trim()})`).join(', ')}</Text>
      )}
    </Card>
  )
}

/** "today 19:00", "tomorrow 07:30", or the date. */
export function fmtWhen(at: number, now = Date.now()): string {
  const day = (x: number) => { const d = new Date(x); return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime() }
  const days = Math.round((day(at) - day(now)) / 86_400_000)
  const time = new Date(at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' })
  if (days === 0) return `today ${time}`
  if (days === 1) return `tomorrow ${time}`
  if (days === -1) return `yesterday ${time}`
  return `${new Date(at).toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' })} ${time}`
}

const stateColor = (s: string) => (s === 'active' ? 'location' : s === 'waiting' ? 'time' : s === 'failed' ? 'urgent' : 'gray')

/** The live brains' sessions that are not done. */
function OpenSessions({ brains }: { brains: Schemas['LiveBrain'][] }) {
  const rows = brains.flatMap((b) => b.sessions.filter((s) => s.state !== 'done'))
  return (
    <Card>
      <Group gap="xs" mb="xs">
        <Title order={5}>Open sessions</Title>
        <Badge variant="default">{rows.length}</Badge>
      </Group>
      {rows.length === 0 && <Text size="sm" c="dimmed">No session is open.</Text>}
      <Stack gap={6}>
        {rows.map((s) => {
          const holds = (s.subs?.length ?? 0) + (s.watches?.length ?? 0) + (s.timers?.length ?? 0) + (s.workers?.length ?? 0)
          return (
            <Group key={s.thread} gap="xs" wrap="nowrap">
              <Badge size="sm" variant="dot" color={stateColor(s.state)} w={90}>{s.state}</Badge>
              <Stack gap={0} style={{ flex: 1, minWidth: 0 }}>
                <AnchorLink size="sm" to="/brain/sessions/$thread" params={{ thread: s.thread }} lineClamp={1}>{s.purpose}</AnchorLink>
                <Text size="xs" c="dimmed">
                  {s.origin}{s.routine ? ` · ${s.routine}` : ''} · started {fmtAgo(s.started)} · {s.turns} turns · {fmtCost(s.cost_usd)}{holds ? ` · ${holds} hold${holds === 1 ? '' : 's'}` : ''}
                </Text>
              </Stack>
              {s.question && <Badge size="xs" color="time" variant="light">asked</Badge>}
              {s.error && <Tooltip label={s.error} multiline maw={360}><Badge size="xs" color="urgent" variant="light">error</Badge></Tooltip>}
            </Group>
          )
        })}
      </Stack>
    </Card>
  )
}

/** Turns by hour, and what woke sessions. */
function Activity({ stats: s }: { stats: Schemas['ConversationBrainStats'] }) {
  const max = Math.max(1, ...s.hours.map((h) => h.turns))
  const wakes = Object.entries(s.wakes ?? {}).sort((a, b) => b[1] - a[1])
  return (
    <Card>
      <Title order={5} mb="xs">Activity</Title>
      {s.hours.length === 0 && <Text size="sm" c="dimmed">No turns in this period.</Text>}
      {s.hours.length > 0 && (
        <Group gap={2} align="flex-end" h={70} wrap="nowrap" aria-label="Turns by hour">
          {s.hours.map((h) => (
            <Tooltip key={h.hour} label={`${fmtDateTime(h.hour)}: ${h.turns} turns · ${fmtCost(h.cost_usd)}${h.problems ? ` · ${h.problems} problems` : ''}`}>
              <Box style={{ flex: 1, minWidth: 3, maxWidth: 18, height: `${Math.max(4, (h.turns / max) * 100)}%`, borderRadius: 2,
                background: h.problems ? 'var(--mantine-color-urgent-6)' : 'var(--mantine-color-mcp-6)' }} />
            </Tooltip>
          ))}
        </Group>
      )}
      <Text size="sm" fw={600} mt="md" mb={4}>Triggers</Text>
      {wakes.length === 0 && <Text size="xs" c="dimmed">Nothing woke the brain.</Text>}
      <Group gap={6}>
        {wakes.map(([k, v]) => <Badge key={k} variant="light" color="mcp">{k || '?'} · {v}</Badge>)}
      </Group>
    </Card>
  )
}

/** The latest problems and advice. */
function Recent({ stats: s }: { stats: Schemas['ConversationBrainStats'] }) {
  return (
    <Card>
      <Group gap="xs" mb="xs"><IconAlertTriangle size={16} aria-hidden /><Title order={5}>Recent problems</Title></Group>
      {s.recent.length === 0 && <Text size="sm" c="dimmed">No problems in this period.</Text>}
      <Stack gap={6}>
        {s.recent.map((r) => (
          <Stack key={r.id} gap={0}>
            <Group gap={6}>
              <Badge size="xs" variant="light" color={r.type === 'brain.advice' ? 'time' : 'urgent'}>{r.type === 'brain.advice' ? 'advice' : 'problem'}</Badge>
              <Text size="xs" c="dimmed">{fmtAgo(r.at)}</Text>
              {r.thread && <AnchorLink size="xs" to="/brain/sessions/$thread" params={{ thread: r.thread }} search={{ item: r.id }}>session</AnchorLink>}
            </Group>
            <Text size="xs" lineClamp={3}>{r.text}</Text>
          </Stack>
        ))}
      </Stack>
    </Card>
  )
}

/** Every tool the brain called in the period. */
function Tools({ stats: s }: { stats: Schemas['ConversationBrainStats'] }) {
  return (
    <Card>
      <Title order={5} mb="xs">Tools</Title>
      {s.tools.length === 0 && <Text size="sm" c="dimmed">No tool calls in this period.</Text>}
      {s.tools.length > 0 && (
        <Table.ScrollContainer minWidth={560}>
          <Table verticalSpacing={4} highlightOnHover>
            <Table.Thead>
              <Table.Tr><Table.Th>Tool</Table.Th><Table.Th>Calls</Table.Th><Table.Th>Failed</Table.Th><Table.Th>Average</Table.Th><Table.Th>Longest</Table.Th></Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {s.tools.map((t) => (
                <Table.Tr key={t.name}>
                  <Table.Td><Text size="sm" className="mono">{toolName(t.name)}</Text></Table.Td>
                  <Table.Td><Text size="sm">{t.calls}</Text></Table.Td>
                  <Table.Td><Text size="sm" c={t.errors ? 'urgent.4' : 'dimmed'}>{t.errors}</Text></Table.Td>
                  <Table.Td><Text size="sm">{t.avg_ms ? fmtMs(t.avg_ms) : '—'}</Text></Table.Td>
                  <Table.Td><Text size="sm">{t.max_ms ? fmtMs(t.max_ms) : '—'}</Text></Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
    </Card>
  )
}

/** What the operator's Pulse feed has read: events and states reach the status and the brain's holds. */
function PulseLine({ pulse }: { pulse?: Schemas['PulsefeedStatus'] }) {
  if (!pulse) {
    return <Text size="xs" c="dimmed" mb="xs">No Pulse feed: set the operator's pulse section to wake sessions on events and states.</Text>
  }
  return (
    <Group gap="xs" mb="xs">
      <Badge size="sm" variant="light" color={pulse.connected ? 'location' : 'urgent'}>Pulse {pulse.connected ? 'connected' : 'not connected'}</Badge>
      <Text size="xs" c="dimmed" className="mono">{pulse.subject}</Text>
      <Text size="xs" c="dimmed">{pulse.events} event{pulse.events === 1 ? '' : 's'} · {pulse.states} state change{pulse.states === 1 ? '' : 's'}{pulse.last_read ? ` · read ${fmtAgo(pulse.last_read)}` : ''}</Text>
      {pulse.error && <Text size="xs" c="urgent.4" lineClamp={1}>{pulse.error}</Text>}
      {pulse.publishing && (
        <Tooltip label={pulse.publish_error ?? 'What happens on wisp, under evt.wisp.> (metadata only).'} multiline maw={360}>
          <Text size="xs" c={pulse.publish_error ? 'urgent.4' : 'dimmed'}>
            published {pulse.published}{pulse.dropped ? ` · ${pulse.dropped} dropped` : ''}
          </Text>
        </Tooltip>
      )}
    </Group>
  )
}

/** An operator's live brain: its model, Pulse feed, world and the wake form. */
function LiveBrain({ brain }: { brain: Schemas['LiveBrain'] }) {
  const admin = useMe().data?.roles.includes('admin') ?? false
  return (
    <Card>
      <Group justify="space-between" mb="xs">
        <Group gap="xs">
          <Title order={5}>{brain.operator}</Title>
          <Badge variant="light" color={brain.running ? 'location' : 'gray'}>{brain.running ? 'running' : 'no brain'}</Badge>
          {brain.model && <Badge variant="default">{brain.model}</Badge>}
        </Group>
        <Text size="xs" c="dimmed">{brain.sessions.length} session{brain.sessions.length === 1 ? '' : 's'} · {brain.routines?.length ?? 0} routine{brain.routines?.length === 1 ? '' : 's'}</Text>
      </Group>
      <PulseLine pulse={brain.pulse} />
      <Accordion variant="contained" chevronPosition="left" mb="sm">
        <Accordion.Item value="world">
          <Accordion.Control>
            <Text size="sm">States, events and status <Text span size="xs" c="dimmed">· {brain.world.states.length} state{brain.world.states.length === 1 ? '' : 's'}, {brain.world.events.length} subject{brain.world.events.length === 1 ? '' : 's'}</Text></Text>
          </Accordion.Control>
          <Accordion.Panel><PulseWorld world={brain.world} /></Accordion.Panel>
        </Accordion.Item>
      </Accordion>
      {!brain.running && <Text size="sm" c="dimmed">This assistant runs without a brain: set the brain's image in the <AnchorLink to="/brain-settings">brain settings</AnchorLink>.</Text>}
      {brain.running && admin && <Wake brain={brain} />}
    </Card>
  )
}

/** Wake a session (or a routine) as an outside system would. */
function Wake({ brain }: { brain: Schemas['LiveBrain'] }) {
  const qc = useQueryClient()
  const [thread, setThread] = useState<string | null>(null)
  const [text, setText] = useState('')
  const wakeKey = [useId()]
  const wake = useMutation({
    mutationKey: wakeKey,
    mutationFn: async (body: { operator: string; thread?: string; text: string }) => check(await api.POST('/brain/wake', { body })),
    onSuccess: () => {
      notifyOk('Wake sent')
      setText('')
      void qc.invalidateQueries({ queryKey: liveKey })
    },
  })
  return (
    <form onSubmit={(e) => { e.preventDefault(); wake.mutate({ operator: brain.operator, thread: thread ?? undefined, text }) }}>
      <SaveLock save={wake} mutationKey={wakeKey}>
        <Group align="flex-end" gap="xs">
          <Select label="Wake" placeholder="A new session (if a routine takes it)" clearable value={thread} onChange={setThread} w={260}
            data={brain.sessions.map((s) => ({ value: s.thread, label: `${s.purpose.slice(0, 40)} (${shortId(s.thread, 6)})` }))} />
          <TextInput aria-label="Wake text" placeholder="What the outside system says" value={text} onChange={(e) => setText(e.currentTarget.value)} style={{ flex: 1 }} />
          <Button type="submit" disabled={!text.trim()} loading={wake.isPending}>Wake</Button>
        </Group>
      </SaveLock>
      <ProblemAlert error={wake.error} />
    </form>
  )
}

type State = 'all' | 'open' | 'ended'

const origins = ['front', 'routine', 'schedule', 'event', 'state', 'api']

/** Every brain session from its items, newest first. */
function History() {
  const [state, setState] = useState<State>('all')
  const [origin, setOrigin] = useState<string | null>(null)
  const [problems, setProblems] = useState(false)
  const [playground, setPlayground] = useState(false)
  const query = {
    state: state === 'all' ? undefined : state, origin: origin ?? undefined, problems: problems || undefined,
    playground: playground ? undefined : ('false' as const), limit: 50,
  }
  const q = useInfiniteQuery({
    queryKey: ['conversations', 'brain-sessions', query],
    initialPageParam: '',
    getNextPageParam: (last: { next_before?: string }) => last.next_before || undefined,
    queryFn: async ({ pageParam, signal }) =>
      unwrap(await api.GET('/brain/sessions', { params: { query: { ...query, before: pageParam || undefined } }, signal })),
  })
  const rows = q.data?.pages.flatMap((p) => p.items) ?? []
  return (
    <Card>
      <Group justify="space-between" mb="sm">
        <Title order={5}>Sessions</Title>
        <Group gap="md">
          <Select size="xs" placeholder="Any origin" clearable value={origin} onChange={setOrigin} data={origins} w={130} aria-label="Origin" />
          <Switch size="xs" label="With problems" checked={problems} onChange={(e) => setProblems(e.currentTarget.checked)} />
          <Switch size="xs" label="Playground too" checked={playground} onChange={(e) => setPlayground(e.currentTarget.checked)} />
          <SegmentedControl size="xs" value={state} onChange={(v) => setState(v as State)}
            data={[{ value: 'all', label: 'All' }, { value: 'open', label: 'Open' }, { value: 'ended', label: 'Ended' }]} />
        </Group>
      </Group>
      <ErrorAlert error={q.error} />
      {q.isSuccess && rows.length === 0 && <Text size="sm" c="dimmed">No brain sessions{state === 'all' ? '' : ` ${state}`} yet.</Text>}
      {rows.length > 0 && (
        <Table.ScrollContainer minWidth={900}>
          <Table highlightOnHover verticalSpacing={6}>
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Started</Table.Th>
                <Table.Th>Operator</Table.Th>
                <Table.Th>Purpose</Table.Th>
                <Table.Th>Origin</Table.Th>
                <Table.Th>Turns</Table.Th>
                <Table.Th>Tools</Table.Th>
                <Table.Th>Time</Table.Th>
                <Table.Th>Cost</Table.Th>
                <Table.Th>State</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {rows.map((s) => (
                <Table.Tr key={s.thread}>
                  <Table.Td><Tooltip label={fmtDateTime(s.started_at)}><Text size="xs" c="dimmed">{fmtAgo(s.started_at)}</Text></Tooltip></Table.Td>
                  <Table.Td><Text size="sm">{s.operator}</Text></Table.Td>
                  <Table.Td>
                    <Stack gap={0}>
                      <Group gap={4} wrap="nowrap">
                        <AnchorLink size="sm" to="/brain/sessions/$thread" params={{ thread: s.thread }} lineClamp={1}>{s.purpose || '(no purpose)'}</AnchorLink>
                        {s.conversation && (
                          <Tooltip label="Its conversation">
                            <AnchorLink to="/conversations/$conversationId" params={{ conversationId: s.conversation }} search={{}} aria-label="Conversation"><IconMessages size={14} /></AnchorLink>
                          </Tooltip>
                        )}
                      </Group>
                      {s.summary && <Text size="xs" c="dimmed" lineClamp={1}>{s.summary}</Text>}
                    </Stack>
                  </Table.Td>
                  <Table.Td>
                    <Group gap={4}>
                      <Badge size="xs" variant="default">{s.origin || '?'}</Badge>
                      {s.routine && <Badge size="xs" variant="light">{s.routine}</Badge>}
                      {s.playground && <Badge size="xs" color="mcp" variant="light">playground</Badge>}
                    </Group>
                  </Table.Td>
                  <Table.Td><Text size="sm">{s.turns}</Text></Table.Td>
                  <Table.Td><Text size="sm">{s.tools}{s.tool_errors ? <Text span size="xs" c="urgent.4"> ({s.tool_errors} failed)</Text> : null}</Text></Table.Td>
                  <Table.Td><Text size="sm">{s.turn_ms ? fmtMs(s.turn_ms) : '—'}</Text></Table.Td>
                  <Table.Td><Text size="sm">{fmtCost(s.cost_usd)}</Text></Table.Td>
                  <Table.Td>
                    <Group gap={4}>
                      <Badge size="xs" variant="dot" color={s.ended_at ? (s.outcome === 'failed' ? 'urgent' : 'gray') : 'location'}>
                        {s.ended_at ? (s.outcome === 'failed' ? 'failed' : 'ended') : 'open'}
                      </Badge>
                      {s.problems > 0 && <Badge size="xs" color="urgent" variant="light">{s.problems} problem{s.problems === 1 ? '' : 's'}</Badge>}
                    </Group>
                  </Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
      {q.hasNextPage && <Group justify="center" mt="sm"><Button variant="default" size="xs" loading={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>Load more</Button></Group>}
    </Card>
  )
}
