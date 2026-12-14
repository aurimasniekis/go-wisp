/** Display formatting: times in the browser's zone, costs and durations. */

const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
const timeOnly = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
const relative = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })

function parse(v: string | number | Date | undefined | null): Date | undefined {
  if (v === undefined || v === null || v === '') return undefined
  const d = v instanceof Date ? v : new Date(v)
  return Number.isNaN(d.getTime()) || d.getTime() <= 0 ? undefined : d
}

export function fmtDateTime(v: string | number | Date | undefined | null): string {
  const d = parse(v)
  return d ? dateTime.format(d) : '—'
}

export function fmtTime(v: string | number | Date | undefined | null): string {
  const d = parse(v)
  return d ? timeOnly.format(d) : '—'
}

const STEPS: [Intl.RelativeTimeFormatUnit, number][] = [['second', 60], ['minute', 60], ['hour', 24], ['day', 30], ['month', 12], ['year', Infinity]]

/** "5 minutes ago", relative to `now`. */
export function fmtAgo(v: string | number | Date | undefined | null, now = Date.now()): string {
  const d = parse(v)
  if (!d) return '—'
  let n = (d.getTime() - now) / 1000
  for (const [unit, size] of STEPS) {
    if (Math.abs(n) < size) return relative.format(Math.round(n), unit)
    n /= size
  }
  return dateTime.format(d)
}

export function fmtCost(usd: number | undefined | null): string {
  if (!usd) return '$0'
  return usd < 0.01 ? `$${usd.toFixed(4)}` : `$${usd.toFixed(2)}`
}

/** Milliseconds as "850 ms" or "2.4 s". */
export function fmtMs(ms: unknown): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms)) return '—'
  return ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`
}

/** A size in bytes for people: 512 B, 120 KB, 3.4 MB. */
export function fmtBytes(n: unknown): string {
  if (typeof n !== 'number' || !Number.isFinite(n)) return '—'
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`
  if (n >= 1 << 10) return `${Math.floor(n / (1 << 10))} KB`
  return `${n} B`
}

/** A long id shortened for tables; the full id stays in the title attribute. */
export function shortId(id: string | undefined, n = 8): string {
  if (!id) return ''
  return id.length > n + 2 ? `…${id.slice(-n)}` : id
}
