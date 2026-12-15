import { MantineProvider } from '@mantine/core'
import { act, render, screen } from '@testing-library/react'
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
})
