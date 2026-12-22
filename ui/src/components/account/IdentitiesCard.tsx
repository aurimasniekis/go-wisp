import { Badge, Button, Card, Group, Stack, Table, Text, Title } from '@mantine/core'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { auth, type IdentityInfo } from '@/api/auth'
import { useMe } from '@/api/queries'
import { ConfirmModal } from '@/components/ConfirmModal'
import { ProblemAlert } from '@/components/ProblemAlert'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyOk } from '@/lib/notify'
import { withStepUp } from '@/lib/stepUp'

const key = ['auth', 'identities'] as const

/**
 * The SSO identities that sign in to this account: link one from each provider (the provider asks you to sign in
 * again), or unlink one. Shown only while SSO is on.
 */
export function IdentitiesCard() {
  const me = useMe().data
  const providers = me?.providers ?? []
  const qc = useQueryClient()
  const q = useQuery({ queryKey: key, enabled: providers.length > 0, queryFn: () => auth.identities() })
  const [unlinking, setUnlinking] = useState<IdentityInfo | null>(null)
  const link = useMutation({ mutationFn: (provider: string) => withStepUp(() => auth.link(provider, '/account?linked=1')) })
  const unlink = useMutation({
    mutationFn: (id: string) => withStepUp(() => auth.unlink(id)),
    onError: (_, id) => closeFor(id), // the card shows why
    onSuccess: (_, id) => {
      notifyOk('Unlinked')
      closeFor(id)
      void qc.invalidateQueries({ queryKey: key })
    },
  })
  // The dialog may be for another identity by the time the answer comes.
  const closeFor = (id: string) => setUnlinking((u) => (u?.id === id ? null : u))
  if (providers.length === 0) return null
  const ids = q.data ?? []
  return (
    <Card p="md">
      <Stack gap="sm">
        <Title order={5}>Single sign-on</Title>
        <Text size="sm" c="dimmed">Identities that sign in to this account. Linking one asks the provider to sign you in again; an identity is matched by the provider's id for you, never by e-mail.</Text>
        <ProblemAlert error={q.error ?? link.error ?? unlink.error} />
        {ids.length === 0 && q.isSuccess && <Text size="sm">None linked.</Text>}
        {ids.length > 0 && (
          <Table verticalSpacing={6}>
            <Table.Tbody>
              {ids.map((i) => (
                <Table.Tr key={i.id}>
                  <Table.Td><Text size="sm" fw={500}>{i.label || i.provider || 'Unknown provider'}</Text></Table.Td>
                  <Table.Td><Text size="xs" c="dimmed" className="mono">{i.issuer}</Text></Table.Td>
                  <Table.Td><Text size="xs" c="dimmed" title={fmtDateTime(i.linked_at)}>linked {fmtAgo(i.linked_at)}</Text></Table.Td>
                  <Table.Td ta="right"><Button size="xs" variant="subtle" color="urgent" onClick={() => setUnlinking(i)}>Unlink</Button></Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        )}
        <Group gap="xs">
          {providers.map((p) => {
            const linked = ids.some((i) => i.provider === p.id)
            return (
              <Button key={p.id} size="xs" variant="default" loading={link.isPending && link.variables === p.id} onClick={() => link.mutate(p.id, { onSuccess: (r) => window.location.assign(r.url) })}
                rightSection={linked ? <Badge size="xs" variant="light">linked</Badge> : undefined}>
                Link {p.label || p.id}{linked ? ' again' : ''}
              </Button>
            )
          })}
        </Group>
      </Stack>
      <ConfirmModal opened={unlinking !== null} onClose={() => setUnlinking(null)} title={`Unlink ${unlinking?.label || unlinking?.provider || 'this identity'}?`}
        confirmLabel="Unlink" color="urgent" loading={unlink.isPending} onConfirm={() => unlinking && unlink.mutate(unlinking.id)}>
        <Text size="sm">It will no longer sign in to this account, and sessions that signed in with it end. Your password, or another identity, still works.</Text>
      </ConfirmModal>
    </Card>
  )
}
