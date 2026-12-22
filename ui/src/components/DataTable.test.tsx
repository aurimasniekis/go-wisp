import { MantineProvider } from '@mantine/core'
import { act, render, screen, fireEvent } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { resetView } from '@/lib/viewPrefs'

interface Row { id: string; name: string }

describe('DataTable', () => {
  // The conversations list froze the tab: rows and the default sort were new arrays on every render, each recomputed
  // row model queued a page reset, the reset re-rendered the table, and so on without end.
  it('settles when its parent keeps passing new arrays', async () => {
    resetView('test.settle')
    let cells = 0
    const columns: ColumnDef<Row>[] = [{ header: 'Name', accessorKey: 'name', cell: (c) => { cells++; return c.getValue<string>() } }]
    const Table = ({ n }: { n: number }) => (
      <MantineProvider>
        <DataTable view="test.settle" data={[{ id: 'a', name: `row ${n}` }]} columns={columns} empty="none" getRowId={(r) => r.id} />
      </MantineProvider>
    )
    const { rerender } = render(<Table n={0} />)
    for (let n = 1; n <= 5; n++) {
      await act(async () => {
        rerender(<Table n={n} />)
        await new Promise((r) => setTimeout(r, 0))
      })
    }
    await act(async () => { await new Promise((r) => setTimeout(r, 50)) })
    expect(screen.getByText('row 5')).toBeInTheDocument()
    const settled = cells
    await act(async () => { await new Promise((r) => setTimeout(r, 50)) })
    expect(cells).toBe(settled)
    expect(cells).toBeLessThan(30)
  })

  it('sorts by the type of a column’s values and filters every column', () => {
    resetView('test.sort')
    type Item = { id: string; name: string; size: number }
    const columns: ColumnDef<Item>[] = [{ header: 'Name', accessorKey: 'name' }, { header: 'Size', accessorKey: 'size' }]
    const data = [{ id: 'a', name: 'file10', size: 3 }, { id: 'b', name: 'file2', size: 11 }, { id: 'c', name: 'other', size: 2 }]
    render(
      <MantineProvider>
        <DataTable view="test.sort" data={data} columns={columns} empty="none" filterLabel="Filter items" getRowId={(r) => r.id} />
      </MantineProvider>,
    )
    const names = () => screen.getAllByRole('row').slice(1).map((r) => r.firstElementChild?.textContent)
    // Text sorts ascending first, with its numbers compared as numbers.
    fireEvent.click(screen.getByRole('button', { name: 'Name' }))
    expect(names()).toEqual(['file2', 'file10', 'other'])
    expect(screen.getByRole('columnheader', { name: 'Name' })).toHaveAttribute('aria-sort', 'ascending')
    // Numbers sort descending first.
    fireEvent.click(screen.getByRole('button', { name: 'Size' }))
    expect(names()).toEqual(['file2', 'file10', 'other'])
    fireEvent.click(screen.getByRole('button', { name: 'Size' }))
    expect(names()).toEqual(['other', 'file10', 'file2'])
    fireEvent.change(screen.getByRole('textbox', { name: 'Filter items' }), { target: { value: '11' } })
    expect(names()).toEqual(['file2'])
  })
})
