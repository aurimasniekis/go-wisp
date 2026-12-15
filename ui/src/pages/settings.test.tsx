import { fireEvent, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

const doc = (id: string, d: object) => ({ kind: 'settings', id, position: 0, revision: 2, created_at: '', updated_at: '', updated_by: 'dev', doc: d })

describe('settings', () => {
  it('shows one document per tab, kept in the URL, with its groups on sub-tabs', async () => {
    mockApi({
      'GET /feedback': { items: [] },
      'GET /config/settings': {
        items: [
          doc('front', { model: 'haiku', retries: 1 }),
          doc('voice', { tts: { provider: 'elevenlabs', voice: 'v1' }, stt: { provider: 'deepgram' }, down_hangup: 30_000_000_000 }),
        ],
      },
    })
    const router = renderAt('/settings?doc=voice')
    expect(await screen.findByRole('tab', { name: 'Voice', selected: true })).toBeInTheDocument()
    // The voice document's plain fields first; its groups each on a tab.
    expect(await screen.findByRole('tab', { name: 'General', selected: true })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^Tts|^Text to speech/i })).toBeInTheDocument()
    expect(screen.queryByDisplayValue('elevenlabs')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: /^Tts|^Text to speech/i }))
    expect(await screen.findByDisplayValue('v1')).toBeInTheDocument()
    // Another document: its own tab and URL.
    fireEvent.click(screen.getByRole('tab', { name: 'Front' }))
    expect(await screen.findByDisplayValue('haiku')).toBeInTheDocument()
    expect(router.state.location.search).toEqual({})
  })
})
