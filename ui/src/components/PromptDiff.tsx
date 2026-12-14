import { Group, SegmentedControl, Switch, Text, UnstyledButton } from '@mantine/core'
import { Fragment, useState, type ReactNode } from 'react'
import { diffStats, fold, numberLines, sideBySide, type DiffLine, type NumberedLine, type SideRow } from '@/lib/diff'
import classes from './PromptDiff.module.css'

const SIGN = { add: '+', del: '−', same: ' ' }

function cls(l?: NumberedLine) {
  return !l ? classes.empty : l.op === 'add' ? classes.add : l.op === 'del' ? classes.del : undefined
}

/** A colour-coded line diff, unified or side by side, with unchanged stretches folded (click to show them). */
export function PromptDiff({ lines }: { lines: DiffLine[] }) {
  const [mode, setMode] = useState<'unified' | 'split'>('unified')
  const [all, setAll] = useState(false)
  const [opened, setOpened] = useState<Set<number>>(new Set())
  const stats = diffStats(lines)
  const ctx = all ? Infinity : 3
  const toggle = (at: number) => setOpened((s) => new Set(s).add(at))

  const foldRow = (count: number, at: number, span: number) => (
    <tr key={`f${at}`} className={classes.fold}>
      <td colSpan={span}>
        <UnstyledButton onClick={() => toggle(at)} fz="xs" c="dimmed">⋯ {count} unchanged line{count === 1 ? '' : 's'} (show)</UnstyledButton>
      </td>
    </tr>
  )

  let body: ReactNode
  if (mode === 'unified') {
    const rows = numberLines(lines)
    const f = ctx === Infinity ? rows.map((row) => ({ kind: 'row' as const, row })) : fold(rows, (r) => r.op !== 'same', ctx)
    body = f.map((x, i) => {
      if (x.kind === 'fold' && !opened.has(x.at)) return foldRow(x.count, x.at, 4)
      const rs = x.kind === 'fold' ? rows.slice(x.at, x.at + x.count) : [x.row]
      return (
        <Fragment key={i}>
          {rs.map((l, k) => (
            <tr key={k} className={cls(l)}>
              <td className={classes.num}>{l.old ?? ''}</td>
              <td className={classes.num}>{l.new ?? ''}</td>
              <td className={classes.sign} aria-label={l.op === 'same' ? undefined : l.op === 'add' ? 'added' : 'removed'}>{SIGN[l.op]}</td>
              <td className={classes.text}>{l.text}</td>
            </tr>
          ))}
        </Fragment>
      )
    })
  } else {
    const rows = sideBySide(lines)
    const changed = (r: SideRow) => r.left?.op !== 'same' || r.right?.op !== 'same'
    const f = ctx === Infinity ? rows.map((row) => ({ kind: 'row' as const, row })) : fold(rows, changed, ctx)
    const side = (l?: NumberedLine, n?: number) => (
      <>
        <td className={`${classes.num} ${cls(l) ?? ''}`}>{n ?? ''}</td>
        <td className={`${classes.sign} ${cls(l) ?? ''}`}>{l ? SIGN[l.op] : ''}</td>
        <td className={`${classes.text} ${cls(l) ?? ''}`}>{l?.text ?? ''}</td>
      </>
    )
    body = f.map((x, i) => {
      if (x.kind === 'fold' && !opened.has(x.at)) return foldRow(x.count, x.at, 6)
      const rs = x.kind === 'fold' ? rows.slice(x.at, x.at + x.count) : [x.row]
      return (
        <Fragment key={i}>
          {rs.map((r, k) => <tr key={k}>{side(r.left, r.left?.old)}{side(r.right, r.right?.new)}</tr>)}
        </Fragment>
      )
    })
  }

  return (
    <>
      <Group justify="space-between" mb="xs" gap="xs">
        <Group gap="xs">
          <Text size="sm" c="location.4" fw={600}>+{stats.add}</Text>
          <Text size="sm" c="urgent.4" fw={600}>−{stats.del}</Text>
          {stats.add + stats.del === 0 && <Text size="sm" c="dimmed">The two versions are the same.</Text>}
        </Group>
        <Group gap="sm">
          <Switch size="xs" label="All lines" checked={all} onChange={(e) => setAll(e.currentTarget.checked)} />
          <SegmentedControl value={mode} onChange={(v) => setMode(v as 'unified' | 'split')} aria-label="Diff layout"
            data={[{ value: 'unified', label: 'Unified' }, { value: 'split', label: 'Side by side' }]} />
        </Group>
      </Group>
      <div className={classes.diff}>
        <table className={`${classes.table} ${mode === 'split' ? classes.split : ''}`}>
          {mode === 'split' && <colgroup><col style={{ width: 44 }} /><col style={{ width: 18 }} /><col /><col style={{ width: 44 }} /><col style={{ width: 18 }} /><col /></colgroup>}
          <tbody>{body}</tbody>
        </table>
      </div>
    </>
  )
}
