import { Alert, Badge, Button, Card, Grid, Group, Select, Skeleton, Stack, Switch, Tabs, Text, Tooltip } from '@mantine/core'
import { IconRefresh } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useEffect, useState } from 'react'
import { api, unwrap } from '@/api/client'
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
  const [busy, setBusy] = useState(false)
  const operator = picked ?? operators.data?.[0]?.id ?? null
  const info = runs.data?.find((r) => r.operator === operator)
  // The stream is the operator's: it outlives restarts (a configuration change rebuilds the run).
  const { state, dispatch, stream } = usePlaygroundRun(operator)

  // wisp serve keeps a playground running per operator; asking for the brain on or off restarts it with or without.
  const start = useMutation({
    mutationFn: async (brain: boolean) => unwrap(await api.POST('/playground/{operator}/start', { params: { path: { operator: operator! } }, body: { brain } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['playground'] }),
  })
  // Only when it is not running (it failed to start, or was stopped through the API).
  const ensure = async () => {
    if (!info) await start.mutateAsync(false)
  }
  const restart = useMutation({
    mutationFn: async () => unwrap(await api.POST('/playground/{operator}/restart', { params: { path: { operator: operator! } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['playground'] }),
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
  useEffect(() => setRead({}), [operator])

  return (
    <>
      <PageHeader title="Playground" description="Try an operator's assistant without the gateways: deliveries come back here, and its conversations are flagged playground." />
      <Card mb="md" p="sm">
        <Group justify="space-between" align="flex-end">
          <Group gap="sm" align="flex-end">
            <Select label="Operator" w={180} data={(operators.data ?? []).map((o) => o.id)} value={operator} allowDeselect={false}
              onChange={(v) => { setPicked(v); start.reset() }} />
            <Switch label="Brain" checked={!!info?.brain} disabled={start.isPending || restart.isPending}
              onChange={(e) => start.mutate(e.currentTarget.checked)}
              description={info?.brain ? `Runs tasks with the real MCP servers${info.mcp?.length ? ` (${info.mcp.join(', ')})` : ''}` : 'Shows tasks only'} />
          </Group>
          <Group gap="xs">
            {info ? <Badge color="location" variant="dot">ready since {fmtAgo(info.started_at)}</Badge> : <Badge color="gray">not running</Badge>}
            <Badge color={stream === 'live' ? 'location' : stream === 'ended' ? 'gray' : 'time'} variant="light">stream {stream}</Badge>
            <Tooltip label="Rebuild from the stored setup: the Front starts a new session">
              <Button variant="default" leftSection={<IconRefresh size={14} />} loading={restart.isPending || start.isPending} disabled={busy || !operator}
                onClick={() => (info ? restart.mutate() : start.mutate(false))}>Restart</Button>
            </Tooltip>
          </Group>
        </Group>
        <ProblemAlert error={start.error ?? restart.error} />
        <ErrorAlert error={runs.error ?? operators.error} />
      </Card>

      {runs.isPending && <Skeleton h={300} />}
      {runs.data && !operator && <Text c="dimmed" size="sm" ta="center" py="xl">There are no operators.</Text>}
      {runs.data && operator && (
        <Grid gutter="md">
          <Grid.Col span={{ base: 12, xl: info ? 8 : 12 }}>
            {state.ended && <Alert color="gray" mb="sm">This run has stopped.</Alert>}
            <Tabs value={source} onChange={setChosen} mb="sm" keepMounted={false}>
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
