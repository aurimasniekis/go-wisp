import { Card, Group, Table, Text, TextInput, UnstyledButton } from '@mantine/core'
import { IconArrowDown, IconArrowUp, IconArrowsSort, IconSearch } from '@tabler/icons-react'
import {
  columnFilteringFeature, columnSizingFeature, createFilteredRowModel, createSortedRowModel, filterFn_includesString,
  flexRender, globalFilteringFeature, rowSortingFeature, sortFn_alphanumeric, sortFn_basic, sortFn_datetime, sortFn_text,
  tableFeatures, useTable,
  type ColumnDef as TableColumnDef, type Row, type RowData, type SortingState,
} from '@tanstack/react-table'
import { useMemo, type ReactNode } from 'react'
import { useView } from '@/lib/viewPrefs'

// What the table uses, kept outside the component: TanStack Table needs one stable set. The sort functions are those a
// column's automatic sort picks from, by the type of its values.
const features = tableFeatures({
  rowSortingFeature,
  columnFilteringFeature,
  globalFilteringFeature,
  columnSizingFeature,
  sortedRowModel: createSortedRowModel(),
  filteredRowModel: createFilteredRowModel(),
  sortFns: { alphanumeric: sortFn_alphanumeric, basic: sortFn_basic, datetime: sortFn_datetime, text: sortFn_text },
  filterFns: { includesString: filterFn_includesString },
})

export type ColumnDef<T extends RowData, V = unknown> = TableColumnDef<typeof features, T, V>

const NO_SORT: SortingState = []

/**
 * A sortable, filterable table (SM-UI-001: TanStack Table on Mantine). Column headers sort on click or Enter and
 * announce their order (aria-sort); the filter matches every column's text. The sort order and filter text are view
 * preferences kept per `view` (lib/viewPrefs, TanStack Store).
 */
export function DataTable<T extends RowData>({ view, data, columns, empty, filterLabel, onRowClick, rowLabel, getRowId, defaultSort = NO_SORT, toolbar, caption }: {
  view: string
  data: T[]
  // column value types vary per column
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  columns: ColumnDef<T, any>[]
  empty: ReactNode
  /** Shows a filter box with this label. */
  filterLabel?: string
  onRowClick?: (row: T) => void
  rowLabel?: (row: T) => string
  getRowId?: (row: T) => string
  defaultSort?: SortingState
  toolbar?: ReactNode
  caption?: string
}) {
  const [prefs, setPrefs] = useView(view, { sort: defaultSort, filter: '' })
  // The table recomputes its rows when the sort's identity changes: keep it while its contents are the same, since
  // callers pass defaults inline.
  const sortKey = JSON.stringify(prefs.sort)
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const sorting = useMemo(() => prefs.sort, [sortKey])
  // No pagination feature: with pages, a recomputed row model queues a page reset, and so another render, which looped
  // while the data or sort kept changing identity (it froze the tab).
  const table = useTable({
    features, data, columns, getRowId,
    state: { sorting, globalFilter: prefs.filter },
    onSortingChange: (u) => setPrefs({ sort: typeof u === 'function' ? u(sorting) : u }),
    onGlobalFilterChange: (u) => setPrefs({ filter: String(typeof u === 'function' ? u(prefs.filter) : u ?? '') }),
    globalFilterFn: 'includesString',
  })
  const rows = table.getRowModel().rows
  const open = (r: Row<typeof features, T>) => onRowClick?.(r.original)
  return (
    <>
      {(filterLabel || toolbar) && (
        <Group mb="xs" justify="space-between" gap="xs">
          {filterLabel ? (
            <TextInput size="xs" w={260} aria-label={filterLabel} placeholder={filterLabel} leftSection={<IconSearch size={14} />}
              value={prefs.filter} onChange={(e) => table.setGlobalFilter(e.currentTarget.value)} />
          ) : <span />}
          {toolbar}
        </Group>
      )}
      <Card p={0} style={{ overflowX: 'auto' }}>
        <Table highlightOnHover={!!onRowClick} aria-label={caption}>
          <Table.Thead>
            {table.getHeaderGroups().map((hg) => (
              <Table.Tr key={hg.id}>
                {hg.headers.map((h) => {
                  const sorted = h.column.getIsSorted()
                  const label = h.isPlaceholder ? null : flexRender(h.column.columnDef.header, h.getContext())
                  return (
                    <Table.Th key={h.id} w={h.column.columnDef.size && h.column.columnDef.size !== 150 ? h.column.columnDef.size : undefined}
                      aria-sort={sorted === 'asc' ? 'ascending' : sorted === 'desc' ? 'descending' : h.column.getCanSort() ? 'none' : undefined}>
                      {h.column.getCanSort() ? (
                        <UnstyledButton onClick={h.column.getToggleSortingHandler()} style={{ font: 'inherit', fontWeight: 600 }}>
                          <Group gap={4} wrap="nowrap">
                            {label}
                            {sorted === 'asc' ? <IconArrowUp size={12} aria-hidden /> : sorted === 'desc' ? <IconArrowDown size={12} aria-hidden />
                              : <IconArrowsSort size={12} aria-hidden opacity={0.4} />}
                          </Group>
                        </UnstyledButton>
                      ) : label}
                    </Table.Th>
                  )
                })}
              </Table.Tr>
            ))}
          </Table.Thead>
          <Table.Tbody>
            {rows.map((r) => (
              <Table.Tr key={r.id} style={onRowClick ? { cursor: 'pointer' } : undefined} tabIndex={onRowClick ? 0 : undefined}
                aria-label={rowLabel?.(r.original)} onClick={onRowClick ? () => open(r) : undefined}
                onKeyDown={onRowClick ? (e) => { if (e.key === 'Enter') open(r) } : undefined}>
                {r.getAllCells().map((c) => <Table.Td key={c.id}>{flexRender(c.column.columnDef.cell, c.getContext())}</Table.Td>)}
              </Table.Tr>
            ))}
            {rows.length === 0 && (
              <Table.Tr>
                <Table.Td colSpan={columns.length}><Text size="sm" c="dimmed" ta="center" p="md">{data.length ? 'Nothing matches the filter.' : empty}</Text></Table.Td>
              </Table.Tr>
            )}
          </Table.Tbody>
        </Table>
      </Card>
    </>
  )
}
