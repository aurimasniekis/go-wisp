import { fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const system = (secrets: boolean) => ({ version: 'dev', schema_version: 1, secrets, actor: 'dev', kinds: [] })

describe('secrets', () => {
  it('says why secrets are off', async () => {
    mockApi({ 'GET /system': system(false), 'GET /secrets': { items: [] }, 'GET /feedback': { items: [] } })
    renderAt('/secrets')
    expect(await screen.findByText('Secrets are off')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'New secret' })).toBeDisabled()
  })

  it('rotates a value without ever showing the stored one', async () => {
    const calls = mockApi({
      'GET /system': system(true),
      'GET /secrets': { items: [{ name: 'EXAMPLE_TOKEN', description: 'example', version: 2, revision: 5, rotated_at: '', created_at: '', updated_at: '' }] },
      'GET /feedback': { items: [] },
      'PUT /secrets/EXAMPLE_TOKEN': { name: 'EXAMPLE_TOKEN', description: 'example', version: 3, revision: 6, rotated_at: '', created_at: '', updated_at: '' },
    })
    renderAt('/secrets')
    fireEvent.click(await screen.findByRole('button', { name: 'Edit or rotate EXAMPLE_TOKEN' }))
    const value = await screen.findByLabelText('New value')
    expect(value).toHaveValue('')
    fireEvent.change(value, { target: { value: 'new-value' } })
    fireEvent.click(screen.getByRole('button', { name: 'Rotate and save' }))
    await vi.waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    const put = calls.find((c) => c.method === 'PUT')!
    expect(put.headers.get('If-Match')).toBe('"5"')
    expect(put.body).toEqual({ description: 'example', value: 'new-value' })
  })
})
