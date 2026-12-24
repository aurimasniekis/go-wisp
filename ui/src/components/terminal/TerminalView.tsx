import { ActionIcon, Badge, Box, Group, Loader, SegmentedControl, Slider, Stack, Text, Tooltip } from '@mantine/core'
import { IconDownload, IconPlayerPauseFilled, IconPlayerPlayFilled, IconPlayerSkipBackFilled } from '@tabler/icons-react'
import type { Terminal } from 'ghostty-web'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { followStream } from '@/lib/stream'
import { useTabVisible } from '@/lib/useTabVisible'
import { api, unwrap } from '@/api/client'
import { API_PREFIX } from '@/api/session'
import { createTerminal, disposeTerminal, fitFont, wheelScrollsBox } from './ghostty'
import { apply, applyTail, clock, emptySummary, indexAt, renderTo, timeline, type RecordingRecord, type RecordingSummary, type RecordingTail } from './records'

/** Mounts a ghostty-web terminal into a div and disposes it on unmount. */
function useTerminal() {
  const ref = useRef<HTMLDivElement>(null)
  const box = useRef<HTMLDivElement>(null)
  const [term, setTerm] = useState<Terminal | null>(null)
  const [error, setError] = useState('')
  // Keep the terminal's columns inside the box: refit when the box or the terminal size changes.
  useEffect(() => {
    if (!term || !box.current) return
    const el = box.current
    const fit = () => fitFont(term, el)
    fit()
    const ro = new ResizeObserver(fit)
    ro.observe(el)
    const sub = term.onResize(() => requestAnimationFrame(fit))
    const unwheel = wheelScrollsBox(term, el)
    return () => {
      ro.disconnect()
      sub.dispose()
      unwheel()
    }
  }, [term])
  useEffect(() => {
    let disposed = false
    let t: Terminal | null = null
    if (!ref.current) return
    createTerminal(ref.current)
      .then((created) => {
        if (disposed) disposeTerminal(created)
        else {
          t = created
          setTerm(created)
        }
      })
      .catch((e: unknown) => setError(e instanceof Error ? e.message : String(e)))
    return () => {
      disposed = true
      if (t) disposeTerminal(t)
    }
  }, [])
  return { ref, box, term, error }
}


type LiveState = 'connecting' | 'live' | 'ended'

function StatusBadges({ sum, live, typing }: { sum: RecordingSummary; live?: LiveState; typing?: boolean }) {
  return (
    <Group gap={6}>
      {live === 'live' && <Badge color={typing ? 'time' : 'location'} variant="dot">{typing ? 'Live · you have the terminal' : 'Live · watch-only'}</Badge>}
      {live === 'connecting' && <Badge color="time" variant="light">Connecting…</Badge>}
      {live === 'ended' && !sum.closed && <Badge color="gray" variant="light">Stream ended</Badge>}
      {sum.cols > 0 && <Badge color="gray" variant="outline">{sum.cols}×{sum.rows}</Badge>}
      {sum.skipped > 0 && (
        <Tooltip label="The live view starts near the end; replay shows everything">
          <Badge color="gray" variant="outline">earlier output in replay</Badge>
        </Tooltip>
      )}
      {sum.gaps > 0 && (
        <Tooltip label="The recorder re-attached; output in between may be missing">
          <Badge color="time" variant="outline">{sum.gaps} gap{sum.gaps === 1 ? '' : 's'}</Badge>
        </Tooltip>
      )}
      {sum.truncated && <Badge color="urgent" variant="outline">Truncated (size cap)</Badge>}
      {sum.closed && (
        <Badge color={sum.exitCode === 0 ? 'location' : 'urgent'} variant="outline">
          Exited{sum.exitCode !== undefined ? ` ${sum.exitCode}` : ''}{sum.reason ? ` · ${sum.reason}` : ''}
        </Badge>
      )}
    </Group>
  )
}

const recordingPath = (id: string) => `${API_PREFIX}/workers/${encodeURIComponent(id)}/recording`

function TermBox({ box, inner, label, maxHeight }: { box: React.RefObject<HTMLDivElement | null>; inner: React.RefObject<HTMLDivElement | null>; label: string; maxHeight: string }) {
  return (
    <Box ref={box} style={{ overflow: 'auto', maxHeight, background: '#0F1115', borderRadius: 6, padding: 6, border: '1px solid var(--mantine-color-default-border)' }}>
      <div ref={inner} data-testid="terminal" aria-label={label} />
    </Box>
  )
}

/**
 * A running worker's terminal, watch-only: the end of its recording first, then live output, over server-sent events.
 * Reconnecting starts again from the end. onEnd is called once the worker's program has ended, or wisp no longer has
 * the worker.
 */
function LiveTerminal({ id, maxHeight, onEnd, onInput }: { id: string; maxHeight: string; onEnd?: () => void; onInput?: (data: string) => void }) {
  const { ref, box, term, error } = useTerminal()
  const typing = onInput !== undefined
  const input = useRef(onInput)
  input.current = onInput
  // Set while old output is drawn again: the terminal answers the queries in it as if they were typed.
  const redrawing = useRef(false)
  // A takeover: what is typed goes to the worker; its echo comes back through the recording.
  useEffect(() => {
    if (!term || !typing) return
    term.options.disableStdin = false
    const sub = term.onData((d) => {
      if (!redrawing.current) input.current?.(d)
    })
    term.focus()
    return () => {
      sub.dispose()
      term.options.disableStdin = true
    }
  }, [term, typing])
  const [sum, setSum] = useState<RecordingSummary>(emptySummary)
  const [state, setState] = useState<LiveState>('connecting')
  const visible = useTabVisible()
  const drawn = useRef<RecordingSummary>(emptySummary())
  const ended = useRef(onEnd)
  ended.current = onEnd
  useEffect(() => {
    if (!term || !visible) return
    // Set when this effect is over: a check that is still out then says nothing about what the view shows now.
    let left = false
    const stop = followStream({
      url: () => `${recordingPath(id)}/stream`,
      onOpen: () => setState('live'),
      onError: () => setState('connecting'),
      // Signed out, no longer allowed, the worker has ended (its card shows the recording) or wisp has no such worker:
      // asking again changes nothing. A proxy's 403 or 404, without wisp's code, can pass. A check that never answers is given up after 10 s.
      mayRetry: () =>
        api.GET('/workers/{id}', { params: { path: { id } }, signal: AbortSignal.timeout(10_000) }).then(
          ({ data, response, error }) => {
            if (left) return false
            const over = !!data?.ended || (response.status === 404 && error?.code === 'not_found')
            const refused = response.status === 401 || (response.status === 403 && error?.code === 'forbidden')
            if (!over && !refused) return true
            setState('ended')
            if (over) ended.current?.()
            return false
          },
          () => true,
        ),
      listen: (es) => {
        es.addEventListener('tail', (ev) => {
          const tail = JSON.parse((ev as MessageEvent<string>).data) as RecordingTail
          redrawing.current = true
          // ghostty-web hands over at most 256 bytes of answers with each write. What is left of the redraw's would
          // come with the next, live, records and be typed: write NULs, which draw nothing, until all are out.
          let full = false
          const answers = term.onData((d) => (full = d.length >= 256))
          try {
            drawn.current = applyTail(term, tail)
            while (full) {
              full = false
              term.write('\0')
            }
          } finally {
            answers.dispose()
            redrawing.current = false
          }
          setSum(drawn.current)
        })
        es.addEventListener('record', (ev) => {
          const r = JSON.parse((ev as MessageEvent<string>).data) as RecordingRecord
          if (r.seq <= drawn.current.lastSeq) return
          drawn.current = apply(term, drawn.current, r)
          setSum(drawn.current)
        })
        es.addEventListener('end', () => {
          es.close()
          setState('ended')
          ended.current?.()
        })
      },
    })
    return () => {
      left = true
      stop()
    }
  }, [term, id, visible])
  return (
    <Stack gap="xs">
      <StatusBadges sum={sum} live={state} typing={typing} />
      {error && <Text c="urgent.4" size="sm">The terminal did not load: {error}</Text>}
      <TermBox box={box} inner={ref} label={typing ? 'Worker terminal (you are typing)' : 'Worker terminal (watch-only)'} maxHeight={maxHeight} />
    </Stack>
  )
}

const SPEEDS = ['1', '2', '4', '8']

/** Replays a worker's whole recording with play and pause, speed and seeking; pauses longer than 2 s are shortened. */
function ReplayTerminal({ id, maxHeight }: { id: string; maxHeight: string }) {
  const { ref, box, term, error } = useTerminal()
  const [records, setRecords] = useState<RecordingRecord[] | null>(null)
  const [loadError, setLoadError] = useState('')
  const [pos, setPos] = useState(0)
  const [playing, setPlaying] = useState(false)
  const [speed, setSpeed] = useState('1')
  const [sum, setSum] = useState<RecordingSummary>(emptySummary)
  const posRef = useRef(0)
  const sumRef = useRef<RecordingSummary>(emptySummary())
  const offsets = useMemo(() => (records ? timeline(records) : []), [records])

  useEffect(() => {
    let cancelled = false
    ;(async () => {
      const all: RecordingRecord[] = []
      let after = 0
      for (;;) {
        const page = unwrap(await api.GET('/workers/{id}/recording', { params: { path: { id }, query: { after, limit: 5000 } } }))
        all.push(...(page.records ?? []))
        if (!page.more || cancelled) break
        after = page.next_after
      }
      if (!cancelled) setRecords(all)
    })().catch((e: unknown) => !cancelled && setLoadError(e instanceof Error ? e.message : String(e)))
    return () => {
      cancelled = true
    }
  }, [id])

  const seek = useCallback(
    (index: number) => {
      if (!term || !records) return
      const s = renderTo(term, records, index)
      sumRef.current = s
      posRef.current = index
      setSum(s)
      setPos(index)
    },
    [term, records],
  )

  // Show the whole recording first (how the job ended); play starts again from the beginning.
  useEffect(() => {
    if (term && records) seek(records.length)
  }, [term, records, seek])

  useEffect(() => {
    if (!playing || !term || !records) return
    let timer: ReturnType<typeof setTimeout>
    const step = () => {
      const i = posRef.current
      if (i >= records.length) {
        setPlaying(false)
        return
      }
      sumRef.current = apply(term, sumRef.current, records[i])
      posRef.current = i + 1
      setPos(i + 1)
      setSum(sumRef.current)
      const wait = i + 1 < records.length ? (offsets[i + 1] - offsets[i]) / Number(speed) : 0
      timer = setTimeout(step, wait)
    }
    timer = setTimeout(step, 0)
    return () => clearTimeout(timer)
  }, [playing, speed, term, records, offsets])

  const total = offsets.length > 0 ? offsets[offsets.length - 1] : 0
  const at = pos > 0 && offsets.length > 0 ? offsets[Math.min(pos, offsets.length) - 1] : 0

  return (
    <Stack gap="xs">
      <Group justify="space-between" wrap="nowrap">
        <Group gap="xs" wrap="nowrap">
          <Tooltip label="Restart">
            <ActionIcon variant="default" aria-label="Restart replay" disabled={!records?.length} onClick={() => { seek(0); setPlaying(true) }}>
              <IconPlayerSkipBackFilled size={14} />
            </ActionIcon>
          </Tooltip>
          <Tooltip label={playing ? 'Pause' : 'Play'}>
            <ActionIcon
              variant="default"
              aria-label={playing ? 'Pause replay' : 'Play replay'}
              disabled={!records?.length}
              onClick={() => {
                if (!playing && records && posRef.current >= records.length) seek(0)
                setPlaying(!playing)
              }}
            >
              {playing ? <IconPlayerPauseFilled size={14} /> : <IconPlayerPlayFilled size={14} />}
            </ActionIcon>
          </Tooltip>
          <SegmentedControl size="xs" aria-label="Replay speed" value={speed} onChange={setSpeed} data={SPEEDS.map((s) => ({ value: s, label: `${s}×` }))} />
          <Text size="xs" c="dimmed" className="mono">{records ? `${clock(at)} / ${clock(total)}` : '—'}</Text>
        </Group>
        <Tooltip label="Download (asciicast v3, plays in asciinema)">
          <ActionIcon variant="default" component="a" href={`${recordingPath(id)}/asciicast`} aria-label="Download the recording">
            <IconDownload size={14} />
          </ActionIcon>
        </Tooltip>
      </Group>
      {records && records.length > 0 && (
        <Slider
          aria-label="Seek"
          thumbLabel="Replay position"
          min={0}
          max={Math.max(1, total)}
          value={at}
          label={(v) => clock(v)}
          onChange={(v) => {
            setPlaying(false)
            seek(indexAt(offsets, v) + 1)
          }}
          size="xs"
        />
      )}
      <StatusBadges sum={sum} />
      {(error || loadError) && <Text c="urgent.4" size="sm">{error || loadError}</Text>}
      {!records && !loadError && <Loader size="xs" />}
      {records?.length === 0 && <Text size="sm" c="dimmed">Nothing is recorded yet.</Text>}
      <TermBox box={box} inner={ref} label="Recorded worker terminal" maxHeight={maxHeight} />
    </Stack>
  )
}

/** A worker's terminal: live while it runs, a replay of its recording after. */
export function TerminalView({ id, live, maxHeight = '70vh', onEnd, onInput }: { id: string; live: boolean; maxHeight?: string; onEnd?: () => void; onInput?: (data: string) => void }) {
  return live ? <LiveTerminal id={id} maxHeight={maxHeight} onEnd={onEnd} onInput={onInput} /> : <ReplayTerminal id={id} maxHeight={maxHeight} />
}
