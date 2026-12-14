import { Alert, Badge, Button, Card, Grid, Group, Select, Skeleton, Stack, Switch, Tabs, Text } from '@mantine/core'
import { IconAlertTriangle, IconPlayerPlay, IconPlayerStop, IconRefresh } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useEffect, useState } from 'react'
import { api, check, unwrap } from '@/api/client'
import { useResources } from '@/api/queries'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { BrainControls, EventLog, PlaygroundConversations, StatusControls, WorldControls } from '@/components/playground/Controls'
import { SourcePane } from '@/components/playground/SourcePane'
import { usePlaygroundRun } from '@/components/playground/usePlaygroundRun'
import { ProblemAlert } from '@/components/ProblemAlert'
import { fmtAgo } from '@/lib/format'
import { paneStyle } from '@/lib/playground'

export const Route = createFileRoute('/playground')({ component: Playground })

function Playground() {
  const qc = useQueryClient()
  const operators = useResources('operator')
  const sources = useResources('source')
  // Refetched now and then: a computed status field may change with the time.
  const runs = useQuery({ queryKey: ['playground'], refetchInterval: 15_000, queryFn: async ({ signal }) => unwrap(await api.GET('/playground', { signal })).items })
  const [picked, setPicked] = useState<string | null>(null)
  const [brain, setBrain] = useState(false)
  const [busy, setBusy] = useState(false)
  const operator = picked ?? operators.data?.[0]?.id ?? null
  const info = runs.data?.find((r) => r.operator === operator)
  const { state, dispatch, stream } = usePlaygroundRun(operator, info?.started_at ?? null)

  const start = useMutation({
    mutationFn: async () => unwrap(await api.POST('/playground/{operator}/start', { params: { path: { operator: operator! } }, body: { brain } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['playground'] }),
  })
  // The first message (or call) starts the playground: no need to press Start.
  const ensure = async () => {
    if (!info) await start.mutateAsync()
  }
  const stop = useMutation({
    mutationFn: async () => check(await api.POST('/playground/{operator}/stop', { params: { path: { operator: operator! } } })),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['playground'] }),
  })
  const restart = useMutation({
    mutationFn: async () => {
      check(await api.POST('/playground/{operator}/stop', { params: { path: { operator: operator! } } }))
      return unwrap(await api.POST('/playground/{operator}/start', { params: { path: { operator: operator! } }, body: { brain } }))
    },
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['playground'] }),
  })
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
  useEffect(() => setRead({}), [info?.started_at])

  return (
    <>
      <PageHeader title="Playground" description="Try an operator's assistant without the gateways: deliveries come back here, and its conversations are flagged playground." />
      <Card mb="md" p="sm">
        <Group justify="space-between" align="flex-end">
          <Group gap="sm" align="flex-end">
            <Select label="Operator" w={180} data={(operators.data ?? []).map((o) => o.id)} value={operator} allowDeselect={false}
              onChange={(v) => { setPicked(v); start.reset() }} />
            <Switch label="Brain" checked={info ? info.brain : brain} disabled={!!info} onChange={(e) => setBrain(e.currentTarget.checked)}
              description={info ? 'Restart to change' : brain ? 'Runs tasks' : 'Shows tasks only'} />
          </Group>
          <Group gap="xs">
            {info ? (
              <>
                <Badge color="location" variant="dot">running since {fmtAgo(info.started_at)}</Badge>
                <Badge color={stream === 'live' ? 'location' : stream === 'ended' ? 'gray' : 'time'} variant="light">stream {stream}</Badge>
                <Button variant="default" leftSection={<IconRefresh size={14} />} loading={restart.isPending} disabled={busy}
                  onClick={() => { setBrain(info.brain); restart.mutate() }}>Restart</Button>
                <Button color="urgent" variant="light" leftSection={<IconPlayerStop size={14} />} loading={stop.isPending} onClick={() => stop.mutate()}>Stop</Button>
              </>
            ) : (
              <Button leftSection={<IconPlayerPlay size={14} />} disabled={!operator} loading={start.isPending} onClick={() => start.mutate()}>Start</Button>
            )}
          </Group>
        </Group>
        <Alert mt="sm" color="time" icon={<IconAlertTriangle size={16} />} p="xs">
          <Text size="xs">
            Every turn is a real model call and costs money. {(info ? info.brain : brain) ? (
              <>With the brain on, its sessions use the operator&apos;s <b>real MCP servers</b>{info?.mcp?.length ? <> ({info.mcp.join(', ')})</> : null}: what it does there really happens.</>
            ) : 'With the brain off, tasks are shown instead of run.'} Starting reads the stored setup; restart after a configuration change.
          </Text>
        </Alert>
        <ProblemAlert error={start.error ?? stop.error ?? restart.error} />
        <ErrorAlert error={runs.error ?? operators.error} />
      </Card>

      {runs.isPending && <Skeleton h={300} />}
      {runs.data && !operator && <Text c="dimmed" size="sm" ta="center" py="xl">There are no operators.</Text>}
      {runs.data && operator && (
        <Grid gutter="md">
          <Grid.Col span={{ base: 12, xl: info ? 8 : 12 }}>
            {state.ended && <Alert color="gray" mb="sm">This run has stopped.</Alert>}
            {!info && <Text c="dimmed" size="xs" mb="xs">Not running: your first message starts it{brain ? ', with the brain' : ''}.</Text>}
            <Tabs value={source} onChange={setChosen} variant="pills" mb="sm" keepMounted={false}>
              <Tabs.List aria-label="Sources">
                {srcs.map((s) => {
                  const unread = s === source ? 0 : count(s) - (read[s] ?? 0)
                  return (
                    <Tabs.Tab key={s} value={s} className="mono"
                      rightSection={unread > 0 ? <Badge size="xs" circle color="urgent" aria-label={`${unread} unread`}>{unread}</Badge>
                        : live.includes(s) ? <Badge size="xs" color="location" variant="dot">call</Badge> : null}>
                      {s}
                    </Tabs.Tab>
                  )
                })}
              </Tabs.List>
            </Tabs>
            {source && (
              <SourcePane key={source} operator={operator} source={source} summary={docs.get(source)?.summary as string | undefined} style={paneStyle(docs.get(source))}
                lines={state.panes[source] ?? []} live={live.includes(source)} busy={busy || start.isPending} setBusy={setBusy} dispatch={dispatch} ensure={ensure} />
            )}
            {Object.keys(state.panes).filter((s) => !srcs.includes(s)).map((s) => (
              <Text key={s} size="xs" c="dimmed" mt="xs">Delivered to {s}, which has no pane: {state.panes[s].length} line(s).</Text>
            ))}
          </Grid.Col>
          {info && (
          <Grid.Col span={{ base: 12, xl: 4 }}>
            <Stack gap="sm">
              <PlaygroundConversations operator={operator} />
              <StatusControls key={`${info.started_at}`} info={info} busy={busy} setBusy={setBusy} dispatch={dispatch} />
              <WorldControls info={info} />
              <BrainControls info={info} />
              <EventLog events={state.events} />
            </Stack>
          </Grid.Col>
          )}
        </Grid>
      )}
    </>
  )
}
