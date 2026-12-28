import { ActionIcon, Alert, Button, Checkbox, Code, CopyButton, Group, Modal, Radio, Select, Stack, Table, Text, TextInput, Tooltip } from '@mantine/core'
import { IconCheck, IconCopy, IconPlus, IconTrash } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useState } from 'react'
import { auth, type IssuedToken, type Permission, type TokenInfo } from '@/api/auth'
import { ConfirmModal } from '@/components/ConfirmModal'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { ProblemAlert } from '@/components/ProblemAlert'
import { SaveLock } from '@/components/SaveLock'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyLost, notifyOk } from '@/lib/notify'
import { withStepUp } from '@/lib/stepUp'
import { useGone } from '@/lib/useGone'
import { useHeld } from '@/lib/unsaved'

export const Route = createFileRoute('/tokens')({ component: Tokens })

const tokensKey = ['auth', 'tokens']

/**
 * The API's areas: a request needs `<area>:read` for GET and `<area>:write` for anything else (docs/console.md,
 * "Accounts and sign-in").
 */
const AREAS: { area: string; label: string }[] = [
  { area: 'config', label: 'Configuration' },
  { area: 'prompts', label: 'Prompts' },
  { area: 'secrets', label: 'Secrets' },
  { area: 'conversations', label: 'Conversations' },
  { area: 'feedback', label: 'Feedback' },
  { area: 'playground', label: 'Playground' },
  { area: 'system', label: 'System status' },
  { area: 'watch', label: 'Live changes' },
  { area: 'accounts', label: 'Accounts' },
  { area: 'voice', label: 'Voice' },
  { area: 'audio', label: 'Audio (recordings and voice lines)' },
  { area: 'health', label: 'Health' },
  { area: 'metrics', label: 'Metrics (Prometheus)' },
  { area: 'workers', label: 'Workers (their terminals and recordings)' },
  { area: 'telegram', label: 'Telegram (the account and its login)' },
  { area: 'app', label: "iOS app (its chat, what is said on Telegram and in the web chat, and what the brain's tools were given and answered, and the workers' terminals, secrets included)" },
]

/** Terraform's provider: the Terralink endpoints and their discovery document. */
const TERRALINK: Permission[] = [
  { object: 'terralink', action: 'read' },
  { object: 'terralink', action: 'write' },
  { object: '.well-known', action: 'read' },
]

const EXPIRY = [
  { value: String(7 * 86400), label: '7 days' },
  { value: String(30 * 86400), label: '30 days' },
  { value: String(90 * 86400), label: '90 days' },
  { value: String(365 * 86400), label: '1 year' },
]

function scopeText(perms: Permission[]): string {
  if (perms.length === 0 || perms.some((p) => p.object === '*' && p.action === '*')) return 'everything'
  return perms.map((p) => `${p.object}:${p.action}`).join(', ')
}

const when = (v: string | null) =>
  v ? <Tooltip label={fmtDateTime(v)}><Text size="xs" c="dimmed">{fmtAgo(v)}</Text></Tooltip> : <Text size="xs" c="dimmed">never</Text>

/** The signed-in account's API tokens (for scripts and Terraform). A new token is shown once. */
function Tokens() {
  const qc = useQueryClient()
  const q = useQuery({ queryKey: tokensKey, queryFn: auth.tokens })
  const [creating, setCreating] = useState(false)
  const [issued, setIssued] = useState<IssuedToken | null>(null)
  const [revoking, setRevoking] = useState<TokenInfo | null>(null)
  const gone = useGone()
  // A held page is signed out: a value shown once is not left on it.
  const held = useHeld()
  const revoke = useMutation({
    mutationFn: (t: TokenInfo) => auth.revokeToken(t.id),
    onSuccess: (_, t) => {
      notifyOk(`Revoked ${t.name}`)
      closeFor(t)
      void qc.invalidateQueries({ queryKey: tokensKey })
    },
    onError: (_, t) => closeFor(t), // the page shows why
  })
  // The dialog may be for another token by the time the answer comes.
  const closeFor = (t: TokenInfo) => setRevoking((r) => (r?.id === t.id ? null : r))

  const columns: ColumnDef<TokenInfo>[] = [
    { header: 'Name', accessorKey: 'name', cell: (c) => <Text size="sm">{c.getValue<string>()}</Text> },
    { header: 'Token', accessorKey: 'hint', size: 140, cell: (c) => <Text className="mono" size="xs" c="dimmed">{c.getValue<string>()}…</Text> },
    { id: 'scope', header: 'Scope', accessorFn: (t) => scopeText(t.permissions), cell: (c) => <Text size="xs">{c.getValue<string>()}</Text> },
    { header: 'Last used', accessorKey: 'last_used_at', size: 120, cell: (c) => when(c.getValue<string | null>()) },
    { header: 'Expires', accessorKey: 'expires_at', size: 120, cell: (c) => when(c.getValue<string | null>()) },
    {
      id: 'actions', header: '', size: 50, enableSorting: false,
      cell: (c) => (
        <Tooltip label="Revoke">
          <ActionIcon variant="subtle" color="urgent" aria-label={`Revoke ${c.row.original.name}`} onClick={() => setRevoking(c.row.original)}>
            <IconTrash size={14} />
          </ActionIcon>
        </Tooltip>
      ),
    },
  ]
  return (
    <>
      <PageHeader title="API tokens" description="Your tokens for scripts, the API and Terraform. Each acts as you, within its scope." hub="access"
        actions={<Button leftSection={<IconPlus size={14} />} onClick={() => setCreating(true)}>New token</Button>} />
      {issued && !held && <IssuedAlert token={issued} onDone={() => setIssued(null)} />}
      <ErrorAlert error={q.error} />
      <ProblemAlert error={revoke.error} />
      <DataTable view="tokens" data={q.data ?? []} columns={columns} caption="API tokens" getRowId={(t) => t.id} defaultSort={[{ id: 'name', desc: false }]}
        empty={q.isPending ? 'Loading…' : 'No tokens yet.'} />
      {creating && (
        <NewToken
          onClose={() => setCreating(false)}
          onIssued={(t) => {
            if (gone.current) notifyLost(`Token ${t.name} was created but its value was not shown: revoke it and create another.`)
            else setIssued(t)
            void qc.invalidateQueries({ queryKey: tokensKey })
          }}
        />
      )}
      <ConfirmModal opened={!!revoking} onClose={() => setRevoking(null)} title={`Revoke ${revoking?.name ?? 'token'}?`} confirmLabel="Revoke" color="urgent"
        loading={revoke.isPending} onConfirm={() => revoking && revoke.mutate(revoking)}>
        <Text size="sm">Whatever uses it stops working at once.</Text>
      </ConfirmModal>
    </>
  )
}

function IssuedAlert({ token, onDone }: { token: IssuedToken; onDone: () => void }) {
  return (
    <Alert color="location" title={`Token ${token.name} created`} mb="md" withCloseButton onClose={onDone} closeButtonLabel="Dismiss">
      <Text size="sm" mb="xs">Copy it now: it is not shown again.</Text>
      <Group gap="xs" wrap="nowrap">
        <Code style={{ wordBreak: 'break-all' }}>{token.token}</Code>
        <CopyButton value={token.token}>
          {({ copied, copy }) => (
            <ActionIcon variant="default" aria-label="Copy the token" onClick={copy}>{copied ? <IconCheck size={14} /> : <IconCopy size={14} />}</ActionIcon>
          )}
        </CopyButton>
      </Group>
    </Alert>
  )
}

type Scope = 'all' | 'terralink' | 'pick'

function NewToken({ onClose, onIssued }: { onClose: () => void; onIssued: (t: IssuedToken) => void }) {
  const [name, setName] = useState('')
  const [scope, setScope] = useState<Scope>('all')
  const [picked, setPicked] = useState<Record<string, 'read' | 'write' | undefined>>({})
  const [expiry, setExpiry] = useState(String(30 * 86400))
  const permissions = (): Permission[] | undefined => {
    if (scope === 'all') return undefined
    if (scope === 'terralink') return TERRALINK
    return Object.entries(picked).flatMap(([area, level]): Permission[] =>
      level === 'write' ? [{ object: area, action: 'read' }, { object: area, action: 'write' }] : level === 'read' ? [{ object: area, action: 'read' }] : [],
    )
  }
  const issue = useMutation({
    gcTime: 1_000, // the answer holds the token
    mutationFn: (body: Parameters<typeof auth.issueToken>[0]) => withStepUp(() => auth.issueToken(body)),
    // Also after the dialog is gone: the token is shown only now.
    onSuccess: onIssued,
  })
  const empty = scope === 'pick' && !Object.values(picked).some(Boolean)
  return (
    <Modal opened onClose={onClose} title="New API token" centered size="lg">
      <form
        onSubmit={(e) => {
          e.preventDefault()
          issue.mutate({ name: name.trim(), permissions: permissions(), expires_in: Number(expiry) }, { onSuccess: onClose })
        }}
      >
        <Stack gap="sm">
          <SaveLock save={issue}>
            <TextInput label="Name" description="What uses it, such as terraform or a script's name" value={name} onChange={(e) => setName(e.currentTarget.value)} data-autofocus required />
            <Radio.Group label="Scope" value={scope} onChange={(v) => setScope(v as Scope)}>
              <Stack gap={6} mt={4}>
                <Radio value="all" label="Everything your account can do" />
                <Radio value="terralink" label="Terraform (Terralink)" />
                <Radio value="pick" label="Chosen areas" />
              </Stack>
            </Radio.Group>
            {scope === 'pick' && (
              <Table verticalSpacing={2} aria-label="Areas">
                <Table.Tbody>
                  {AREAS.map(({ area, label }) => (
                    <Table.Tr key={area}>
                      <Table.Td><Text size="sm">{label}</Text></Table.Td>
                      <Table.Td>
                        <Checkbox size="xs" label="read" aria-label={`${label}: read`} checked={!!picked[area]}
                          onChange={(e) => setPicked({ ...picked, [area]: e.currentTarget.checked ? 'read' : undefined })} />
                      </Table.Td>
                      <Table.Td>
                        <Checkbox size="xs" label="write" aria-label={`${label}: write`} checked={picked[area] === 'write'}
                          onChange={(e) => setPicked({ ...picked, [area]: e.currentTarget.checked ? 'write' : picked[area] ? 'read' : undefined })} />
                      </Table.Td>
                    </Table.Tr>
                  ))}
                </Table.Tbody>
              </Table>
            )}
            <Select label="Expires after" data={EXPIRY} value={expiry} onChange={(v) => v && setExpiry(v)} allowDeselect={false} maw={200} />
          </SaveLock>
          <ProblemAlert error={issue.error} />
          <Group justify="flex-end" gap="xs">
            <Button variant="default" onClick={onClose}>Cancel</Button>
            <Button type="submit" loading={issue.isPending} disabled={!name.trim() || empty}>Create token</Button>
          </Group>
        </Stack>
      </form>
    </Modal>
  )
}
