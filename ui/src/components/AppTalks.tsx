import { Select, Stack, Text, Title } from '@mantine/core'
import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { useResources } from '@/api/queries'
import { fmtCost, fmtDateTime } from '@/lib/format'
import { DataTable, type ColumnDef } from './DataTable'
import { ErrorAlert } from './ErrorAlert'

type Talk = Schemas['AppTalk']

const went = (t: Talk) => (!t.sorted ? 'Waiting' : t.keep ? 'Own topic' : 'Small things')

const columns: ColumnDef<Talk>[] = [
  { header: 'Ended', accessorKey: 'ended_at', size: 170, cell: (c) => <Text size="xs">{fmtDateTime(c.row.original.ended_at)}</Text> },
  { header: 'Title', id: 'title', accessorFn: (t) => t.title ?? '' },
  { header: 'Went to', id: 'went', size: 120, accessorFn: went },
  { header: 'Why', id: 'why', accessorFn: (t) => t.why ?? '', cell: (c) => <Text size="sm">{c.getValue<string>()}</Text> },
  { header: 'Model', id: 'model', size: 100, accessorFn: (t) => t.model ?? '' },
  { header: 'Cost', accessorKey: 'cost_usd', size: 80, cell: (c) => fmtCost(c.row.original.cost_usd) },
  { header: 'Tries', accessorKey: 'tries', size: 60 },
]

/** How the iOS app's talks of one operator became topics, and why. */
export function AppTalks() {
  const operators = useResources('operator')
  const [chosen, setChosen] = useState<string | null>(null)
  const operator = chosen ?? operators.data?.[0]?.id ?? null
  const q = useQuery({
    queryKey: ['app-talks', operator],
    enabled: !!operator,
    queryFn: async ({ signal }) => unwrap(await api.GET('/app/{operator}/talks', { params: { path: { operator: operator! } }, signal })),
  })
  if (!operator) return null
  return (
    <Stack mt="xl" gap="sm">
      <Title order={2} size="h4">Talks of the iOS app</Title>
      <Text size="sm" c="dimmed">Whether each ended talk got a topic of its own or went to the small things, why, and what asking the model cost.</Text>
      <Select label="Talks of" w={180} data={(operators.data ?? []).map((o) => o.id)} value={operator} allowDeselect={false} onChange={setChosen} />
      <ErrorAlert error={q.error} />
      <DataTable view="app.talks" data={q.data?.talks ?? []} columns={columns} caption="Talks of the iOS app" getRowId={(t) => String(t.id)}
        filterLabel="Filter talks" empty={q.isPending ? 'Loading…' : 'No talk has ended yet.'} />
    </Stack>
  )
}
