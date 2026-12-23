import { Badge, Button, Card, Group, Stack, Text } from '@mantine/core'
import { IconTerminal2 } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useRef, useState } from 'react'
import { api, check, unwrap, type Schemas } from '@/api/client'
import { useMe } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ErrorAlert } from '@/components/ErrorAlert'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { TerminalView } from './TerminalView'

export type Worker = Schemas['Worker']

export const workerKey = (id: string) => ['workers', id] as const

const PHASE: Record<string, string> = {
  starting: 'gray', working: 'indigo', background: 'indigo', idle: 'location', done: 'location', blocked: 'time', error: 'urgent', finished: 'gray',
}

export function PhaseBadge({ w }: { w: Worker }) {
  const phase = w.ended ? (w.reason || 'ended') : w.phase
  return (
    <Badge variant="light" color={w.ended ? (w.exit_code === 0 || w.reason === 'stopped' ? 'gray' : 'urgent') : PHASE[w.phase] ?? 'gray'}>
      {phase}{!w.ended && w.blocked ? ` · ${w.blocked}` : ''}
    </Badge>
  )
}

/** A worker, polled while it runs. */
export function useWorker(id: string) {
  return useQuery({
    queryKey: workerKey(id),
    queryFn: async ({ signal }) => unwrap(await api.GET('/workers/{id}', { params: { path: { id } }, signal })),
    refetchInterval: (q) => (q.state.data && q.state.data.ended ? false : 5_000),
  })
}

/** What a worker waits on and what it was allowed. */
export function WorkerFacts({ w }: { w: Worker }) {
  return (
    <Stack gap={4}>
      {(w.pending ?? []).map((p) => (
        <Text key={p.id} size="xs" c="time.4">Asks permission ({p.id}, {fmtAgo(p.asked)}): <span className="mono">{p.summary}</span></Text>
      ))}
      {(w.rules ?? []).length > 0 && (
        <Text size="xs" c="dimmed">Allowed: <span className="mono">{(w.rules ?? []).join(', ')}</span></Text>
      )}
    </Stack>
  )
}

/** How long keystrokes are gathered before they are sent together. */
const INPUT_BATCH_MS = 25

/**
 * Taking a live worker's terminal over (admins): the brain stops typing into it until it is handed back. Keystrokes are
 * gathered for a moment and sent in order, one request at a time. When a batch fails, what was typed after it is
 * dropped and typing stops until the person asks for it again: the rest of a command must not arrive without its
 * beginning.
 */
function useTakeover(w: Worker | undefined) {
  const qc = useQueryClient()
  const me = useMe().data
  const admin = me?.roles.includes('admin') ?? false
  const mine = !!w && !!me?.user && w.taken_by === me.user.username
  const [error, setError] = useState('')
  const buf = useRef('')
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const sending = useRef<Promise<void>>(Promise.resolve())
  const stopped = useRef(false)
  const id = w?.id ?? ''
  const resume = useCallback(() => {
    stopped.current = false
    setError('')
  }, [])
  useEffect(resume, [id, resume])
  useEffect(() => {
    if (mine) resume() // taken over anew
  }, [mine, resume])
  const refresh = () => void qc.invalidateQueries({ queryKey: workerKey(id) })
  const take = useMutation({
    mutationFn: async () => unwrap(await api.POST('/workers/{id}/takeover', { params: { path: { id } } })),
    onSuccess: (got) => qc.setQueryData(workerKey(id), got),
  })
  const back = useMutation({
    mutationFn: async () => unwrap(await api.POST('/workers/{id}/handback', { params: { path: { id } } })),
    onSuccess: (got) => qc.setQueryData(workerKey(id), got),
    onError: refresh,
  })
  const flush = useCallback(() => {
    const data = buf.current
    buf.current = ''
    if (!data || !id) return
    sending.current = sending.current.then(async () => {
      if (stopped.current) return
      try {
        check(await api.POST('/workers/{id}/input', { params: { path: { id } }, body: { data } }))
      } catch (e) {
        stopped.current = true
        buf.current = ''
        clearTimeout(timer.current)
        setError(e instanceof Error ? e.message : String(e))
        void qc.invalidateQueries({ queryKey: workerKey(id) })
      }
    })
  }, [id, qc])
  const onInput = useCallback((data: string) => {
    if (stopped.current) return
    buf.current += data
    clearTimeout(timer.current)
    timer.current = setTimeout(flush, INPUT_BATCH_MS)
  }, [flush])
  useEffect(() => () => clearTimeout(timer.current), [])
  return { admin, mine, take, back, error, resume, onInput: mine && !error ? onInput : undefined }
}

function TakeoverBar({ w, t }: { w: Worker; t: ReturnType<typeof useTakeover> }) {
  if (w.ended) return null
  if (w.taken_by && !t.mine) return <Text size="xs" c="time.4">{w.taken_by} has taken the terminal over; the brain waits until they hand it back.</Text>
  if (!t.admin) return null
  return (
    <Stack gap={4}>
      <Group gap="xs">
        {t.mine ? (
          <>
            <Button size="xs" variant="light" color="time" loading={t.back.isPending} onClick={() => t.back.mutate()}>Hand back to the brain</Button>
            <Text size="xs" c="dimmed">Click the terminal and type. The brain does not type meanwhile; ten idle minutes hand it back.</Text>
          </>
        ) : (
          <>
            <Button size="xs" variant="default" loading={t.take.isPending} onClick={() => t.take.mutate()}>Take over</Button>
            <Text size="xs" c="dimmed">Type into the terminal yourself; the brain is told when you hand it back.</Text>
          </>
        )}
      </Group>
      <ErrorAlert error={t.take.error ?? t.back.error} />
      {t.error && (
        <Group gap="xs">
          <Text size="xs" c="urgent.4" role="alert">Typing failed: {t.error}. What you typed after it was not sent.</Text>
          {t.mine && <Button size="compact-xs" variant="default" onClick={t.resume}>Type again</Button>}
        </Group>
      )}
    </Stack>
  )
}

/** A worker with its terminal: live while it runs, a replay after. */
export function WorkerCard({ id, maxHeight = '60vh', link = true }: { id: string; maxHeight?: string; link?: boolean }) {
  const qc = useQueryClient()
  const q = useWorker(id)
  const w = q.data
  const t = useTakeover(w)
  return (
    <Card p="sm" withBorder>
      <Stack gap="xs">
        <Group justify="space-between" gap="xs" wrap="nowrap">
          <Group gap="xs" wrap="nowrap" style={{ minWidth: 0 }}>
            <IconTerminal2 size={16} aria-hidden />
            <Text size="sm" fw={600}>Worker</Text>
            {link ? (
              <AnchorLink to="/workers/$workerId" params={{ workerId: id }} size="xs" className="mono">{id}</AnchorLink>
            ) : (
              <Text size="xs" className="mono">{id}</Text>
            )}
            {w && <PhaseBadge w={w} />}
            {w && w.turn > 0 && <Text size="xs" c="dimmed">turn {w.turn}</Text>}
          </Group>
          {w && <Text size="xs" c="dimmed" title={fmtDateTime(w.started)}>started {fmtAgo(w.started)}</Text>}
        </Group>
        <ErrorAlert error={q.error} />
        {w && <Text size="sm" lineClamp={3}>{w.goal}</Text>}
        {w && <WorkerFacts w={w} />}
        {w && <TakeoverBar w={w} t={t} />}
        {w && <TerminalView key={w.ended ? 'replay' : 'live'} id={id} live={!w.ended} maxHeight={maxHeight} onInput={t.onInput} onEnd={() => void qc.invalidateQueries({ queryKey: workerKey(id) })} />}
      </Stack>
    </Card>
  )
}
