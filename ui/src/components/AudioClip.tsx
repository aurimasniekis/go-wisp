import { API_PREFIX } from '@/api/session'

/** Stored audio (GET /audio/{id}) in the browser's player; loaded only when played. */
export function AudioClip({ id, label }: { id: string; label?: string }) {
  return (
    // The words are always shown next to the player: they are its captions.
    // eslint-disable-next-line jsx-a11y/media-has-caption
    <audio controls preload="none" src={`${API_PREFIX}/audio/${encodeURIComponent(id)}`} aria-label={label ?? 'Audio'}
      style={{ width: '100%', maxWidth: 360, height: 32, display: 'block', marginTop: 4 }} />
  )
}
