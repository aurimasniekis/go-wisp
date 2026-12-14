import { Badge, Group, Text } from '@mantine/core'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import type { Prompt } from '@/api/client'
import { usePrompts } from '@/api/queries'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { fmtAgo } from '@/lib/format'

export const Route = createFileRoute('/prompts/')({ component: Prompts })

const columns: ColumnDef<Prompt>[] = [
  { header: 'Prompt', accessorKey: 'name', cell: (c) => <Group gap="xs"><Text size="sm" fw={600}>{c.getValue<string>()}</Text><Text size="xs" c="dimmed" className="mono">{c.row.original.id}</Text></Group> },
  { header: 'Description', accessorKey: 'description', cell: (c) => <Text size="sm" lineClamp={2}>{c.getValue<string>()}</Text> },
  {
    header: 'Published', id: 'latest', accessorFn: (p) => p.latest?.number ?? 0, size: 170,
    cell: (c) => {
      const l = c.row.original.latest
      return l ? <Group gap={6}><Badge>v{l.number}</Badge><Text size="xs" c="dimmed">{fmtAgo(l.published_at ?? l.created_at)}</Text></Group> : <Text size="xs" c="dimmed">never</Text>
    },
  },
  {
    header: 'Draft', id: 'draft', accessorFn: (p) => (p.draft ? 1 : 0), size: 150,
    cell: (c) => {
      const d = c.row.original.draft
      return d ? <Group gap={6}><Badge color="time">draft</Badge><Text size="xs" c="dimmed">{fmtAgo(d.created_at)}</Text></Group> : <Text size="xs" c="dimmed">—</Text>
    },
  },
]

function Prompts() {
  const q = usePrompts()
  const navigate = useNavigate()
  return (
    <>
      <PageHeader title="Prompts" description="The Front's and the brain's instructions: a draft, published versions, diffs and roll back." hub="configuration" />
      <ErrorAlert error={q.error} />
      <DataTable view="prompts" data={q.data ?? []} columns={columns} caption="Prompts" getRowId={(p) => p.id}
        empty={q.isPending ? 'Loading…' : 'No prompts.'} rowLabel={(p) => `Open prompt ${p.name}`}
        onRowClick={(p) => void navigate({ to: '/prompts/$promptId', params: { promptId: p.id } })} />
    </>
  )
}
