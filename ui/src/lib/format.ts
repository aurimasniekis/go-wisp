/** Display formatting: times in the browser's zone, costs and durations. */

const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short', hourCycle: 'h23' })
const timeOnly = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })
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
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`
  const s = Math.round(ms / 1000)
  if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`
  const m = Math.round(s / 60)
  return m < 1440 ? `${Math.floor(m / 60)} h ${m % 60} min` : `${Math.floor(m / 1440)} d ${Math.floor((m % 1440) / 60)} h`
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
