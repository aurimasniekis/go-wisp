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

  it('takes a value from a file, line breaks and all', async () => {
    const calls = mockApi({
      'GET /system': system(true),
      'GET /secrets': { items: [] },
      'GET /feedback': { items: [] },
      'PUT /secrets/PULSE_CREDS': { name: 'PULSE_CREDS', description: '', version: 1, revision: 1, rotated_at: '', created_at: '', updated_at: '' },
    })
    renderAt('/secrets')
    fireEvent.click(await screen.findByRole('button', { name: 'New secret' }))
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: 'PULSE_CREDS' } })
    const creds = '-----BEGIN NATS USER JWT-----\neyJ0eXAi\n------END NATS USER JWT------\n'
    const input = document.querySelector('input[type=file]') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File([creds], 'wisp.creds')] } })
    expect(await screen.findByText(/From wisp.creds: \d+ characters, 4 lines/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Create' }))
    await vi.waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect((calls.find((c) => c.method === 'PUT')!.body as { value: string }).value).toBe(creds)
  })

  it('keeps the line breaks of pasted text', async () => {
    const calls = mockApi({
      'GET /secrets': { items: [] },
      'GET /feedback': { items: [] },
      'PUT /secrets/PULSE_CREDS': { name: 'PULSE_CREDS', description: '', version: 1, revision: 1, rotated_at: '', created_at: '', updated_at: '' },
    })
    renderAt('/secrets')
    fireEvent.click(await screen.findByRole('button', { name: 'New secret' }))
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: 'PULSE_CREDS' } })
    const creds = '-----BEGIN NATS USER JWT-----\neyJ0eXAi\n------END NATS USER JWT------\n'
    fireEvent.paste(screen.getByLabelText(/^Value/), { clipboardData: { getData: () => creds } })
    expect(await screen.findByText(/From the clipboard: \d+ characters, 4 lines/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Create' }))
    await vi.waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect((calls.find((c) => c.method === 'PUT')!.body as { value: string }).value).toBe(creds)
  })
})
