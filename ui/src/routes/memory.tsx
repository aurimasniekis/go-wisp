import { Alert, Badge, Button, Group, Select, Skeleton, Tabs, Text, Tooltip } from '@mantine/core'
import { IconMoonStars } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import { api, unwrap, type Schemas } from '@/api/client'
import { useResources } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ErrorAlert } from '@/components/ErrorAlert'
import { DreamsTab } from '@/components/memory/Dreams'
import { HistoryTab } from '@/components/memory/History'
import { NotesTab } from '@/components/memory/Notes'
import { memoryKey } from '@/components/memory/keys'
import { PageHeader } from '@/components/PageHeader'
import { fmtAgo } from '@/lib/format'

const TABS = ['notes', 'history', 'dreams'] as const
type Tab = (typeof TABS)[number]

interface Search {
  operator?: string
  tab?: Tab
  note?: string
  dream?: string
}

const str = (v: unknown) => (typeof v === 'string' && v !== '' ? v : undefined)

export const Route = createFileRoute('/memory')({
  validateSearch: (s: Record<string, unknown>): Search => ({
    operator: str(s.operator),
    tab: TABS.includes(s.tab as Tab) ? (s.tab as Tab) : undefined,
    note: str(s.note),
    dream: str(s.dream),
  }),
  component: Memory,
})

function Memory() {
  const search = Route.useSearch()
  const navigate = useNavigate({ from: '/memory' })
  const qc = useQueryClient()
  const operators = useResources('operator')
  const operator = search.operator ?? operators.data?.[0]?.id ?? null
  const tab = search.tab ?? 'notes'
  const view = useQuery<Schemas['MemoryView']>({
    queryKey: memoryKey(operator ?? ''),
    enabled: !!operator,
    // While a dream runs, look again until it is done.
    refetchInterval: (q) => (q.state.data?.dreaming ? 2_000 : false),
    queryFn: async ({ signal }) => unwrap(await api.GET('/memory/{operator}', { params: { path: { operator: operator! } }, signal })),
  })
  const dream = useMutation({
    mutationFn: async (op: string) => unwrap(await api.POST('/memory/{operator}/dream', { params: { path: { operator: op } } })),
    onSettled: (_data, _error, op) => qc.invalidateQueries({ queryKey: memoryKey(op) }),
  })
  const dreaming = dream.variables === operator ? dream : null
  const set = (s: Partial<Search>) => void navigate({ search: (prev) => ({ ...prev, ...s }), replace: true })
  const v = view.data

  return (
    <>
      <PageHeader title="Memory"
        description="What the assistant remembers about an operator: notes it learns from conversations while they're quiet and every night, which the Front and the brain read. Edit, undo, and review what each dream changed."
        actions={operator && v && (
          <Group gap="xs">
            {v.dreaming
              ? <Badge color="indigo" variant="light" leftSection={<IconMoonStars size={12} />}>Dreaming…</Badge>
              : v.last_dream && <Text size="xs" c="dimmed">Last dream {fmtAgo(v.last_dream)}</Text>}
            <Tooltip disabled={!v.open && v.enabled} label={v.open ? 'A dream is waiting for review' : 'Memory is off in the settings'}>
              <Button size="xs" variant="default" leftSection={<IconMoonStars size={14} />} loading={dreaming?.isPending}
                disabled={v.dreaming || !!v.open || !v.enabled} onClick={() => dream.mutate(operator)}>Dream now</Button>
            </Tooltip>
          </Group>
        )} />
      <Group mb="md" align="flex-end">
        <Select label="Operator" w={180} data={(operators.data ?? []).map((o) => o.id)} value={operator} allowDeselect={false}
          onChange={(o) => set({ operator: o ?? undefined, note: undefined, dream: undefined })} />
      </Group>
      <ErrorAlert error={operators.error ?? view.error ?? dreaming?.error} />
      {operators.data && !operator && <Text c="dimmed" size="sm" ta="center" py="xl">There are no operators.</Text>}
      {operator && !v && !view.error && <Skeleton h={240} />}
      {operator && v && (
        <>
          {!v.enabled && (
            <Alert color="gray" mb="md" title="Memory is off">
              The assistant neither reads these notes nor learns new ones. Turn it on in{' '}
              <AnchorLink to="/settings" search={{ doc: 'memory' }}>Settings → Memory</AnchorLink>.
            </Alert>
          )}
          {v.open && tab !== 'dreams' && (
            <Alert color="yellow" mb="md" title="A dream waits for review">
              Some of its changes were refused, so nothing of it was merged and no other dream runs until it's decided.{' '}
              <AnchorLink to="/memory" search={{ operator, tab: 'dreams', dream: v.open }}>Review it</AnchorLink>
            </Alert>
          )}
          <Tabs value={tab} onChange={(t) => set({ tab: t === 'notes' ? undefined : (t as Tab) })} keepMounted={false}>
            <Tabs.List mb="md">
              <Tabs.Tab value="notes" rightSection={<Badge size="xs" variant="light" color="gray">{v.notes.length}</Badge>}>Notes</Tabs.Tab>
              <Tabs.Tab value="history">History</Tabs.Tab>
              <Tabs.Tab value="dreams" rightSection={v.open ? <Badge size="xs" color="yellow">1</Badge> : undefined}>Dreams</Tabs.Tab>
            </Tabs.List>
            <Tabs.Panel value="notes">
              <NotesTab key={operator} operator={operator} view={v} note={search.note} onNote={(note) => set({ note })} />
            </Tabs.Panel>
            <Tabs.Panel value="history">
              <HistoryTab operator={operator} />
            </Tabs.Panel>
            <Tabs.Panel value="dreams">
              <DreamsTab operator={operator} dream={search.dream} onDream={(d) => set({ dream: d })} />
            </Tabs.Panel>
          </Tabs>
        </>
      )}
    </>
  )
}
