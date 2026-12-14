import { Accordion, Badge, Button, Card, Code, Group, Select, Stack, Tabs, Text, TextInput, Title } from '@mantine/core'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api, check, unwrap } from '@/api/client'
import { useConversations, useResources } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ConversationBadges } from '@/components/conversation/ConversationBadges'
import { JsonEditor, parseDoc } from '@/components/JsonEditor'
import { CodeView } from '@/components/CodeView'
import { ErrorAlert } from '@/components/ErrorAlert'
import { ProblemAlert } from '@/components/ProblemAlert'
import { fmtAgo, fmtCost, fmtTime, shortId } from '@/lib/format'
import { prettyJSON } from '@/lib/highlight'
import { describe } from '@/lib/items'
import { notifyOk } from '@/lib/notify'
import type { PgAction, PgEvent, PgInfo } from '@/lib/playground'

/** A value typed as text: JSON when it is JSON (true, 12, "x", {…}), else the text itself. */
const typed = (s: string): unknown => {
  try {
    return JSON.parse(s)
  } catch {
    return s
  }
}

/**
 * The operator's status: the fields computed from states and events (read-only; the World card changes their
 * inputs), and the fields set directly, as a JSON object. The setup's status fields are listed for reference.
 */
export function StatusControls({ info, busy, setBusy, dispatch }: { info: PgInfo; busy: boolean; setBusy: (b: boolean) => void; dispatch: (a: PgAction) => void }) {
  const fields = useResources('status_field').data ?? []
  const [text, setText] = useState(() => JSON.stringify(info.status, null, 2))
  const parsed = parseDoc(text)
  const bad = parsed.doc && Object.entries(parsed.doc).find(([, v]) => typeof v !== 'string')
  const computedHere = parsed.doc && Object.keys(parsed.doc).find((k) => info.computed_fields.includes(k))
  const error = parsed.error ?? (bad ? `${bad[0]}: values are strings` : computedHere ? `${computedHere} is computed; it cannot be set here` : undefined)
  const dirty = !error && JSON.stringify(parsed.doc) !== JSON.stringify(info.status)
  const qc = useQueryClient()
  const apply = useMutation({
    mutationFn: async () => {
      setBusy(true)
      const clean = Object.fromEntries(Object.entries(parsed.doc ?? {}).filter(([, v]) => v !== '')) as Record<string, string>
      return unwrap(await api.POST('/playground/{operator}/status', { params: { path: { operator: info.operator } }, body: { status: clean } }))
    },
    onSuccess: (ev) => {
      dispatch({ type: 'event', ev })
      void qc.invalidateQueries({ queryKey: ['playground'] })
    },
    onSettled: () => setBusy(false),
  })
  return (
    <Card p="sm">
      <Title order={6} mb="xs">Status</Title>
      <Stack gap={6}>
        {info.computed_fields.length > 0 && (
          <>
            <Text size="xs" c="dimmed">Computed from states and events</Text>
            <CodeView code={prettyJSON(Object.fromEntries(info.computed_fields.map((f) => [f, info.computed[f] ?? null])))} lang="json" label="Computed status" />
          </>
        )}
        <Text size="xs" c="dimmed">Set directly</Text>
        <JsonEditor aria-label="Status" minRows={3} maxRows={14} value={text} onChange={setText} error={text.trim() ? error : undefined} />
        <ProblemAlert error={apply.error} />
        <Group justify="flex-end">
          <Button size="xs" disabled={!dirty || busy} loading={apply.isPending} onClick={() => apply.mutate()}>Apply status</Button>
        </Group>
        {fields.length > 0 && (
          <Accordion variant="default" chevronPosition="left">
            <Accordion.Item value="fields">
              <Accordion.Control><Text size="xs" c="dimmed">Status fields in the setup ({fields.length})</Text></Accordion.Control>
              <Accordion.Panel>
                <Stack gap={6}>
                  {fields.map((f) => {
                    const doc = (f.doc ?? {}) as { name?: string; doc?: string; expr?: string; values?: { name: string }[] }
                    return (
                      <Stack key={f.id} gap={2}>
                        <Text size="xs">
                          <Text span size="xs" className="mono" fw={600}>{doc.name ?? f.id}</Text>
                          {doc.values?.length ? <Text span size="xs" className="mono" c="dimmed">: {doc.values.map((v) => v.name).join(' | ')}</Text> : <Text span size="xs" c="dimmed">: any text</Text>}
                          {doc.doc && <Text span size="xs" c="dimmed"> · {doc.doc}</Text>}
                        </Text>
                        {doc.expr && <Code block fz="xs">{doc.expr}</Code>}
                      </Stack>
                    )
                  })}
                </Stack>
              </Accordion.Panel>
            </Accordion.Item>
          </Accordion>
        )}
      </Stack>
    </Card>
  )
}

/** What Pulse would report: an event or a state change. They feed the computed status, and the brain when it runs. */
export function WorldControls({ info }: { info: PgInfo }) {
  const op = info.operator
  const qc = useQueryClient()
  const [subject, setSubject] = useState('')
  const [data, setData] = useState('{}')
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const done = (what: string) => () => {
    notifyOk(what)
    void qc.invalidateQueries({ queryKey: ['playground'] })
  }
  const parsed = parseDoc(data)
  const event = useMutation({
    mutationFn: async () => check(await api.POST('/playground/{operator}/event', { params: { path: { operator: op } }, body: { subject, data: parsed.doc } })),
    onSuccess: done('Event sent'),
  })
  const state = useMutation({
    mutationFn: async () => check(await api.POST('/playground/{operator}/state', { params: { path: { operator: op } }, body: { name, value: typed(value) } })),
    onSuccess: done('State changed'),
  })
  return (
    <Card p="sm">
      <Title order={6} mb={4}>World</Title>
      <Text size="xs" c="dimmed" mb="xs">Pulse events and states: they feed the computed status{info.brain ? ' and the brain' : ''}.</Text>
      <Tabs defaultValue="state" keepMounted={false}>
        <Tabs.List mb="xs">
          <Tabs.Tab value="state">State</Tabs.Tab>
          <Tabs.Tab value="event">Event</Tabs.Tab>
        </Tabs.List>
        <Tabs.Panel value="state">
          <Stack gap={6}>
            <TextInput label="Name" placeholder="car.driving" className="mono" value={name} onChange={(e) => setName(e.currentTarget.value)} />
            <TextInput label="Value" description="JSON (true, 12, &quot;x&quot;) or text" className="mono" value={value} onChange={(e) => setValue(e.currentTarget.value)} />
            {Object.keys(info.states).length > 0 && (
              <Text size="xs" c="dimmed">Set here: {Object.entries(info.states).map(([k, v]) => `${k}=${v}`).join(', ')}</Text>
            )}
            <ProblemAlert error={state.error} />
            <Group justify="flex-end"><Button size="xs" disabled={!name.trim()} loading={state.isPending} onClick={() => state.mutate()}>Set state</Button></Group>
          </Stack>
        </Tabs.Panel>
        <Tabs.Panel value="event">
          <Stack gap={6}>
            <TextInput label="Subject" placeholder="evt.home.door.opened" className="mono" value={subject} onChange={(e) => setSubject(e.currentTarget.value)} />
            <JsonEditor label="Data" minRows={3} maxRows={8} value={data} onChange={setData} />
            <ProblemAlert error={event.error} />
            <Group justify="flex-end"><Button size="xs" disabled={!subject.trim() || !!parsed.error} loading={event.isPending} onClick={() => event.mutate()}>Send event</Button></Group>
          </Stack>
        </Tabs.Panel>
      </Tabs>
    </Card>
  )
}

/** Drive the brain as an outside system would (a wake), and see its sessions with their holds. */
export function BrainControls({ info }: { info: PgInfo }) {
  const op = info.operator
  const qc = useQueryClient()
  const sessions = useQuery({
    queryKey: ['playground', op, 'sessions'],
    enabled: info.brain,
    refetchInterval: 10_000,
    queryFn: async ({ signal }) => unwrap(await api.GET('/playground/{operator}/brain/sessions', { params: { path: { operator: op } }, signal })).items,
  })
  const [thread, setThread] = useState<string | null>(null)
  const [wake, setWake] = useState('')
  const done = (what: string) => () => {
    notifyOk(what)
    void qc.invalidateQueries({ queryKey: ['playground', op, 'sessions'] })
  }
  const wakeM = useMutation({
    mutationFn: async () => check(await api.POST('/playground/{operator}/brain/wake', { params: { path: { operator: op } }, body: { thread: thread ?? undefined, text: wake } })),
    onSuccess: () => { setWake(''); done('Wake sent')() },
  })

  if (!info.brain) {
    return (
      <Card p="sm">
        <Title order={6} mb={4}>Brain</Title>
        <Text size="sm" c="dimmed">The brain is off: tasks are shown, not run. Switch the brain on to drive it.</Text>
      </Card>
    )
  }
  return (
    <Card p="sm">
      <Title order={6} mb="xs">Brain</Title>
      <Text size="xs" c="dimmed" mb="xs">Wake a session as an outside system would.</Text>
      <Stack gap={6}>
        <Select label="Session" placeholder="A new session (if a routine takes it)" clearable value={thread} onChange={setThread}
        data={(sessions.data ?? []).map((s) => ({ value: s.thread, label: `${s.purpose.slice(0, 50)} (${shortId(s.thread, 6)})` }))} />
        <TextInput label="Text" value={wake} onChange={(e) => setWake(e.currentTarget.value)} placeholder="What the outside system says" />
        <ProblemAlert error={wakeM.error} />
        <Group justify="flex-end"><Button size="xs" disabled={!wake.trim()} loading={wakeM.isPending} onClick={() => wakeM.mutate()}>Wake</Button></Group>
      </Stack>
      <Title order={6} mt="md" mb="xs">Sessions</Title>
      <ProblemAlert error={sessions.error} />
      {sessions.data?.length === 0 && <Text size="sm" c="dimmed">No brain sessions yet.</Text>}
      <Accordion variant="contained" chevronPosition="left">
        {(sessions.data ?? []).map((s) => {
          const holds = (s.subs?.length ?? 0) + (s.watches?.length ?? 0) + (s.timers?.length ?? 0)
          return (
            <Accordion.Item key={s.thread} value={s.thread}>
              <Accordion.Control>
                <Group gap={6} wrap="nowrap">
                  <Badge color={s.state === 'running' ? 'location' : 'gray'} variant="dot">{s.state}</Badge>
                  <Text size="sm" lineClamp={1}>{s.purpose}</Text>
                </Group>
              </Accordion.Control>
              <Accordion.Panel>
                <Stack gap={4}>
                  <Text size="xs" c="dimmed">{s.origin}{s.ability ? ` · ${s.ability}` : ''}{s.routine ? ` · routine ${s.routine}` : ''} · started {fmtAgo(s.started)}</Text>
                  <Text size="xs">{s.turns} turns · {s.notes} notes · {fmtCost(s.cost_usd)} · {holds} hold{holds === 1 ? '' : 's'}</Text>
                  {s.subs?.map((h) => <Text key={h.id} size="xs" className="mono">sub {h.subject}{h.once ? ' (once)' : ''}: {h.note}</Text>)}
                  {s.watches?.map((h) => <Text key={h.id} size="xs" className="mono">watch {h.name} {h.cond}{h.once ? ' (once)' : ''}: {h.note}</Text>)}
                  {s.timers?.map((h) => <Text key={h.id} size="xs" className="mono">timer {h.cron || fmtTime(h.at)}: {h.note}</Text>)}
                  {s.question && <Text size="xs">Asked: {s.question.text} (until {fmtTime(s.question.expires)})</Text>}
                  {s.summary && <Text size="xs" c="dimmed">{s.summary}</Text>}
                  {s.error && <Text size="xs" c="urgent.4">{s.error}</Text>}
                </Stack>
              </Accordion.Panel>
            </Accordion.Item>
          )
        })}
      </Accordion>
    </Card>
  )
}

/** What one event was started by: the page's input, said briefly. */
function eventInput(e: PgEvent): string {
  if (e.kind === 'system') return e.cause === 'clear' ? 'cleared' : (e.note ?? 'the setup changed')
  if (e.kind === 'brain' && e.item) return `brain: ${describe(e.item).title}`
  if (e.message) return `${e.message.source}: ${e.message.text}`
  if (e.live) return `${e.live.source}: call ${e.live.active ? 'started' : 'ended'}`
  if (e.status) {
    const set = Object.entries(e.status).filter(([, v]) => v)
    return set.length ? `status ${set.map(([k, v]) => `${k}=${v}`).join(', ')}` : 'status cleared'
  }
  const b = e.input
  if (!b) return ''
  if (e.cause === 'event') return `${b.subject}${b.data && Object.keys(b.data).length ? ` ${JSON.stringify(b.data)}` : ''}`
  if (e.cause === 'state') return `${b.name}: ${b.from || '(unset)'} → ${b.value}`
  return `${b.thread ? `session ${shortId(b.thread, 6)}` : 'new session'}: ${b.text}`
}

/** Everything that happened in the run, newest first: what the page sent, each turn's tasks, problems and errors. */
export function EventLog({ events }: { events: PgEvent[] }) {
  const shown = [...events].reverse().slice(0, 100)
  return (
    <Card p="sm">
      <Title order={6} mb="xs">Log</Title>
      {shown.length === 0 && <Text size="sm" c="dimmed">Nothing yet.</Text>}
      <Stack gap={6}>
        {shown.map((e) => {
          const input = eventInput(e)
          return (
            <Stack key={e.seq} gap={2} pb={4} style={{ borderBottom: '1px solid var(--mantine-color-default-border)' }}>
              <Group gap={6}>
                <Text size="xs" c="dimmed" className="mono">#{e.seq} {fmtTime(e.at)}</Text>
                <Badge size="xs" variant="default">{e.cause}</Badge>
                {e.kind === 'input' && <Badge size="xs" color="mcp" variant="light">input</Badge>}
                {e.kind === 'error' && <Badge size="xs" color="urgent">error</Badge>}
                {(e.kind === 'turn' || e.kind === 'error') && <Text size="xs" c="dimmed">{e.deliveries.length} deliver{e.deliveries.length === 1 ? 'y' : 'ies'}</Text>}
              </Group>
              {input && <Text size="xs" className="mono" lineClamp={3}>{input}</Text>}
              {e.tasks.map((t, i) => (
                <Text key={i} size="xs"><Badge size="xs" color="mcp" mr={4}>{t.new ? `new task${t.ability ? ` · ${t.ability}` : ''}` : 'task'}</Badge>{t.text}
                  <Text span size="xs" c="dimmed"> {t.ran ? '(the brain took it)' : '(shown only: brain off)'}</Text></Text>
              ))}
              {e.problems.map((p, i) => <Text key={i} size="xs" c="urgent.4">{p}</Text>)}
              {(e.error || e.input?.error) && <Text size="xs" c="urgent.4" className="mono">{e.error || e.input?.error}</Text>}
            </Stack>
          )
        })}
      </Stack>
    </Card>
  )
}

/** The operator's playground conversations, newest first, with links to their traces. */
export function PlaygroundConversations({ operator }: { operator: string }) {
  const q = useConversations({ operator, playground: 'true' }, 5)
  const items = q.data?.pages[0]?.items ?? []
  return (
    <Card p="sm">
      <Group justify="space-between" mb="xs">
        <Title order={6}>Trace</Title>
        <AnchorLink to="/conversations" search={{ operator, playground: 'true' }} size="xs">All playground conversations</AnchorLink>
      </Group>
      {items.length === 0 && <Text size="sm" c="dimmed">No playground conversations yet.</Text>}
      <Stack gap={4}>
        {items.map((c) => (
          <Group key={c.id} gap="xs" justify="space-between" wrap="nowrap">
            <AnchorLink to="/conversations/$conversationId" params={{ conversationId: c.id }} search={{}} size="sm" lineClamp={1}>
              {c.summary.first || shortId(c.id)}
            </AnchorLink>
            <ConversationBadges c={c} />
          </Group>
        ))}
      </Stack>
    </Card>
  )
}

/** The system prompts the playground uses: the Front session's, the one clearing would use, and the brain's. */
export function PromptsCard({ operator, startedAt }: { operator: string; startedAt: string }) {
  const q = useQuery({
    queryKey: ['playground', operator, 'prompts', startedAt],
    queryFn: async ({ signal }) => unwrap(await api.GET('/playground/{operator}/prompts', { params: { path: { operator } }, signal })),
  })
  const p = q.data
  return (
    <Card p="sm">
      <Text fw={600} size="sm" mb="xs">Prompts</Text>
      <ErrorAlert error={q.error} />
      {p && (
        <Accordion variant="separated" chevronPosition="left">
          <Accordion.Item value="front">
            <Accordion.Control><Text size="sm">Front · {p.front.model}{p.front.started_at ? ` · since ${fmtTime(p.front.started_at)}` : ' · next session'}</Text></Accordion.Control>
            <Accordion.Panel><CodeView code={p.front.prompt} lang="markdown" /></Accordion.Panel>
          </Accordion.Item>
          {p.next && (
            <Accordion.Item value="next">
              <Accordion.Control><Text size="sm" c="time">After clearing · {p.next.model}</Text></Accordion.Control>
              <Accordion.Panel><CodeView code={p.next.prompt} lang="markdown" /></Accordion.Panel>
            </Accordion.Item>
          )}
          {p.brain && (
            <Accordion.Item value="brain">
              <Accordion.Control><Text size="sm">Brain · {p.brain.model}</Text></Accordion.Control>
              <Accordion.Panel><CodeView code={p.brain.prompt} lang="markdown" /></Accordion.Panel>
            </Accordion.Item>
          )}
        </Accordion>
      )}
    </Card>
  )
}
