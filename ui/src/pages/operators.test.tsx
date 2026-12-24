import { fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

describe('a new operator', () => {
  it('under an id that has old data is warned about before it is created', async () => {
    mockApi({
      'GET /config/operator': { items: [] },
      'GET /feedback': { items: [] },
      'GET /config/operator/kim/old-data': { items: ['account links', 'memory'] },
      'GET /config/operator/ki/old-data': { items: [] },
      'GET /config/operator/k/old-data': { items: [] },
    })
    renderAt('/operators')
    fireEvent.click(await screen.findByRole('button', { name: 'New operator' }))
    const id = await screen.findByLabelText(/^Id/)
    fireEvent.change(id, { target: { value: 'kim' } })
    expect(await screen.findByText(/kept under it: account links, memory/)).toBeInTheDocument()
    fireEvent.change(id, { target: { value: 'k' } })
    expect(screen.queryByText('This id already has data')).toBeNull()
  })

  it('says so when the check for old data fails', async () => {
    mockApi({
      'GET /config/operator': { items: [] },
      'GET /feedback': { items: [] },
      'GET /config/operator/kim/old-data': () => Response.json({ status: 500, title: 'Internal Server Error' }, { status: 500, headers: { 'Content-Type': 'application/problem+json' } }),
    })
    renderAt('/operators')
    fireEvent.click(await screen.findByRole('button', { name: 'New operator' }))
    const id = await screen.findByLabelText(/^Id/)
    fireEvent.change(id, { target: { value: 'kim' } })
    expect(await screen.findByText("Couldn't check whether this id already has data.")).toBeInTheDocument()
    expect(screen.queryByText('This id already has data')).toBeNull()
  })
})
