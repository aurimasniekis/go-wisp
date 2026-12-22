import { fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { atFirstSight, mockApi, renderAt } from '@/test/render'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

/** Holds back the read of a picked file until the test finishes or fails it. */
function holdRead() {
  let finish!: (text: string) => void
  let fail!: (err: Error) => void
  vi.spyOn(File.prototype, 'text').mockReturnValue(new Promise<string>((resolve, reject) => { finish = resolve; fail = reject }))
  return { finish, fail }
}

const pick = (content: string) =>
  fireEvent.change(document.querySelector('input[type=file]') as HTMLInputElement, { target: { files: [new File([content], 'wisp.creds')] } })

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
    const read = holdRead()
    pick(creds)
    expect(await screen.findByText('Reading wisp.creds…')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled()
    const created = atFirstSight(() => {
      if (!screen.queryByText(/From wisp.creds: \d+ characters, 4 lines/)) return false
      fireEvent.click(screen.getByRole('button', { name: 'Create' }))
      return true
    })
    read.finish(creds)
    await created
    await vi.waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect((calls.find((c) => c.method === 'PUT')!.body as { value: string }).value).toBe(creds)
  })

  it('does not save while a file is read, and says when the read fails', async () => {
    const calls = mockApi({
      'GET /system': system(true),
      'GET /secrets': { items: [{ name: 'EXAMPLE_TOKEN', description: 'example', version: 2, revision: 5, rotated_at: '', created_at: '', updated_at: '' }] },
      'GET /feedback': { items: [] },
    })
    renderAt('/secrets')
    fireEvent.click(await screen.findByRole('button', { name: 'Edit or rotate EXAMPLE_TOKEN' }))
    await screen.findByLabelText('New value')
    const read = holdRead()
    pick('new-value')
    // Saving now would keep the old value and close the dialog as if the file had been taken.
    const save = await screen.findByRole('button', { name: 'Save' })
    expect(await screen.findByText('Reading wisp.creds…')).toBeInTheDocument()
    expect(save).toBeDisabled()
    fireEvent.submit(save.closest('form')!)
    read.fail(new Error('permission denied'))
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not read wisp.creds: permission denied')
    expect(screen.getByLabelText('New value')).toHaveValue('')
    expect(calls.some((c) => c.method === 'PUT')).toBe(false)
  })

  it('refuses an empty file, which would keep the old value', async () => {
    const calls = mockApi({
      'GET /system': system(true),
      'GET /secrets': { items: [{ name: 'EXAMPLE_TOKEN', description: 'example', version: 2, revision: 5, rotated_at: '', created_at: '', updated_at: '' }] },
      'GET /feedback': { items: [] },
    })
    renderAt('/secrets')
    fireEvent.click(await screen.findByRole('button', { name: 'Edit or rotate EXAMPLE_TOKEN' }))
    await screen.findByLabelText('New value')
    pick('')
    expect(await screen.findByRole('alert')).toHaveTextContent('wisp.creds is empty')
    expect(screen.queryByText(/From wisp.creds/)).toBeNull()
    expect(screen.getByLabelText('New value')).toHaveValue('')
    expect(calls.some((c) => c.method === 'PUT')).toBe(false)
  })

  // The mutation's variables hold the value: the cache must not keep it once the dialog is gone.
  async function rotate(...answers: Response[]) {
    mockApi({
      'GET /system': system(true),
      'GET /secrets': { items: [{ name: 'EXAMPLE_TOKEN', description: 'example', version: 2, revision: 5, rotated_at: '', created_at: '', updated_at: '' }] },
      'GET /feedback': { items: [] },
      'PUT /secrets/EXAMPLE_TOKEN': () => answers.shift(),
    })
    const cache = renderAt('/secrets').options.context.queryClient.getMutationCache()
    fireEvent.click(await screen.findByRole('button', { name: 'Edit or rotate EXAMPLE_TOKEN' }))
    fireEvent.change(await screen.findByLabelText('New value'), { target: { value: 'dummy-value' } })
    const save = () => fireEvent.click(screen.getByRole('button', { name: 'Rotate and save' }))
    save()
    const held = () => JSON.stringify(cache.getAll().map((m) => m.state.variables))
    const gone = () => vi.waitFor(() => expect(cache.getAll()).toHaveLength(0), { timeout: 3_000 })
    return { save, held, gone }
  }
  const refused = () => Response.json({ status: 500, title: 'Internal Server Error', detail: 'no' }, { status: 500 })
  const saved = () => Response.json({ name: 'EXAMPLE_TOKEN', description: 'example', version: 3, revision: 6, rotated_at: '', created_at: '', updated_at: '' })
  const closed = () => vi.waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  it('drops the value from the mutation cache once saved, a failed attempt included', async () => {
    const { save, held, gone } = await rotate(refused(), saved())
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(held()).toContain('dummy-value')
    save()
    await closed()
    await gone()
  })

  it('drops the value from the mutation cache when a failed attempt is given up', async () => {
    const { held, gone } = await rotate(refused())
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(held()).toContain('dummy-value')
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await closed()
    await gone()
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
