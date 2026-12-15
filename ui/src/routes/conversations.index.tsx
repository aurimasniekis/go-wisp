import { Button, Center, Chip, Group, Select, Text, Tooltip } from '@mantine/core'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import { useMemo } from 'react'
import type { Conversation } from '@/api/client'
import { useConversations, useResources, type ConversationFilters } from '@/api/queries'
import { ConversationBadges } from '@/components/conversation/ConversationBadges'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { fmtAgo, fmtCost, fmtDateTime } from '@/lib/format'

const ORIGINS = ['operator', 'call', 'brain', 'event', 'api'] as const

/** The filters live in the URL, so a filtered list can be linked to (the overview does). */
export const Route = createFileRoute('/conversations/')({
  validateSearch: (s: Record<string, unknown>): ConversationFilters => {
    const text = (v: unknown) => (typeof v === 'string' && v ? v : undefined)
    const flag = (v: unknown) => (v === true || v === 'true' ? true : undefined)
    return {
      operator: text(s.operator),
      source: text(s.source),
      origin: ORIGINS.includes(s.origin as (typeof ORIGINS)[number]) ? (s.origin as ConversationFilters['origin']) : undefined,
      state: s.state === 'open' || s.state === 'ended' ? s.state : undefined,
      problems: flag(s.problems),
      feedback: flag(s.feedback),
      playground: s.playground === 'true' || s.playground === 'false' ? s.playground : undefined,
    }
  },
  component: Conversations,
})

const columns: ColumnDef<Conversation>[] = [
  {
    header: 'Started', accessorKey: 'started_at', size: 150,
    cell: (c) => <Tooltip label={fmtDateTime(c.getValue<string>())}><Text size="sm">{fmtAgo(c.getValue<string>())}</Text></Tooltip>,
  },
  { header: 'State', id: 'state', accessorFn: (c) => (c.ended_at ? 'ended' : 'open'), size: 170, cell: (c) => <ConversationBadges c={c.row.original} /> },
  { header: 'Origin', accessorKey: 'origin', size: 90 },
  { header: 'Source', accessorKey: 'source', size: 130, cell: (c) => <Text size="sm" className="mono">{c.getValue<string>() || '—'}</Text> },
  { header: 'Operator', accessorKey: 'operator', size: 90 },
  { header: 'First', id: 'first', accessorFn: (c) => c.summary.first ?? '', cell: (c) => <Text size="sm" lineClamp={1}>{c.getValue<string>() || '—'}</Text> },
  { header: 'Turns', id: 'turns', accessorFn: (c) => c.summary.turns, size: 70 },
  { header: 'Brain', id: 'sessions', accessorFn: (c) => c.summary.sessions, size: 70 },
  { header: 'Cost', id: 'cost', accessorFn: (c) => c.summary.cost_usd, size: 80, cell: (c) => fmtCost(c.getValue<number>()) },
  {
    header: 'Last', accessorKey: 'last_at', size: 120,
    cell: (c) => <Tooltip label={fmtDateTime(c.getValue<string>())}><Text size="xs" c="dimmed">{fmtAgo(c.getValue<string>())}</Text></Tooltip>,
  },
]

function Conversations() {
  const filters = Route.useSearch()
  const navigate = useNavigate({ from: Route.fullPath })
  const set = (patch: Partial<ConversationFilters>) => void navigate({ search: (s) => ({ ...s, ...patch }) })
  const q = useConversations(filters)
  const operators = useResources('operator').data ?? []
  const sources = useResources('source').data ?? []
  const rows = useMemo(() => q.data?.pages.flatMap((p) => p.items) ?? [], [q.data])
  const any = Object.values(filters).some((v) => v !== undefined)

  return (
    <>
      <PageHeader title="Conversations" description="Every interaction, from a message or a brain wake, newest first." />
      <Group gap="xs" mb="sm" align="flex-end">
        <Select label="Operator" w={150} clearable placeholder="Any" data={operators.map((o) => o.id)} value={filters.operator ?? null} onChange={(v) => set({ operator: v ?? undefined })} />
        <Select label="Source" w={170} clearable placeholder="Any" data={sources.map((o) => o.id)} value={filters.source ?? null} onChange={(v) => set({ source: v ?? undefined })} />
        <Select label="Origin" w={120} clearable placeholder="Any" data={[...ORIGINS]} value={filters.origin ?? null} onChange={(v) => set({ origin: (v ?? undefined) as ConversationFilters['origin'] })} />
        <Select label="State" w={110} clearable placeholder="Any" data={['open', 'ended']} value={filters.state ?? null} onChange={(v) => set({ state: (v ?? undefined) as ConversationFilters['state'] })} />
        <Select label="Kind" w={130} clearable placeholder="Any" data={[{ value: 'false', label: 'Real' }, { value: 'true', label: 'Playground' }]} value={filters.playground ?? null}
          onChange={(v) => set({ playground: (v ?? undefined) as ConversationFilters['playground'] })} />
        <Chip size="xs" checked={!!filters.problems} onChange={(v) => set({ problems: v || undefined })}>With problems</Chip>
        <Chip size="xs" checked={!!filters.feedback} onChange={(v) => set({ feedback: v || undefined })}>With open feedback</Chip>
        {any && <Button size="xs" variant="subtle" onClick={() => void navigate({ search: {} })}>Clear</Button>}
      </Group>
      <ErrorAlert error={q.error} />
      <DataTable view="conversations" data={rows} columns={columns} caption="Conversations" getRowId={(c) => c.id}
        empty={q.isPending ? 'Loading…' : any ? 'No conversation matches these filters.' : 'No conversations yet.'}
        rowLabel={(c) => `Open conversation ${c.id}`}
        onRowClick={(c) => void navigate({ to: '/conversations/$conversationId', params: { conversationId: c.id }, search: {} })} />
      {q.hasNextPage && (
        <Center mt="md"><Button variant="default" loading={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>Load older</Button></Center>
      )}
    </>
  )
}
