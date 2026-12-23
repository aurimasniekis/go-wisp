import { Badge, Button, Card, Collapse, Group, Skeleton, Stack, Text, UnstyledButton } from '@mantine/core'
import { IconArrowBackUp, IconChevronDown, IconChevronRight } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { ConfirmModal } from '@/components/ConfirmModal'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PromptDiff } from '@/components/PromptDiff'
import { lineDiff } from '@/lib/diff'
import { fmtDateTime, shortId } from '@/lib/format'
import { authorLabel, logKey, memoryKey } from './keys'

const OP_COLOR: Record<string, string> = { add: 'teal', modify: 'blue', delete: 'red' }

export function HistoryTab({ operator }: { operator: string }) {
  const log = useQuery({
    queryKey: logKey(operator),
    queryFn: async ({ signal }) => unwrap(await api.GET('/memory/{operator}/log', { params: { path: { operator }, query: { limit: 100 } }, signal })).items,
  })
  if (log.error) return <ErrorAlert error={log.error} />
  if (!log.data) return <Skeleton h={200} />
  if (log.data.length === 0) return <Text size="sm" c="dimmed" ta="center" py="xl">No changes yet.</Text>
  return (
    <Stack gap="xs">
      {log.data.map((r, i) => <RevisionCard key={r.revision} operator={operator} rev={r} latest={i === 0} />)}
    </Stack>
  )
}

function RevisionCard({ operator, rev, latest }: { operator: string; rev: Schemas['MemoryRevision']; latest: boolean }) {
  const qc = useQueryClient()
  const [open, setOpen] = useState(latest)
  const [undoing, setUndoing] = useState(false)
  const undo = useMutation({
    mutationFn: async () => unwrap(await api.POST('/memory/{operator}/undo', { params: { path: { operator } }, body: { revision: rev.revision } })),
    onSuccess: () => setUndoing(false),
    onError: () => setUndoing(false), // shown above
    onSettled: () => qc.invalidateQueries({ queryKey: memoryKey(operator) }),
  })
  const changes = rev.changes ?? []
  return (
    <Card withBorder padding="sm">
      <Group justify="space-between" wrap="nowrap">
        <UnstyledButton onClick={() => setOpen((o) => !o)} style={{ flex: 1, minWidth: 0 }} aria-expanded={open}>
          <Group gap="xs" wrap="nowrap">
            {open ? <IconChevronDown size={14} /> : <IconChevronRight size={14} />}
            <Text size="sm" fw={500} style={{ fontVariantNumeric: 'tabular-nums' }}>{fmtDateTime(rev.at)}</Text>
            <Text size="sm" c="dimmed">by {authorLabel(rev.author)}</Text>
            {rev.reason && <Text size="sm" truncate>· {rev.reason}</Text>}
            {rev.merged && <Badge size="xs" variant="light" color="gray">merged</Badge>}
          </Group>
        </UnstyledButton>
        <Group gap={4} wrap="nowrap">
          {changes.slice(0, 4).map((c) => <Badge key={c.path} size="xs" variant="light" color={OP_COLOR[c.op] ?? 'gray'}>{c.op} {c.path}</Badge>)}
          {changes.length > 4 && <Badge size="xs" variant="light" color="gray">+{changes.length - 4}</Badge>}
          <Button size="compact-xs" variant="subtle" leftSection={<IconArrowBackUp size={12} />} onClick={() => setUndoing(true)}
            disabled={changes.length === 0}>Undo</Button>
        </Group>
      </Group>
      <Collapse expanded={open}>
        <Stack gap="sm" mt="sm">
          {changes.map((c) => (
            <div key={c.path}>
              <Text size="xs" fw={600} mb={4}>{c.path}</Text>
              <PromptDiff lines={lineDiff(c.before ?? '', c.after ?? '')} />
            </div>
          ))}
        </Stack>
      </Collapse>
      <ErrorAlert error={undo.error} />
      <ConfirmModal opened={undoing} onClose={() => setUndoing(false)} title="Undo this change?" confirmLabel="Undo"
        loading={undo.isPending} onConfirm={() => undo.mutate()}>
        <Text size="sm">
          {changes.map((c) => c.path).join(', ')} go{changes.length === 1 ? 'es' : ''} back to what {changes.length === 1 ? 'it was' : 'they were'} before
          revision {shortId(rev.revision)}, as a new change on top; changes made since to other notes stay.
        </Text>
      </ConfirmModal>
    </Card>
  )
}
