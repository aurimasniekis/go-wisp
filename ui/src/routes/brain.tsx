import { Accordion, Badge, Button, Card, Group, SegmentedControl, Select, Stack, Switch, Table, Text, TextInput, Title, Tooltip } from '@mantine/core'
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useState } from 'react'
import { api, check, unwrap, type Schemas } from '@/api/client'
import { useLiveBrains, useMe } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { BrainSessionList } from '@/components/BrainSessionList'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { PulseWorld } from '@/components/PulseWorld'
import { ProblemAlert } from '@/components/ProblemAlert'
import { fmtAgo, fmtCost, fmtDateTime, shortId } from '@/lib/format'
import { notifyOk } from '@/lib/notify'

export const Route = createFileRoute('/brain')({ component: Brain })

const liveKey = ['brain', 'live'] as const

function Brain() {
  const live = useLiveBrains()
  return (
    <>
      <PageHeader title="Brain" description="The live assistants' brain sessions with their holds, and every session's history." />
      <Stack gap="md">
        <ErrorAlert error={live.error} />
        {live.data?.length === 0 && (
          <Card>
            <Text size="sm" c="dimmed">
              No live assistants are running: they start with a gateway (<AnchorLink to="/telegram">Telegram</AnchorLink>). The{' '}
              <AnchorLink to="/playground">playground</AnchorLink> runs its own brain.
            </Text>
          </Card>
        )}
        {live.data?.map((b) => <LiveBrain key={b.operator} brain={b} />)}
        <History />
      </Stack>
    </>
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
        <Text size="xs" c="dimmed">{brain.sessions.length} session{brain.sessions.length === 1 ? '' : 's'}</Text>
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
      {brain.running && <BrainSessionList sessions={brain.sessions} empty="No sessions right now." />}
      {brain.running && admin && <Wake brain={brain} />}
    </Card>
  )
}

/** Wake a session (or a routine) as an outside system would. */
function Wake({ brain }: { brain: Schemas['LiveBrain'] }) {
  const qc = useQueryClient()
  const [thread, setThread] = useState<string | null>(null)
  const [text, setText] = useState('')
  const wake = useMutation({
    mutationFn: async () => check(await api.POST('/brain/wake', { body: { operator: brain.operator, thread: thread ?? undefined, text } })),
    onSuccess: () => {
      notifyOk('Wake sent')
      setText('')
      void qc.invalidateQueries({ queryKey: liveKey })
    },
  })
  return (
    <form onSubmit={(e) => { e.preventDefault(); wake.mutate() }}>
      <Group align="flex-end" gap="xs" mt="sm">
        <Select label="Wake" placeholder="A new session (if a routine takes it)" clearable value={thread} onChange={setThread} w={260}
          data={brain.sessions.map((s) => ({ value: s.thread, label: `${s.purpose.slice(0, 40)} (${shortId(s.thread, 6)})` }))} />
        <TextInput aria-label="Wake text" placeholder="What the outside system says" value={text} onChange={(e) => setText(e.currentTarget.value)} style={{ flex: 1 }} />
        <Button type="submit" disabled={!text.trim()} loading={wake.isPending}>Wake</Button>
      </Group>
      <ProblemAlert error={wake.error} />
    </form>
  )
}

type State = 'all' | 'open' | 'ended'

/** Every brain session from its items, newest first. */
function History() {
  const [state, setState] = useState<State>('all')
  const [playground, setPlayground] = useState(false)
  const query = { state: state === 'all' ? undefined : state, playground: playground ? undefined : ('false' as const), limit: 50 }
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
          <Switch size="xs" label="Playground too" checked={playground} onChange={(e) => setPlayground(e.currentTarget.checked)} />
          <SegmentedControl size="xs" value={state} onChange={(v) => setState(v as State)}
            data={[{ value: 'all', label: 'All' }, { value: 'open', label: 'Open' }, { value: 'ended', label: 'Ended' }]} />
        </Group>
      </Group>
      <ErrorAlert error={q.error} />
      {q.isSuccess && rows.length === 0 && <Text size="sm" c="dimmed">No brain sessions{state === 'all' ? '' : ` ${state}`} yet.</Text>}
      {rows.length > 0 && (
        <Table.ScrollContainer minWidth={760}>
          <Table highlightOnHover verticalSpacing={6}>
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Started</Table.Th>
                <Table.Th>Operator</Table.Th>
                <Table.Th>Purpose</Table.Th>
                <Table.Th>Origin</Table.Th>
                <Table.Th>Turns</Table.Th>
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
                      {s.conversation
                        ? <AnchorLink size="sm" to="/conversations/$conversationId" params={{ conversationId: s.conversation }} lineClamp={1}>{s.purpose || '(no purpose)'}</AnchorLink>
                        : <Text size="sm" lineClamp={1}>{s.purpose || '(no purpose)'}</Text>}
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
                  <Table.Td><Text size="sm">{fmtCost(s.cost_usd)}</Text></Table.Td>
                  <Table.Td>
                    <Group gap={4}>
                      <Badge size="xs" variant="dot" color={s.ended_at ? 'gray' : 'location'}>{s.ended_at ? 'ended' : 'open'}</Badge>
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
