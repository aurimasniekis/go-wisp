/**
 * Rendering the API's line diff (GET /prompts/{id}/diff: lines with op same, add or del): line numbers on both sides,
 * side-by-side rows, and unchanged stretches folded down to some context.
 */
export type Op = 'same' | 'add' | 'del'

export interface DiffLine {
  op: string
  text: string
}

export interface NumberedLine {
  op: Op
  text: string
  /** The line's number in the old text (same and del lines). */
  old?: number
  /** The line's number in the new text (same and add lines). */
  new?: number
}

const opOf = (op: string): Op => (op === 'add' || op === 'del' ? op : 'same')

export function numberLines(lines: DiffLine[]): NumberedLine[] {
  let o = 0
  let n = 0
  return lines.map((l) => {
    const op = opOf(l.op)
    if (op === 'add') return { op, text: l.text, new: ++n }
    if (op === 'del') return { op, text: l.text, old: ++o }
    return { op, text: l.text, old: ++o, new: ++n }
  })
}

export function diffStats(lines: DiffLine[]): { add: number; del: number } {
  let add = 0
  let del = 0
  for (const l of lines) {
    if (l.op === 'add') add++
    else if (l.op === 'del') del++
  }
  return { add, del }
}

export interface SideRow {
  left?: NumberedLine
  right?: NumberedLine
}

/** Rows for a side-by-side view: unchanged lines on both sides, and each run of deletions paired with the additions after it. */
export function sideBySide(lines: DiffLine[]): SideRow[] {
  const nl = numberLines(lines)
  const rows: SideRow[] = []
  let i = 0
  while (i < nl.length) {
    if (nl[i].op === 'same') {
      rows.push({ left: nl[i], right: nl[i] })
      i++
      continue
    }
    const dels: NumberedLine[] = []
    const adds: NumberedLine[] = []
    while (i < nl.length && nl[i].op === 'del') dels.push(nl[i++])
    while (i < nl.length && nl[i].op === 'add') adds.push(nl[i++])
    for (let k = 0; k < Math.max(dels.length, adds.length); k++) rows.push({ left: dels[k], right: adds[k] })
  }
  return rows
}

export type Folded<T> = { kind: 'row'; row: T } | { kind: 'fold'; count: number; at: number }

/**
 * Folds unchanged stretches longer than twice `context` into a marker, keeping `context` rows next to each change.
 * `changed` says whether a row is a change.
 */
export function fold<T>(rows: T[], changed: (r: T) => boolean, context = 3): Folded<T>[] {
  const keep = rows.map(() => false)
  rows.forEach((r, i) => {
    if (!changed(r)) return
    for (let k = Math.max(0, i - context); k <= Math.min(rows.length - 1, i + context); k++) keep[k] = true
  })
  const out: Folded<T>[] = []
  let i = 0
  while (i < rows.length) {
    if (keep[i]) {
      out.push({ kind: 'row', row: rows[i++] })
      continue
    }
    const start = i
    while (i < rows.length && !keep[i]) i++
    out.push({ kind: 'fold', count: i - start, at: start })
  }
  return out
}
