import { apply, applyTail, clock, decode, emptySummary, indexAt, renderTo, timeline, type RecordingRecord, type Screen } from './records'

class FakeScreen implements Screen {
  out = ''
  size = ''
  resets = 0
  write(d: string | Uint8Array) {
    this.out += typeof d === 'string' ? d : new TextDecoder().decode(d)
  }
  resize(c: number, r: number) {
    this.size = `${c}x${r}`
  }
  reset() {
    this.out = ''
    this.resets++
  }
}

const b64 = (s: string) => btoa(s)
const recs: RecordingRecord[] = [
  { seq: 1, t: 1_000_000, k: 'open', cols: 200, rows: 50 },
  { seq: 2, t: 1_500_000, k: 'o', d: b64('hello ') },
  { seq: 3, t: 2_000_000, k: 'gap', why: 'reattach' },
  { seq: 4, t: 2_500_000, k: 'size', cols: 80, rows: 24 },
  { seq: 5, t: 60_000_000, k: 'o', d: b64('world') },
  { seq: 6, t: 61_000_000, k: 'close', exit_code: 3, reason: 'exited' },
]

describe('recording records', () => {
  it('decodes base64 output bytes', () => {
    expect(Array.from(decode('4pyT'))).toEqual([0xe2, 0x9c, 0x93])
    expect(decode(undefined).length).toBe(0)
  })

  it('renders output, sizes, gaps and the close', () => {
    const s = new FakeScreen()
    const sum = renderTo(s, recs, recs.length)
    expect(s.out).toBe('hello world')
    expect(s.size).toBe('80x24')
    expect(sum).toMatchObject({ gaps: 1, closed: true, exitCode: 3, reason: 'exited', lastSeq: 6, cols: 80, rows: 24 })
  })

  it('seeks by re-rendering from the start', () => {
    const s = new FakeScreen()
    renderTo(s, recs, 3)
    expect(s.out).toBe('hello ')
    expect(s.size).toBe('200x50')
    renderTo(s, recs, 5)
    expect(s.out).toBe('hello world')
    expect(s.resets).toBe(2)
  })

  it('marks truncation without drawing it', () => {
    const s = new FakeScreen()
    const sum = apply(s, emptySummary(), { seq: 9, t: 0, k: 'trunc', why: 'cap' })
    expect(sum.truncated).toBe(true)
    expect(s.out).toBe('')
  })

  it('starts a stream from its tail: size, prelude, then the records', () => {
    const s = new FakeScreen()
    s.write('stale')
    const sum = applyTail(s, { records: recs.slice(4, 5), prelude: b64('\x1b[?1049h'), cols: 80, rows: 24, skipped: 6, last_seq: 5, live: true })
    expect(s.resets).toBe(1)
    expect(s.size).toBe('80x24')
    expect(s.out).toBe('\x1b[?1049hworld')
    expect(sum).toMatchObject({ lastSeq: 5, skipped: 6, cols: 80, rows: 24, closed: false })
    // A tail of an ended worker with no output still says where it ends.
    expect(applyTail(s, { records: [], skipped: 0, last_seq: 7, live: false }).lastSeq).toBe(7)
  })

  it('shortens idle stretches on the replay timeline', () => {
    const offs = timeline(recs)
    // 0.5 s, 0.5 s and 0.5 s apart, then a 57.5 s pause cut to 2 s, then 1 s.
    expect(offs).toEqual([0, 500, 1000, 1500, 3500, 4500])
    expect(indexAt(offs, 0)).toBe(0)
    expect(indexAt(offs, 1200)).toBe(3)
    expect(indexAt(offs, 99_000)).toBe(recs.length)
  })

  it('formats replay positions', () => {
    expect(clock(0)).toBe('0:00')
    expect(clock(61_500)).toBe('1:01')
    expect(clock(3_723_000)).toBe('1:02:03')
  })
})
