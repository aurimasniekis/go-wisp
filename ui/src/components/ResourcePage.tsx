import { Badge, Button, Drawer, Group, Text, Tooltip } from '@mantine/core'
import { IconPlus } from '@tabler/icons-react'
import { useState, type ReactNode } from 'react'
import type { Resource } from '@/api/client'
import { useResources } from '@/api/queries'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { formOf } from '@/lib/forms'
import { KINDS } from '@/lib/kinds'
import { DataTable, type ColumnDef } from './DataTable'
import { DocEditor } from './DocEditor'
import { McpCheckPanel, McpState, useMcpHealth } from './mcp/McpStatus'
import { OldOperatorData } from './OldOperatorData'
import { ErrorAlert } from './ErrorAlert'
import { PageHeader } from './PageHeader'

type Open = { mode: 'new' } | { mode: 'edit'; id: string } | null

/** One configuration kind (lib/kinds.ts): its resources in order, and a JSON editor to create, change or delete one. */
export function ResourcePage({ kind, children }: { kind: string; children?: ReactNode }) {
  const info = KINDS[kind]
  const q = useResources(kind)
  const [open, setOpen] = useState<Open>(null)
  const items = q.data ?? []
  const current = open?.mode === 'edit' ? items.find((r) => r.id === open.id) : undefined
  const mcp = kind === 'mcp_server'

  const columns: ColumnDef<Resource>[] = [
    { header: '#', accessorKey: 'position', size: 50 },
    { header: 'Id', accessorKey: 'id', cell: (c) => <Text className="mono" size="sm">{c.getValue<string>()}</Text> },
    {
      header: 'Summary', id: 'summary', accessorFn: (r) => info.summary((r.doc ?? {}) as Record<string, unknown>),
      cell: (c) => <Text size="sm" lineClamp={2}>{c.getValue<string>()}</Text>,
    },
    ...(mcp ? [{ header: 'Health', id: 'health', size: 110, enableSorting: false, cell: (c) => <McpHealthCell name={c.row.original.id} /> } satisfies ColumnDef<Resource>] : []),
    { header: 'Rev', accessorKey: 'revision', size: 60, cell: (c) => <Badge variant="default">{c.getValue<number>()}</Badge> },
    {
      header: 'Changed', accessorKey: 'updated_at', size: 170,
      cell: (c) => (
        <Tooltip label={fmtDateTime(c.row.original.updated_at)}>
          <Text size="xs" c="dimmed">{fmtAgo(c.row.original.updated_at)}{c.row.original.updated_by ? ` by ${c.row.original.updated_by}` : ''}</Text>
        </Tooltip>
      ),
    },
  ]

  return (
    <>
      <PageHeader title={info.title} description={info.description} hub="configuration"
        actions={info.template && <Button leftSection={<IconPlus size={14} />} onClick={() => setOpen({ mode: 'new' })}>New {info.noun}</Button>} />
      <ErrorAlert error={q.error} />
      <DataTable view={`config.${kind}`} data={items} columns={columns} caption={info.title} getRowId={(r) => r.id}
        defaultSort={[{ id: 'position', desc: false }]} filterLabel={`Filter ${info.title.toLowerCase()}`}
        empty={q.isPending ? 'Loading…' : `No ${info.title.toLowerCase()} yet.`}
        onRowClick={(r) => setOpen({ mode: 'edit', id: r.id })} rowLabel={(r) => `Edit ${info.noun} ${r.id}`} />
      {children}
      <Drawer opened={open !== null} onClose={() => setOpen(null)} position="right" size="xl"
        title={open?.mode === 'edit' ? <Group gap="xs">Edit {info.noun} <Text span className="mono" fw={600}>{open.id}</Text></Group> : `New ${info.noun}`}>
        {open?.mode === 'new' && (
          <DocEditor kind={kind} form={formOf(kind)} noun={info.noun} template={info.template}
            idNote={kind === 'operator' ? (id) => <OldOperatorData id={id} /> : undefined} onSaved={(r) => setOpen({ mode: 'edit', id: r.id })} />
        )}
        {open?.mode === 'edit' && current && mcp && <McpCheckPanel name={current.id} />}
        {open?.mode === 'edit' && current && (
          <DocEditor key={current.id} kind={kind} form={formOf(kind)} noun={info.noun} base={current} latest={current} allowDelete onDeleted={() => setOpen(null)} />
        )}
        {open?.mode === 'edit' && !current && !q.isFetching && <Text size="sm" c="dimmed">This {info.noun} no longer exists.</Text>}
      </Drawer>
    </>
  )
}

function McpHealthCell({ name }: { name: string }) {
  const q = useMcpHealth()
  return <McpState r={q.data?.find((r) => r.name === name)} />
}
