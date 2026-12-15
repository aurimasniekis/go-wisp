import { fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mockApi, renderAt } from '@/test/render'

afterEach(() => vi.unstubAllGlobals())

const side = (state: string, extra: object = {}) => ({ state, since: '2026-01-01T10:00:00Z', ...extra })

describe('voice page', () => {
  it('shows both sides, the system lines and the stored lines with their audio', async () => {
    mockApi({
      'GET /voice/status': {
        tts: side('down', { provider: 'elevenlabs', error: 'speech: unauthorized' }), stt: side('off', { error: 'no speech-to-text provider is configured' }),
        providers: { tts: ['elevenlabs'], stt: [] },
        system_lines: [
          { name: 'stt_down', text: "I can't hear you right now.", line: 'vl_1', audio: 'aud_1' },
          { name: 'tts_down', text: "My voice isn't working right now." },
        ],
      },
      'GET /voice/lines': {
        items: [{ id: 'vl_2', voice: 'v1', key: 'build is green', text: 'Build is green!', audio_id: 'aud_2', duration_ms: 1200, plays: 3, provider: 'elevenlabs', model: 'eleven_v4', created_at: '2026-01-01T10:00:00Z' }],
      },
    })
    renderAt('/voice')
    expect(await screen.findByText('speech: unauthorized')).toBeInTheDocument()
    expect(screen.getByText('down')).toBeInTheDocument()
    expect(screen.getByText('not recorded: a tone plays')).toBeInTheDocument()
    expect(await screen.findByText('Build is green!')).toBeInTheDocument()
    const players = document.querySelectorAll('audio')
    expect([...players].map((a) => a.getAttribute('src'))).toEqual(expect.arrayContaining(['/api/v1/audio/aud_1', '/api/v1/audio/aud_2']))
  })
})

describe('stock lines', () => {
  it('writes and records lines of a category and shows what was made', async () => {
    const calls = mockApi({
      'GET /voice/status': { tts: side('ok'), stt: side('ok'), providers: { tts: ['elevenlabs'], stt: [] }, system_lines: [] },
      'GET /voice/lines': { items: [{ id: 'vl_9', voice: 'v1', key: 'hi', text: 'Hi!', category: 'greeting', audio_id: 'aud_9', duration_ms: 800, plays: 0, created_at: '2026-01-01T10:00:00Z' }] },
      'GET /voice/categories': { categories: [{ name: 'greeting', about: 'Said as a call connects.' }, { name: 'goodbye', about: 'Said as a call ends.' }] },
      'POST /voice/lines/generate': {
        lines: [{ text: "[warmly] Hey, I'm here.", line: 'vl_10', audio: 'aud_10' }, { text: 'Hi!', skipped: 'already stored' }],
        writer_cost_usd: 0.031,
      },
    })
    renderAt('/voice')
    expect(await screen.findByText('greeting · 1')).toBeInTheDocument()
    expect(screen.getByText('Said as a call connects.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Write and record' }))
    expect(await screen.findByText("[warmly] Hey, I'm here.")).toBeInTheDocument()
    expect(screen.getByText('already stored')).toBeInTheDocument()
    expect(calls.find((c) => c.path === '/voice/lines/generate')?.body).toEqual({ category: 'greeting', count: 5 })
    // A category chip filters the lines below.
    fireEvent.click(screen.getByText('greeting · 1'))
    await waitFor(() => expect(calls.some((c) => c.path === '/voice/lines?category=greeting')).toBe(true))
  })
})

describe('health page', () => {
  it('shows each check with its state and the recent changes', async () => {
    mockApi({
      'GET /health': {
        status: 'degraded', checked_at: '2026-01-01T10:00:00Z',
        checks: [
          { name: 'db', status: 'ok', required: true, since: '2026-01-01T09:00:00Z' },
          { name: 'voice.tts', status: 'failed', required: false, code: 'down', detail: 'elevenlabs: speech: unauthorized', since: '2026-01-01T09:30:00Z' },
        ],
        changes: [{ at: '2026-01-01T09:30:00Z', name: 'voice.tts', from: 'ok', to: 'failed', detail: 'elevenlabs: speech: unauthorized' }],
      },
    })
    renderAt('/health')
    expect(await screen.findByText('degraded')).toBeInTheDocument()
    expect(screen.getAllByText('voice.tts')).toHaveLength(2)
    expect(screen.getAllByText('elevenlabs: speech: unauthorized').length).toBeGreaterThan(0)
  })
})
