import { fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

describe('telegram page', () => {
  it('walks the login: phone, then the code', async () => {
    let state = 'phone'
    const calls = mockApi({
      'GET /telegram': () => ({ enabled: true, state, calls: true, tdlib: '/data/lib/libtdjson.dylib' }),
      'POST /telegram/login': () => { state = 'code'; return { enabled: true, state, calls: true } },
    })
    renderAt('/telegram')
    const phone = await screen.findByLabelText('Phone number')
    fireEvent.change(phone, { target: { value: '+37060000000' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send the code' }))
    expect(await screen.findByLabelText('Code Telegram sent')).toBeInTheDocument()
    await waitFor(() => expect(calls.find((c) => c.path === '/telegram/login')?.body).toEqual({ phone: '+37060000000' }))
  })

  it('shows the account, the operators found and what was not found', async () => {
    mockApi({
      'GET /telegram': {
        enabled: true, state: 'ready', calls: false, me: { id: 42, name: 'Wisp', username: 'wisp_account' },
        operators: ['me'], problems: ['telegram: allow @nobody: no such user'],
      },
    })
    renderAt('/telegram')
    expect(await screen.findByText((_, el) => el?.tagName === 'P' && el.textContent === 'Logged in as Wisp (@wisp_account)')).toBeInTheDocument()
    expect(screen.getByText('me')).toBeInTheDocument()
    expect(screen.getByText('calls off')).toBeInTheDocument()
    expect(screen.getByText('telegram: allow @nobody: no such user')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Log out' })).toBeInTheDocument()
  })

  it('says how to fix a gateway that can not start', async () => {
    mockApi({ 'GET /telegram': { enabled: true, state: 'no_libraries', calls: false, hint: 'run wisp telegram libs install: not installed' } })
    renderAt('/telegram')
    expect(await screen.findByText('TDLib is not installed on the server.')).toBeInTheDocument()
    expect(screen.getByText('wisp telegram libs install')).toBeInTheDocument()
  })

  it('says that the account did not start', async () => {
    mockApi({ 'GET /telegram': { enabled: true, state: 'not_started', calls: false, hint: 'Wisp is trying again.' } })
    renderAt('/telegram')
    expect(await screen.findByText('The Telegram account did not start.')).toBeInTheDocument()
    expect(screen.getByText('Wisp is trying again.')).toBeInTheDocument()
    expect(screen.getByText('not started')).toBeInTheDocument()
  })
})
