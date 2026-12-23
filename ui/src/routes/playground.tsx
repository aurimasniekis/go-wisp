import { Alert, Badge, Button, Card, Grid, Group, Select, Skeleton, Stack, Switch, Tabs, Text, Tooltip } from '@mantine/core'
import { IconEraser } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'
import { api, unwrap } from '@/api/client'
import { useResources } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { BrainControls, EventLog, PromptsCard, StatusControls, WorldControls } from '@/components/playground/Controls'
import { SourcePane } from '@/components/playground/SourcePane'
import { usePlaygroundRun } from '@/components/playground/usePlaygroundRun'
import { ProblemAlert } from '@/components/ProblemAlert'
import { fmtAgo, fmtTime } from '@/lib/format'
import { chatLines, paneStyle, sourceLabel } from '@/lib/playground'

export const Route = createFileRoute('/playground')({ component: Playground })

function Playground() {
  const qc = useQueryClient()
  const operators = useResources('operator')
  const sources = useResources('source')
  // Refetched now and then: a computed status field may change with the time.
  const runs = useQuery({ queryKey: ['playground'], refetchInterval: 15_000, queryFn: async ({ signal }) => unwrap(await api.GET('/playground', { signal })).items })
  const [picked, setPicked] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const operator = picked ?? operators.data?.[0]?.id ?? null
  const info = runs.data?.find((r) => r.operator === operator)
  // The stream is the operator's: it outlives restarts (a configuration change rebuilds the run).
  const { state, dispatch, stream } = usePlaygroundRun(operator)

  // A pane's answer can come after another operator was picked: it is not for the record on screen.
  const shownOperator = useRef(operator)
  useEffect(() => {
    shownOperator.current = operator
  }, [operator])
  const record: typeof dispatch = (a) => {
    if (shownOperator.current === operator) dispatch(a)
  }

  // wisp serve keeps a playground running per operator; asking for the brain on or off restarts it with or without.
  const start = useMutation({
    mutationFn: async (v: { operator: string; brain: boolean }) => unwrap(await api.POST('/playground/{operator}/start', { params: { path: { operator: v.operator } }, body: { brain: v.brain } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['playground'] }),
  })
  // Only when it is not running (it failed to start, or was stopped through the API).
  const ensure = async () => {
    if (!info) await start.mutateAsync({ operator: operator!, brain: false })
  }
  // One Front session until cleared: clearing saves the conversations and starts afresh from the stored setup.
  const clear = useMutation({
    mutationFn: async (op: string) => unwrap(await api.POST('/playground/{operator}/clear', { params: { path: { operator: op } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['playground'] }),
  })
  // Another operator's start or clear does not load or fail here.
  const starting = start.variables?.operator === operator ? start : null
  const clearing = clear.variables === operator ? clear : null
  const docs = new Map((sources.data ?? []).map((s) => [s.id, (s.doc ?? {}) as Record<string, unknown>]))
  // One chat at a time: the picked source's, with unread counts on the others (a brain note may land anywhere).
  const [chosen, setChosen] = useState<string | null>(null)
  // Before it runs, every source in the setup (a run has them all).
  const srcs = info?.sources ?? (sources.data ?? []).map((s) => s.id)
  const live = info?.live ?? []
  const source = srcs.includes(chosen ?? '') ? chosen : (srcs[0] ?? null)
  const [read, setRead] = useState<Record<string, number>>({})
  const count = (s: string) => state.panes[s]?.length ?? 0
  const shown = source ? count(source) : 0
  useEffect(() => {
    if (source) setRead((r) => (r[source] === shown ? r : { ...r, [source]: shown }))
  }, [source, shown])
  useEffect(() => setRead({}), [operator])
  // A record that started again (a clear, a restart of wisp) holds fewer lines than were read of the one before.
  useEffect(() => {
    setRead((r) => {
      const next = Object.fromEntries(Object.entries(r).map(([s, n]) => [s, Math.min(n, state.panes[s]?.length ?? 0)]))
      return Object.keys(r).some((s) => next[s] !== r[s]) ? next : r
    })
  }, [state.panes])

  return (
    <>
      <PageHeader title="Playground" description="Try an operator's assistant without the gateways: deliveries come back here, and its conversations are flagged playground." />
      <Card mb="md" p="sm">
        <Group justify="space-between" align="flex-end">
          <Group gap="sm" align="flex-end">
            <Select label="Operator" w={180} data={(operators.data ?? []).map((o) => o.id)} value={operator} allowDeselect={false}
              onChange={setPicked} />
            <Switch label="Brain" checked={!!info?.brain} disabled={starting?.isPending || clearing?.isPending || busy}
              onChange={(e) => start.mutate({ operator: operator!, brain: e.currentTarget.checked })}
              description={`${info?.brain ? `Runs tasks with the real MCP servers${info.mcp?.length ? ` (${info.mcp.join(', ')})` : ''}` : 'Shows tasks only'}; switching clears the playground`} />
          </Group>
          <Group gap="xs">
            {info ? <Badge color="location" variant="dot">session since {fmtAgo(info.started_at)}</Badge> : <Badge color="gray">not running</Badge>}
            <Badge color={stream === 'live' ? 'location' : stream === 'ended' ? 'gray' : 'time'} variant="light">stream {stream}</Badge>
            {operator && <AnchorLink to="/conversations" search={{ operator, playground: 'true' }} size="xs">Saved conversations</AnchorLink>}
            <Tooltip label="Save the conversation and start a new session from the stored setup">
              <Button variant="default" leftSection={<IconEraser size={14} />} loading={clearing?.isPending || starting?.isPending} disabled={busy || !operator}
                onClick={() => (info ? clear.mutate(operator!) : start.mutate({ operator: operator!, brain: false }))}>Clear playground</Button>
            </Tooltip>
          </Group>
        </Group>
        {info?.changed && (
          <Alert mt="sm" color="time" p="xs">
            <Text size="xs">The setup changed since this session started; it goes on with the old one. Clear the playground to use the new setup (Prompts shows what changes).</Text>
          </Alert>
        )}
        {state.cleared && (
          <Text size="xs" c="dimmed" mt="sm">
            Cleared at {fmtTime(state.cleared.at)}.{' '}
            {state.cleared.conversations.length > 0 ? <>Saved: {state.cleared.conversations.map((id, i) => (
              <span key={id}>{i > 0 && ', '}<AnchorLink to="/conversations/$conversationId" params={{ conversationId: id }} search={{}} size="xs">conversation {i + 1}</AnchorLink></span>
            ))}.</> : 'There was no conversation to save.'}
          </Text>
        )}
        <ProblemAlert error={starting?.error ?? clearing?.error} />
        <ErrorAlert error={runs.error ?? operators.error} />
      </Card>

      {runs.isPending && <Skeleton h={300} />}
      {runs.data && !operator && <Text c="dimmed" size="sm" ta="center" py="xl">There are no operators.</Text>}
      {runs.data && operator && (
        <Grid gap="md">
          <Grid.Col span={{ base: 12, xl: info ? 8 : 12 }}>
            {state.ended && <Alert color="gray" mb="sm">This run has stopped.</Alert>}
            <Tabs value={source} onChange={setChosen} mb="sm" keepMounted={false}>
              <Tabs.List aria-label="Sources">
                {srcs.map((s) => {
                  const unread = s === source ? 0 : count(s) - (read[s] ?? 0)
                  return (
                    <Tabs.Tab key={s} value={s} title={(docs.get(s)?.summary as string | undefined) ?? s}
                      rightSection={unread > 0 ? <Badge size="xs" circle color="urgent" aria-label={`${unread} unread`}>{unread}</Badge>
                        : live.includes(s) ? <Badge size="xs" color="location" variant="dot">call</Badge> : null}>
                      {sourceLabel(s)}
                    </Tabs.Tab>
                  )
                })}
              </Tabs.List>
            </Tabs>
            {source && (
              <SourcePane key={`${operator}/${source}`} operator={operator} source={source} summary={docs.get(source)?.summary as string | undefined} style={paneStyle(docs.get(source))}
                lines={chatLines(state, source)} live={live.includes(source)} busy={busy || !!starting?.isPending} setBusy={setBusy} dispatch={record} ensure={ensure} />
            )}
            {Object.keys(state.panes).filter((s) => !srcs.includes(s)).map((s) => (
              <Text key={s} size="xs" c="dimmed" mt="xs">Delivered to {s}, which has no pane: {state.panes[s].length} line(s).</Text>
            ))}
          </Grid.Col>
          {info && (
          <Grid.Col span={{ base: 12, xl: 4 }}>
            <Stack gap="sm">
              <PromptsCard operator={operator} startedAt={info.started_at} />
              <StatusControls key={`${info.operator}/${info.started_at}`} info={info} busy={busy} setBusy={setBusy} dispatch={record} />
              <WorldControls key={`world/${info.operator}`} info={info} />
              <BrainControls key={`brain/${info.operator}`} info={info} />
              <EventLog events={state.events} />
            </Stack>
          </Grid.Col>
          )}
        </Grid>
      )}
    </>
  )
}
