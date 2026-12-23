import { Badge, Button, Card, Group, Table, Text, Title, Tooltip } from '@mantine/core'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { auth, type SessionInfo } from '@/api/auth'
import { ErrorAlert } from '@/components/ErrorAlert'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyError, notifyOk } from '@/lib/notify'

const sessionsKey = ['auth', 'sessions']

/** A browser in a few words, from its user agent. */
function browser(ua = ''): string {
  const name = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : /curl\//.test(ua) ? 'curl' : ''
  const os = /Mac OS X/.test(ua) ? 'macOS' : /Windows/.test(ua) ? 'Windows' : /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Linux/.test(ua) ? 'Linux' : ''
  return [name, os].filter(Boolean).join(' on ') || 'Unknown browser'
}

/** The account's signed-in browsers; any but this one can be signed out. */
export function SessionsCard() {
  const qc = useQueryClient()
  const q = useQuery({ queryKey: sessionsKey, queryFn: auth.sessions })
  const refresh = () => qc.invalidateQueries({ queryKey: sessionsKey })
  const revoke = useMutation({ meta: { saysErrors: true }, mutationFn: (s: SessionInfo) => auth.revokeSession(s.id), onSuccess: () => { notifyOk('Signed out'); void refresh() }, onError: (e) => notifyError(e) })
  const others = useMutation({
    meta: { saysErrors: true },
    mutationFn: auth.logoutOthers,
    onSuccess: (r) => { notifyOk(r.revoked === 1 ? 'Signed out 1 other session' : `Signed out ${r.revoked} other sessions`); void refresh() },
    onError: (e) => notifyError(e),
  })
  const list = q.data ?? []
  return (
    <Card p="md">
      <Group justify="space-between" mb="xs">
        <Title order={5}>Sessions</Title>
        <Button size="xs" variant="default" disabled={list.length < 2} loading={others.isPending} onClick={() => others.mutate()}>Sign out everywhere else</Button>
      </Group>
      <ErrorAlert error={q.error} />
      <Table verticalSpacing={6}>
        <Table.Thead>
          <Table.Tr>
            <Table.Th>Browser</Table.Th>
            <Table.Th>Signed in</Table.Th>
            <Table.Th>Last seen</Table.Th>
            <Table.Th />
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {list.map((s) => (
            <Table.Tr key={s.id}>
              <Table.Td>
                <Group gap={6}>
                  <Tooltip label={s.user_agent || '—'} multiline maw={360}><Text size="sm">{browser(s.user_agent)}</Text></Tooltip>
                  {s.current && <Badge size="xs" variant="light" color="location">this browser</Badge>}
                </Group>
                <Text size="xs" c="dimmed">{[s.ip, s.provider ? `via ${s.provider_label || s.provider}` : s.method].filter(Boolean).join(' · ')}</Text>
              </Table.Td>
              <Table.Td><Tooltip label={fmtDateTime(s.created_at)}><Text size="xs" c="dimmed">{fmtAgo(s.created_at)}</Text></Tooltip></Table.Td>
              <Table.Td><Tooltip label={fmtDateTime(s.last_seen_at)}><Text size="xs" c="dimmed">{fmtAgo(s.last_seen_at)}</Text></Tooltip></Table.Td>
              <Table.Td ta="right">
                {!s.current && <Button size="compact-xs" variant="subtle" color="urgent" onClick={() => revoke.mutate(s)}>Sign out</Button>}
              </Table.Td>
            </Table.Tr>
          ))}
        </Table.Tbody>
      </Table>
    </Card>
  )
}
