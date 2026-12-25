import { Alert, Badge, Button, Card, Code, Group, Select, Table, Text, TextInput, Tooltip } from '@mantine/core'
import { useDebouncedValue } from '@mantine/hooks'
import { IconShieldCheck } from '@tabler/icons-react'
import { useInfiniteQuery, useMutation } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { Fragment, useState } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { ProblemAlert } from '@/components/ProblemAlert'
import { fmtAgo, fmtDateTime } from '@/lib/format'

export const Route = createFileRoute('/audit')({ component: Audit })

type Outcome = 'success' | 'failure' | 'denied'
const OUTCOME_COLOR: Record<string, string> = { success: 'location', failure: 'urgent', denied: 'time' }

/** The audit log (docs/console.md, "Audit"): sign-ins and every write through the API and Terralink, newest first. */
function Audit() {
  const [action, setAction] = useState('')
  const [outcome, setOutcome] = useState<Outcome | null>(null)
  const [target, setTarget] = useState('')
  const [open, setOpen] = useState<string | null>(null)
  const [actionQ] = useDebouncedValue(action.trim(), 300)
  const [targetQ] = useDebouncedValue(target.trim(), 300)
  const query = { action: actionQ || undefined, outcome: outcome ?? undefined, target_kind: targetQ || undefined, limit: 100 }
  const q = useInfiniteQuery({
    queryKey: ['audit', query],
    initialPageParam: '',
    getNextPageParam: (last: { next_before?: string }) => last.next_before || undefined,
    queryFn: async ({ pageParam, signal }) => unwrap(await api.GET('/audit', { params: { query: { ...query, before: pageParam || undefined } }, signal })),
  })
  const verify = useMutation({ mutationFn: async () => unwrap(await api.GET('/audit/verify')) })
  const rows = q.data?.pages.flatMap((p) => p.items) ?? []

  return (
    <>
      <PageHeader title="Audit" description="Who did what, and when: sign-ins and every change through the API and Terralink, in a tamper-evident chain."
        actions={<Button variant="default" leftSection={<IconShieldCheck size={14} />} loading={verify.isPending} onClick={() => verify.mutate()}>Verify the chain</Button>} />
      {verify.data && <VerifyResult res={verify.data} />}
      <ProblemAlert error={verify.error} />
      <Card>
        <Group gap="sm" mb="sm" align="flex-end">
          <TextInput label="Action" placeholder="user.login, api.put-resource…" value={action} onChange={(e) => setAction(e.currentTarget.value)} w={240} className="mono" />
          <TextInput label="Target" placeholder="config, secrets, accounts…" value={target} onChange={(e) => setTarget(e.currentTarget.value)} w={200} />
          <Select label="Outcome" placeholder="Any" clearable value={outcome} onChange={(v) => setOutcome(v as Outcome | null)} w={140}
            data={[{ value: 'success', label: 'Success' }, { value: 'failure', label: 'Failure' }, { value: 'denied', label: 'Denied' }]} />
        </Group>
        <ErrorAlert error={q.error} />
        {q.isSuccess && rows.length === 0 && <Text size="sm" c="dimmed">No events{actionQ || outcome || targetQ ? ' match' : ' yet'}.</Text>}
        {rows.length > 0 && (
          <Table.ScrollContainer minWidth={860}>
            <Table highlightOnHover verticalSpacing={6}>
              <Table.Thead>
                <Table.Tr>
                  <Table.Th>When</Table.Th>
                  <Table.Th>Who</Table.Th>
                  <Table.Th>Action</Table.Th>
                  <Table.Th>Target</Table.Th>
                  <Table.Th>Outcome</Table.Th>
                  <Table.Th>From</Table.Th>
                </Table.Tr>
              </Table.Thead>
              <Table.Tbody>
                {rows.map((e) => (
                  <Fragment key={e.id}>
                    <Table.Tr style={{ cursor: 'pointer' }} onClick={() => setOpen(open === e.id ? null : e.id)} aria-expanded={open === e.id}>
                      <Table.Td><Tooltip label={fmtDateTime(e.time)}><Text size="xs" c="dimmed">{fmtAgo(e.time)}</Text></Tooltip></Table.Td>
                      <Table.Td>
                        <Group gap={4} wrap="nowrap">
                          <Text size="sm">{e.actor.name || e.actor.id || e.actor.kind || 'someone'}</Text>
                          {e.actor.kind && e.actor.kind !== 'user' && <Badge size="xs" variant="default">{e.actor.kind}</Badge>}
                        </Group>
                      </Table.Td>
                      <Table.Td><Text size="sm" className="mono">{e.action}</Text></Table.Td>
                      <Table.Td><Text size="sm" className="mono">{[e.target.kind, e.target.id || e.target.name].filter(Boolean).join(' ')}</Text></Table.Td>
                      <Table.Td>
                        <Group gap={4} wrap="nowrap">
                          <Badge size="xs" variant="light" color={OUTCOME_COLOR[e.outcome] ?? 'gray'}>{e.outcome}</Badge>
                          {e.reason && <Text size="xs" c="dimmed" lineClamp={1}>{e.reason}</Text>}
                        </Group>
                      </Table.Td>
                      <Table.Td><Text size="xs" c="dimmed">{[e.via, e.ip].filter(Boolean).join(' · ')}</Text></Table.Td>
                    </Table.Tr>
                    {open === e.id && (
                      <Table.Tr>
                        <Table.Td colSpan={6}>
                          <Text size="xs" c="dimmed">#{e.seq} · {fmtDateTime(e.time)}{e.request_id ? ` · request ${e.request_id}` : ''}{e.user_agent ? ` · ${e.user_agent}` : ''}</Text>
                          {e.unreadable && <Text size="xs" c="urgent.4">The details could not be opened (the key is gone).</Text>}
                          {e.details && <Code block mt={4}>{JSON.stringify(e.details, null, 2)}</Code>}
                        </Table.Td>
                      </Table.Tr>
                    )}
                  </Fragment>
                ))}
              </Table.Tbody>
            </Table>
          </Table.ScrollContainer>
        )}
        {q.hasNextPage && <Group justify="center" mt="sm"><Button variant="default" size="xs" loading={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>Load more</Button></Group>}
      </Card>
    </>
  )
}

function VerifyResult({ res }: { res: Schemas['AuditCheck'] }) {
  const before = res.before_upgrade
  return (
    <>
      <ChainResult res={res} />
      {before && <BeforeUpgrade before={before} />}
      {before?.archive_problem && (
        <Alert color="urgent" title="The old log was changed or is missing" mb="md">
          It is no longer what was converted: {before.archive_problem}. Someone with write access to the database changed it.
        </Alert>
      )}
      {before?.archive_unchecked && (
        <Alert color="time" title="The old log could not be checked" mb="md">
          Whether it is still what was converted is not known: {before.archive_unchecked}.
        </Alert>
      )}
    </>
  )
}

/** The check of the log an older wisp kept, from when it was converted: the chain made from it is intact also when it wasn't. */
function BeforeUpgrade({ before }: { before: Schemas['AuditlogBeforeUpgrade'] }) {
  const when = before.at ? ` on ${fmtDateTime(before.at)}` : ''
  const head = before.head_seq ? <> Its last event was #{before.head_seq}, with the hash <Code>{before.head_hash}</Code>.</> : null
  if (before.ok) {
    return (
      <Alert color="gray" title="Before the upgrade the log was intact" mb="md">
        It was converted to this chain{when}, with {before.events ?? 0} event{before.events === 1 ? '' : 's'}.{head}
      </Alert>
    )
  }
  return (
    <Alert color="urgent" title="Before the upgrade the log was damaged" mb="md">
      Found when it was converted to this chain{when}: {before.problem}. The check above can&apos;t show this.{before.archive_problem || before.archive_unchecked ? '' : ' The old log is kept in the database.'}{head}
    </Alert>
  )
}

function ChainResult({ res }: { res: Schemas['AuditCheck'] }) {
  if (res.ok) {
    return (
      <Alert color="location" title={res.before_upgrade ? 'The chain is intact since the upgrade' : 'The chain is intact'} mb="md" icon={<IconShieldCheck size={16} />}>
        {res.events} event{res.events === 1 ? '' : 's'}, none edited, removed or reordered{res.pruned_through ? ` (pruned through #${res.pruned_through})` : ''}.
      </Alert>
    )
  }
  return (
    <Alert color="urgent" title="The chain is broken" mb="md">
      At event #{res.broken_at}: {res.problem}. Someone with write access to the database changed the log.
    </Alert>
  )
}
