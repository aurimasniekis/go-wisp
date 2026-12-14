import { Card, Table, Text } from '@mantine/core'
import { useQuery } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { api, unwrap } from '@/api/client'
import { AnchorLink } from '@/components/AnchorLink'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { PhaseBadge } from '@/components/terminal/WorkerCard'
import { fmtAgo, fmtDateTime } from '@/lib/format'

export const Route = createFileRoute('/workers/')({ component: Workers })

/** The brain's workers: Claude Code in recorded terminals (docs/brain.md, "Workers"). */
function Workers() {
  const q = useQuery({
    queryKey: ['workers'],
    queryFn: async ({ signal }) => unwrap(await api.GET('/workers', { signal })).items ?? [],
    refetchInterval: 10_000,
  })
  return (
    <>
      <PageHeader title="Workers" description="Claude Code sessions the brain started for jobs that need code, files or commands. Every terminal is recorded: watch it live or replay it." />
      <ErrorAlert error={q.error} />
      {q.data && q.data.length === 0 && <Text c="dimmed" size="sm">No worker has run yet.</Text>}
      {q.data && q.data.length > 0 && (
        <Card p={0}>
          <Table highlightOnHover>
            <Table.Thead>
              <Table.Tr><Table.Th>Worker</Table.Th><Table.Th>State</Table.Th><Table.Th>Goal</Table.Th><Table.Th>Operator</Table.Th><Table.Th>Started</Table.Th></Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {q.data.map((w) => (
                <Table.Tr key={w.id}>
                  <Table.Td><AnchorLink to="/workers/$workerId" params={{ workerId: w.id }} size="sm" className="mono">{w.id}</AnchorLink></Table.Td>
                  <Table.Td><PhaseBadge w={w} />{(w.pending ?? []).length > 0 && <Text size="xs" c="time.4">asks permission</Text>}</Table.Td>
                  <Table.Td><Text size="sm" lineClamp={2}>{w.goal}</Text>{w.repo && <Text size="xs" c="dimmed">in {w.repo}</Text>}</Table.Td>
                  <Table.Td><Text size="sm">{w.operator}</Text></Table.Td>
                  <Table.Td><Text size="xs" c="dimmed" title={fmtDateTime(w.started)}>{fmtAgo(w.started)}</Text></Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Card>
      )}
    </>
  )
}
