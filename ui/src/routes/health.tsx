import { Badge, Button, Card, Group, Stack, Table, Text, Tooltip } from '@mantine/core'
import { IconRefresh } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { api, unwrap, type Schemas } from '@/api/client'
import { ErrorAlert } from '@/components/ErrorAlert'
import { McpHealthTable } from '@/components/mcp/McpStatus'
import { PageHeader } from '@/components/PageHeader'
import { fmtAgo, fmtDateTime } from '@/lib/format'

export const Route = createFileRoute('/health')({ component: Health })

type View = Schemas['ObsHealthView']

const key = ['health']

const COLOR: Record<string, string> = { ok: 'location', ready: 'location', degraded: 'yellow', failed: 'urgent', starting: 'gray', stopping: 'gray', unknown: 'gray' }

function State({ s }: { s: string }) {
  return <Badge variant="light" color={COLOR[s] ?? 'gray'}>{s}</Badge>
}

/** The server's health checks (docs/console.md, "Health and metrics"). */
function Health() {
  const qc = useQueryClient()
  const q = useQuery({ queryKey: key, queryFn: async ({ signal }) => unwrap(await api.GET('/health', { signal })), refetchInterval: 15_000 })
  const refresh = useMutation({
    mutationFn: async () => unwrap(await api.GET('/health', { params: { query: { refresh: true } } })),
    onSuccess: (v) => qc.setQueryData<View>(key, v),
  })
  const v = q.data
  return (
    <>
      <PageHeader title="Health" description="What the server depends on, checked every 15 seconds. Prometheus scrapes /metrics with an API token holding metrics:read."
        actions={<Button variant="default" leftSection={<IconRefresh size={14} />} loading={refresh.isPending} onClick={() => refresh.mutate()}>Check now</Button>} />
      <ErrorAlert error={q.error ?? refresh.error} />
      {v && (
        <Stack>
          <Group gap="xs">
            <Text size="sm">Overall</Text>
            <State s={v.status} />
            {v.checked_at && <Text size="xs" c="dimmed">checked {fmtAgo(v.checked_at)}</Text>}
          </Group>
          <Card p={0}>
            <Table>
              <Table.Thead>
                <Table.Tr><Table.Th>Check</Table.Th><Table.Th>State</Table.Th><Table.Th>Since</Table.Th><Table.Th>Detail</Table.Th><Table.Th>Last error</Table.Th></Table.Tr>
              </Table.Thead>
              <Table.Tbody>
                {v.checks.map((c) => (
                  <Table.Tr key={c.name}>
                    <Table.Td><Text size="sm" className="mono">{c.name}</Text>{c.required && <Text size="xs" c="dimmed">required</Text>}</Table.Td>
                    <Table.Td><State s={c.status} />{c.code && <Text size="xs" c="dimmed" className="mono">{c.code}</Text>}</Table.Td>
                    <Table.Td><Tooltip label={fmtDateTime(c.since)}><Text size="xs" c="dimmed">{fmtAgo(c.since)}</Text></Tooltip></Table.Td>
                    <Table.Td><Text size="xs">{c.detail || '—'}</Text></Table.Td>
                    <Table.Td>
                      {c.last_error ? <><Text size="xs">{c.last_error}</Text><Text size="xs" c="dimmed">{fmtAgo(c.last_error_at)}</Text></> : <Text size="xs" c="dimmed">—</Text>}
                    </Table.Td>
                  </Table.Tr>
                ))}
              </Table.Tbody>
            </Table>
          </Card>
          <Text fw={600} size="sm">MCP servers</Text>
          <Text size="xs" c="dimmed">Checked from this host every 5 minutes and after a change; stdio servers only when tested.</Text>
          <McpHealthTable />
          <Text fw={600} size="sm">Recent changes</Text>
          {v.changes.length === 0 ? <Text size="sm" c="dimmed">No check has changed since the server started.</Text> : (
            <Card p={0}>
              <Table>
                <Table.Tbody>
                  {v.changes.map((c, i) => (
                    <Table.Tr key={`${c.at}-${c.name}-${i}`}>
                      <Table.Td><Text size="xs" c="dimmed">{fmtDateTime(c.at)}</Text></Table.Td>
                      <Table.Td><Text size="sm" className="mono">{c.name}</Text></Table.Td>
                      <Table.Td><Group gap={4}><State s={c.from} />→<State s={c.to} /></Group></Table.Td>
                      <Table.Td><Text size="xs">{c.detail}</Text></Table.Td>
                    </Table.Tr>
                  ))}
                </Table.Tbody>
              </Table>
            </Card>
          )}
        </Stack>
      )}
    </>
  )
}
