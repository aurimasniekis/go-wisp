import { Badge, Card, Group, Stack, Text } from '@mantine/core'
import { IconTerminal2 } from '@tabler/icons-react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, unwrap, type Schemas } from '@/api/client'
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

/** A worker with its terminal: live while it runs, a replay after. */
export function WorkerCard({ id, maxHeight = '60vh', link = true }: { id: string; maxHeight?: string; link?: boolean }) {
  const qc = useQueryClient()
  const q = useWorker(id)
  const w = q.data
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
          {w && <Text size="xs" c="dimmed" title={fmtDateTime(w.started)}>started {fmtAgo(w.started)}{w.repo ? ` · ${w.repo}` : ''}</Text>}
        </Group>
        <ErrorAlert error={q.error} />
        {w && <Text size="sm" lineClamp={3}>{w.goal}</Text>}
        {w && <WorkerFacts w={w} />}
        {w && <TerminalView key={w.ended ? 'replay' : 'live'} id={id} live={!w.ended} maxHeight={maxHeight} onEnd={() => void qc.invalidateQueries({ queryKey: workerKey(id) })} />}
      </Stack>
    </Card>
  )
}
