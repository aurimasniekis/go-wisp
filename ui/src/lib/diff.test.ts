import { describe, expect, it } from 'vitest'
import { diffStats, fold, lineDiff, numberLines, sideBySide } from './diff'

const lines = [
  { op: 'same', text: 'a' },
  { op: 'del', text: 'b' },
  { op: 'del', text: 'c' },
  { op: 'add', text: 'B' },
  { op: 'same', text: 'd' },
  { op: 'add', text: 'e' },
]

describe('diff', () => {
  it('numbers both sides', () => {
    expect(numberLines(lines).map((l) => [l.op, l.old, l.new])).toEqual([
      ['same', 1, 1], ['del', 2, undefined], ['del', 3, undefined], ['add', undefined, 2], ['same', 4, 3], ['add', undefined, 4],
    ])
  })

  it('pairs deletions with the additions after them', () => {
    const rows = sideBySide(lines).map((r) => [r.left?.text ?? null, r.right?.text ?? null])
    expect(rows).toEqual([['a', 'a'], ['b', 'B'], ['c', null], ['d', 'd'], [null, 'e']])
  })

  it('counts changes', () => {
    expect(diffStats(lines)).toEqual({ add: 2, del: 2 })
  })

  it('folds long unchanged stretches', () => {
    const rows = Array.from({ length: 20 }, (_, i) => (i === 10 ? 'x' : '.'))
    const f = fold(rows, (r) => r === 'x', 2)
    expect(f.map((x) => (x.kind === 'fold' ? `fold${x.count}` : x.row))).toEqual(['fold8', '.', '.', 'x', '.', '.', 'fold7'])
    expect(fold(['.', '.'], () => false, 2)).toEqual([{ kind: 'fold', count: 2, at: 0 }])
  })
})

describe('lineDiff', () => {
  it('finds added, removed and kept lines', () => {
    expect(lineDiff('a\nb\nc\n', 'a\nx\nc\nd\n')).toEqual([
      { op: 'same', text: 'a' }, { op: 'del', text: 'b' }, { op: 'add', text: 'x' }, { op: 'same', text: 'c' }, { op: 'add', text: 'd' },
    ])
  })
  it('handles a missing side', () => {
    expect(lineDiff('', 'a\n')).toEqual([{ op: 'add', text: 'a' }])
    expect(lineDiff('a', '')).toEqual([{ op: 'del', text: 'a' }])
  })
})
