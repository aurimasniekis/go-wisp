import { Alert, Badge, Button, Card, Group, Stack, Table, Text, Tooltip } from '@mantine/core'
import { IconPlugConnected } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, unwrap, type Schemas } from '@/api/client'
import { ErrorAlert } from '@/components/ErrorAlert'
import { fmtAgo, fmtDateTime } from '@/lib/format'

export type McpResult = Schemas['McpcheckResult']

export const mcpKey = ['health', 'mcp']

const COLOR: Record<string, string> = { ok: 'location', failed: 'urgent', missing_secret: 'yellow', untested: 'gray' }
const LABEL: Record<string, string> = { ok: 'ok', failed: 'failed', missing_secret: 'missing secret', untested: 'not tested' }

/** The MCP servers' last checks (GET /health/mcp), every 30 seconds. */
export function useMcpHealth() {
  return useQuery({ queryKey: mcpKey, queryFn: async ({ signal }) => unwrap(await api.GET('/health/mcp', { signal })) ?? [], refetchInterval: 30_000 })
}

/** Checks one server now and folds the result into the list. */
export function useMcpCheck() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (name: string) => unwrap(await api.POST('/config/mcp_server/{id}/check', { params: { path: { id: name } } })),
    onSuccess: (r) => qc.setQueryData<McpResult[]>(mcpKey, (all) => [...(all ?? []).filter((x) => x.name !== r.name), r].sort((a, b) => a.name.localeCompare(b.name))),
  })
}

export function McpState({ r }: { r?: McpResult }) {
  if (!r) return <Badge variant="light" color="gray">not checked</Badge>
  const badge = <Badge variant="light" color={COLOR[r.state] ?? 'gray'}>{LABEL[r.state] ?? r.state}</Badge>
  return r.error ? <Tooltip label={r.error} multiline maw={420}>{badge}</Tooltip> : badge
}

/** A server's last check, with a button to check it now (the MCP server editor). */
export function McpCheckPanel({ name }: { name: string }) {
  const q = useMcpHealth()
  const check = useMcpCheck()
  const r = check.data?.name === name ? check.data : q.data?.find((x) => x.name === name)
  return (
    <Card withBorder mb="md">
      <Stack gap="xs">
        <Group justify="space-between">
          <Group gap="xs"><Text fw={600} size="sm">Connection</Text><McpState r={r} /></Group>
          <Button size="xs" variant="default" leftSection={<IconPlugConnected size={14} />} loading={check.isPending} onClick={() => check.mutate(name)}>Test</Button>
        </Group>
        <ErrorAlert error={check.error} />
        {r && <McpDetail r={r} />}
      </Stack>
    </Card>
  )
}

function McpDetail({ r }: { r: McpResult }) {
  return (
    <Stack gap={6}>
      {r.checked_at && (
        <Text size="xs" c="dimmed">
          Checked <Tooltip label={fmtDateTime(r.checked_at)}><span>{fmtAgo(r.checked_at)}</span></Tooltip>
          {r.latency_ms ? ` in ${r.latency_ms} ms` : ''}{r.on_host ? ', on this host' : ''}.
        </Text>
      )}
      {r.on_host && <Text size="xs" c="dimmed">A stdio server is tested by running its command here; the brain runs it in its container, which may differ.</Text>}
      {r.error && <Alert color={r.state === 'missing_secret' ? 'yellow' : 'urgent'} p="xs"><Text size="xs">{r.error}</Text></Alert>}
      {(r.tools ?? []).length > 0 && (
        <Group gap={4}>{(r.tools ?? []).map((t) => <Badge key={t} variant="default" tt="none" className="mono">{t}</Badge>)}</Group>
      )}
      <Text size="xs" c="dimmed">Used by: {(r.used_by ?? []).length ? (r.used_by ?? []).join(', ') : 'nothing'}</Text>
    </Stack>
  )
}

/** Every MCP server's health, for the Health page. */
export function McpHealthTable() {
  const q = useMcpHealth()
  const check = useMcpCheck()
  const rows = q.data ?? []
  return (
    <Stack gap="xs">
      <ErrorAlert error={q.error ?? check.error} />
      {rows.length === 0 ? <Text size="sm" c="dimmed">{q.isPending ? 'Loading…' : 'No MCP servers are set up.'}</Text> : (
        <Card p={0}>
          <Table aria-label="MCP servers">
            <Table.Thead>
              <Table.Tr><Table.Th>Server</Table.Th><Table.Th>State</Table.Th><Table.Th>Tools</Table.Th><Table.Th>Used by</Table.Th><Table.Th>Checked</Table.Th><Table.Th /></Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {rows.map((r) => (
                <Table.Tr key={r.name}>
                  <Table.Td>
                    <Text size="sm" className="mono">{r.name}</Text>
                    <Text size="xs" c="dimmed" className="mono" lineClamp={1}>{r.transport} {r.target}</Text>
                  </Table.Td>
                  <Table.Td><McpState r={r} />{r.error && <Text size="xs" c="dimmed" lineClamp={2} maw={320}>{r.error}</Text>}</Table.Td>
                  <Table.Td><Text size="sm">{r.state === 'ok' ? (r.tools ?? []).length : '—'}</Text></Table.Td>
                  <Table.Td><Text size="xs">{(r.used_by ?? []).join(', ') || '—'}</Text></Table.Td>
                  <Table.Td>
                    {r.checked_at ? <Tooltip label={fmtDateTime(r.checked_at)}><Text size="xs" c="dimmed">{fmtAgo(r.checked_at)}{r.latency_ms ? ` · ${r.latency_ms} ms` : ''}</Text></Tooltip> : <Text size="xs" c="dimmed">—</Text>}
                  </Table.Td>
                  <Table.Td>
                    <Button size="compact-xs" variant="default" loading={check.isPending && check.variables === r.name} onClick={() => check.mutate(r.name)}>Test</Button>
                  </Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Card>
      )}
    </Stack>
  )
}
