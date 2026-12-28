import { Badge, Button, Card, Code, Collapse, Grid, Group, Skeleton, Stack, Table, Text, Textarea, Title, UnstyledButton } from '@mantine/core'
import { IconCheck, IconChevronDown, IconChevronRight, IconMessage, IconX } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { AnchorLink } from '@/components/AnchorLink'
import { CodeView } from '@/components/CodeView'
import { ErrorAlert } from '@/components/ErrorAlert'
import { SaveLock } from '@/components/SaveLock'
import { fmtCost, fmtDateTime } from '@/lib/format'
import { dreamKey, dreamsKey, memoryKey } from './keys'
import classes from './Memory.module.css'
import { useUnsaved } from '@/lib/unsaved'

type Dream = Schemas['MemoryDream']
type Detail = Schemas['MemoryDreamDetail']
type Op = Schemas['MemoryOp']

export const STATUS: Record<string, { label: string; color: string }> = {
  open: { label: 'waiting for review', color: 'yellow' },
  merging: { label: 'merging', color: 'blue' },
  merged: { label: 'merged', color: 'teal' },
  rejected: { label: 'rejected', color: 'red' },
  superseded: { label: 'superseded', color: 'gray' },
  no_change: { label: 'nothing to change', color: 'gray' },
  refused: { label: 'refused', color: 'red' },
}

const num = { fontVariantNumeric: 'tabular-nums' } as const

export function DreamsTab({ operator, dream, onDream }: { operator: string; dream?: string; onDream: (id: string | undefined) => void }) {
  const dreams = useQuery({
    queryKey: dreamsKey(operator),
    queryFn: async ({ signal }) => unwrap(await api.GET('/memory/{operator}/dreams', { params: { path: { operator } }, signal })).items,
  })
  if (dreams.error) return <ErrorAlert error={dreams.error} />
  if (!dreams.data) return <Skeleton h={200} />
  if (dreams.data.length === 0) {
    return <Text size="sm" c="dimmed" ta="center" py="xl">No dreams yet. One runs after the operator has been quiet a while, and every night.</Text>
  }
  const picked = dream ?? dreams.data[0].id
  return (
    <Grid gap="lg">
      <Grid.Col span={{ base: 12, md: 5 }}>
        <Table highlightOnHover verticalSpacing={6} fz="sm">
          <Table.Thead>
            <Table.Tr><Table.Th>When</Table.Th><Table.Th>Outcome</Table.Th><Table.Th ta="right">Changes</Table.Th><Table.Th ta="right">Cost</Table.Th></Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {dreams.data.map((d) => (
              <Table.Tr key={d.id} onClick={() => onDream(d.id)} style={{ cursor: 'pointer' }} bg={d.id === picked ? 'var(--mantine-primary-color-light)' : undefined}>
                <Table.Td style={{ ...num, whiteSpace: 'nowrap' }}>{fmtDateTime(d.created)}</Table.Td>
                <Table.Td><StatusBadge d={d} /></Table.Td>
                <Table.Td ta="right" style={num}>{d.ops}{d.rejected > 0 && <Text span c="red" size="sm"> / {d.rejected} refused</Text>}</Table.Td>
                <Table.Td ta="right" style={num}>{fmtCost(d.cost_usd)}</Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      </Grid.Col>
      <Grid.Col span={{ base: 12, md: 7 }}>
        <DreamDetail key={picked} operator={operator} id={picked} />
      </Grid.Col>
    </Grid>
  )
}

function StatusBadge({ d }: { d: Dream }) {
  const s = STATUS[d.status] ?? { label: d.status, color: 'gray' }
  return <Badge size="sm" variant="light" color={s.color}>{s.label}</Badge>
}

function DreamDetail({ operator, id }: { operator: string; id: string }) {
  const qc = useQueryClient()
  const [text, setText] = useState('')
  useUnsaved(!!text.trim())
  const dream = useQuery<Detail>({
    queryKey: dreamKey(operator, id),
    queryFn: async ({ signal }) => unwrap(await api.GET('/memory/{operator}/dreams/{id}', { params: { path: { operator, id } }, signal })),
  })
  const review = useMutation({
    mutationFn: async ({ verdict, text }: { verdict: 'accept' | 'reject' | 'comment'; text?: string }) =>
      unwrap(await api.POST('/memory/{operator}/dreams/{id}/{verdict}', { params: { path: { operator, id, verdict } }, body: { text } })),
    onSuccess: () => setText(''),
    onSettled: () => qc.invalidateQueries({ queryKey: memoryKey(operator) }),
  })
  if (dream.error) return <ErrorAlert error={dream.error} />
  const d = dream.data
  if (!d) return <Skeleton h={240} />
  const evidence = new Map(d.learned.map((e) => [e.id, e]))
  const send = (verdict: 'accept' | 'reject' | 'comment') => review.mutate({ verdict, text: text.trim() || undefined })
  return (
    <Stack gap="md">
      <Card withBorder padding="md">
        <Group justify="space-between" align="flex-start">
          <div>
            <Title order={4}>Dream of {fmtDateTime(d.created)}</Title>
            <Text size="sm" mt={4}>{d.summary || <Text span c="dimmed">No summary.</Text>}</Text>
          </div>
          <StatusBadge d={d} />
        </Group>
        <Text size="xs" c="dimmed" mt="xs">
          Learned from {d.evidence} item{d.evidence === 1 ? '' : 's'} · {fmtCost(d.cost_usd)}
          {d.decided && ` · decided ${fmtDateTime(d.decided)}`}
        </Text>
        {d.status === 'open' && (
          <Stack gap="xs" mt="md">
            <Text size="sm">
              {d.refused.length > 0
                ? 'Some changes were refused, so this dream waits for you: accept to merge the changes below, or reject it. What you write is read by later dreams.'
                : 'This dream waits for review: accept to merge the changes below, or reject it. What you write is read by later dreams.'}
            </Text>
            <SaveLock save={review} gap="xs">
              <Textarea placeholder="Optional: why, or what to do differently next time" value={text} onChange={(e) => setText(e.currentTarget.value)} autosize minRows={2} />
              <Group gap="xs">
                <Button size="xs" color="teal" leftSection={<IconCheck size={14} />} loading={review.isPending && review.variables?.verdict === 'accept'}
                  disabled={d.accepted.length === 0} onClick={() => send('accept')}>Accept {d.accepted.length} change{d.accepted.length === 1 ? '' : 's'}</Button>
                <Button size="xs" color="red" variant="light" leftSection={<IconX size={14} />} loading={review.isPending && review.variables?.verdict === 'reject'}
                  onClick={() => send('reject')}>Reject</Button>
                <Button size="xs" variant="default" leftSection={<IconMessage size={14} />} loading={review.isPending && review.variables?.verdict === 'comment'}
                  disabled={!text.trim()} onClick={() => send('comment')}>Comment</Button>
              </Group>
            </SaveLock>
            <ErrorAlert error={review.error} />
          </Stack>
        )}
      </Card>

      <Section title={`Changes (${d.accepted.length})`} empty="It changed nothing.">
        {d.accepted.map((op, i) => <OpCard key={i} op={op} evidence={evidence} operator={operator} />)}
      </Section>
      {d.refused.length > 0 && (
        <Section title={`Refused by the guardrails (${d.refused.length})`}>
          {d.refused.map((r, i) => <OpCard key={i} op={r.op} why={r.reason} evidence={evidence} operator={operator} />)}
        </Section>
      )}
      {d.found.length > 0 && (
        <Section title={`Findings (${d.found.length})`}>
          {d.found.map((f, i) => (
            <Card key={i} withBorder padding="sm">
              <Group gap="xs" mb={4}><Badge size="xs" variant="light">{f.kind.replace('_', ' ')}</Badge></Group>
              <Text size="sm">{f.text}</Text>
              <Refs refs={f.evidence ?? []} evidence={evidence} operator={operator} />
            </Card>
          ))}
        </Section>
      )}
      {d.feedback.length > 0 && (
        <Section title="Review">
          {d.feedback.map((f) => (
            <Text key={f.id} size="sm"><b>{f.author || 'someone'}</b> {f.verdict} {fmtDateTime(f.at)}{f.text && `: ${f.text}`}</Text>
          ))}
        </Section>
      )}
      <Section title={`What it learned from (${d.learned.length})`} empty="No new conversation since the dream before.">
        {d.learned.map((e) => (
          <Group key={e.id} gap="xs" wrap="nowrap" align="flex-start">
            <Text size="xs" c="dimmed" style={{ ...num, whiteSpace: 'nowrap' }}>{fmtDateTime(e.at)}</Text>
            <Text size="sm" style={{ flex: 1 }}>{e.text}</Text>
            {e.conversation && <AnchorLink to="/conversations/$conversationId" params={{ conversationId: e.conversation }} size="xs">open</AnchorLink>}
          </Group>
        ))}
      </Section>
    </Stack>
  )
}

function Section({ title, empty, children }: { title: string; empty?: string; children: React.ReactNode }) {
  const has = Array.isArray(children) ? children.length > 0 : !!children
  return (
    <Stack gap="xs">
      <Text size="sm" fw={600}>{title}</Text>
      {has ? children : <Text size="sm" c="dimmed">{empty}</Text>}
    </Stack>
  )
}

const KIND_COLOR: Record<string, string> = { create: 'teal', update: 'blue', delete: 'red', move: 'grape', merge: 'violet', flag: 'yellow' }

function OpCard({ op, why, evidence, operator }: { op: Op; why?: string; evidence: Map<string, Schemas['MemoryEvidence']>; operator: string }) {
  const [open, setOpen] = useState(false)
  return (
    <Card withBorder padding="sm">
      <Group gap="xs" wrap="nowrap">
        <Badge size="xs" color={KIND_COLOR[op.kind] ?? 'gray'} variant="light">{op.kind}</Badge>
        <Code>{op.path}</Code>
        {op.from && op.from.length > 0 && <Text size="xs" c="dimmed">from {op.from.join(', ')}</Text>}
        {op.flag && <Badge size="xs" variant="outline">{op.flag}</Badge>}
      </Group>
      {op.reason && <Text size="sm" mt={4}>{op.reason}</Text>}
      {why && <Text size="sm" c="red" mt={4}>Refused: {why}</Text>}
      <Refs refs={op.evidence ?? []} evidence={evidence} operator={operator} />
      {op.content && (
        <>
          <UnstyledButton onClick={() => setOpen((o) => !o)} mt={6} aria-expanded={open}>
            <Group gap={4}>{open ? <IconChevronDown size={12} /> : <IconChevronRight size={12} />}<Text size="xs" c="dimmed">The note it writes</Text></Group>
          </UnstyledButton>
          <Collapse expanded={open}><CodeView code={op.content} lang="markdown" mah={360} /></Collapse>
        </>
      )}
    </Card>
  )
}

/** A change's citations: quotes from what was said (with a link to the conversation), or the notes it rests on. */
function Refs({ refs, evidence, operator }: { refs: Schemas['MemoryRef'][]; evidence: Map<string, Schemas['MemoryEvidence']>; operator: string }) {
  if (refs.length === 0) return null
  return (
    <Stack gap={4} mt={6}>
      {refs.map((r, i) => {
        const e = evidence.get(r.id)
        const note = r.id.startsWith('memory:') ? r.id.slice('memory:'.length) : undefined
        return (
          <Group key={i} gap="xs" wrap="nowrap" align="flex-start">
            <Text size="xs" className={classes.quote} style={{ flex: 1 }}>{r.quote || e?.text || r.id}</Text>
            {e?.conversation && <AnchorLink to="/conversations/$conversationId" params={{ conversationId: e.conversation }} size="xs">said {fmtDateTime(e.at)}</AnchorLink>}
            {note && <AnchorLink to="/memory" search={{ operator, note }} size="xs">note</AnchorLink>}
          </Group>
        )
      })}
    </Stack>
  )
}
