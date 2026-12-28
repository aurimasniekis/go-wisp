import { ActionIcon, Badge, Button, Checkbox, Divider, Drawer, Group, Modal, MultiSelect, PasswordInput, SegmentedControl, Stack, Table, Text, TextInput, Tooltip } from '@mantine/core'
import { IconPlus, IconTrash } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useState } from 'react'
import { api, check, unwrap, type Schemas } from '@/api/client'
import { useMe } from '@/api/queries'
import { ConfirmModal } from '@/components/ConfirmModal'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { ProblemAlert } from '@/components/ProblemAlert'
import { SaveLock } from '@/components/SaveLock'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyOk } from '@/lib/notify'
import { withStepUp } from '@/lib/stepUp'

export const Route = createFileRoute('/accounts')({ component: Accounts })

type Account = Schemas['AccountsAccount']

const accountsKey = ['accounts']
const MIN_PASSWORD = 10

function useAccounts() {
  return useQuery({ queryKey: accountsKey, queryFn: async ({ signal }) => unwrap(await api.GET('/accounts', { signal })).items })
}

/** Console accounts (admins only for now): who may sign in, how, and with what second factor. */
function Accounts() {
  const q = useAccounts()
  const [creating, setCreating] = useState(false)
  const [open, setOpen] = useState<string | null>(null)
  const columns: ColumnDef<Account>[] = [
    {
      header: 'Account', accessorKey: 'username',
      cell: (c) => (
        <Stack gap={0}>
          <Text size="sm">{c.row.original.display_name || c.row.original.username}</Text>
          <Text size="xs" c="dimmed" className="mono">{c.row.original.username}</Text>
        </Stack>
      ),
    },
    {
      header: 'Role', accessorKey: 'role', size: 140,
      cell: (c) => (
        <Group gap={4}>
          <Badge variant="light" color={c.getValue() === 'admin' ? undefined : 'gray'}>{c.getValue<string>()}</Badge>
          {c.getValue() === 'operator' && <Text size="xs" c="dimmed">{c.row.original.operators.join(', ') || 'no operators'}</Text>}
        </Group>
      ),
    },
    {
      id: 'signin', header: 'Signs in with', size: 170, accessorFn: (a) => [a.has_password ? 'password' : '', a.identities ? 'SSO' : ''].filter(Boolean).join(' + '),
      cell: (c) => <Text size="xs">{c.getValue<string>() || '—'}</Text>,
    },
    {
      header: 'Second factor', accessorKey: 'two_factor', size: 120,
      cell: (c) => <Badge size="sm" variant="light" color={c.getValue() ? 'location' : 'gray'}>{c.getValue() ? 'on' : 'off'}</Badge>,
    },
    {
      header: 'Created', accessorKey: 'created_at', size: 120,
      cell: (c) => <Tooltip label={fmtDateTime(c.getValue<string>())}><Text size="xs" c="dimmed">{fmtAgo(c.getValue<string>())}</Text></Tooltip>,
    },
  ]
  return (
    <>
      <PageHeader title="Accounts" description="Who may sign in to the console." hub="access"
        actions={<Button leftSection={<IconPlus size={14} />} onClick={() => setCreating(true)}>New account</Button>} />
      <ErrorAlert error={q.error} />
      <DataTable view="accounts" data={q.data ?? []} columns={columns} caption="Accounts" getRowId={(a) => a.id} defaultSort={[{ id: 'username', desc: false }]}
        empty={q.isPending ? 'Loading…' : 'No accounts.'} filterLabel="Filter accounts" onRowClick={(a) => setOpen(a.id)} rowLabel={(a) => `Open ${a.username}`} />
      {creating && <NewAccount onClose={() => setCreating(false)} />}
      <Drawer opened={!!open} onClose={() => setOpen(null)} position="right" size="md" title="Account">
        {open && <AccountDetail key={open} id={open} onDeleted={() => setOpen(null)} />}
      </Drawer>
    </>
  )
}

function NewAccount({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const [username, setUsername] = useState('')
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [ssoOnly, setSsoOnly] = useState(false)
  const create = useMutation({
    mutationFn: (body: Schemas['CreateInBody']) => withStepUp(async () => unwrap(await api.POST('/accounts', { body }))),
    // The cache keeps the variables as long as the form is shown: the password leaves them with the answer.
    onSettled: (_data, _error, body) => { body.password = '' },
    onSuccess: (a) => {
      notifyOk(`Added ${a.username}`)
      void qc.invalidateQueries({ queryKey: accountsKey })
    },
  })
  return (
    <Modal opened onClose={onClose} title="New account" centered>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          create.mutate({ username: username.trim(), display_name: name.trim() || undefined, ...(ssoOnly ? {} : { password }) }, { onSuccess: onClose })
        }}
      >
        <Stack gap="sm">
          <SaveLock save={create}>
            <TextInput label="User name" description="Lower case letters, digits, dots, dashes and underscores" value={username}
              onChange={(e) => setUsername(e.currentTarget.value)} data-autofocus required />
            <TextInput label="Display name" value={name} onChange={(e) => setName(e.currentTarget.value)} />
            <Checkbox label="Signs in through single sign-on only (no password)" checked={ssoOnly} onChange={(e) => setSsoOnly(e.currentTarget.checked)} />
            {!ssoOnly && (
              <PasswordInput label="Password" description={`At least ${MIN_PASSWORD} characters; they can change it on their account page`} autoComplete="new-password"
                value={password} onChange={(e) => setPassword(e.currentTarget.value)} required minLength={MIN_PASSWORD} />
            )}
          </SaveLock>
          <ProblemAlert error={create.error} />
          <Group justify="flex-end" gap="xs">
            <Button variant="default" onClick={onClose}>Cancel</Button>
            <Button type="submit" loading={create.isPending} disabled={!username.trim() || (!ssoOnly && password.length < MIN_PASSWORD)}>Add account</Button>
          </Group>
        </Stack>
      </form>
    </Modal>
  )
}

/** One account: its name, password, second factor, linked SSO identities, and deletion. */
function AccountDetail({ id, onDeleted }: { id: string; onDeleted: () => void }) {
  const qc = useQueryClient()
  const me = useMe().data
  const q = useQuery({ queryKey: [...accountsKey, id], queryFn: async ({ signal }) => unwrap(await api.GET('/accounts/{id}', { params: { path: { id } }, signal })) })
  const ids = useQuery({
    queryKey: [...accountsKey, id, 'identities'],
    queryFn: async ({ signal }) => unwrap(await api.GET('/accounts/{id}/identities', { params: { path: { id } }, signal })).items,
  })
  const refresh = () => qc.invalidateQueries({ queryKey: accountsKey })
  const [name, setName] = useState<string | null>(null)
  const [password, setPassword] = useState('')
  const [revokeTokens, setRevokeTokens] = useState(false)
  const [confirm, setConfirm] = useState<'reset' | 'delete' | null>(null)

  const rename = useMutation({
    mutationFn: async (display_name: string) => unwrap(await api.PATCH('/accounts/{id}', { params: { path: { id } }, body: { display_name } })),
    onSuccess: () => { notifyOk('Saved'); setName(null); void refresh() },
  })
  const setPw = useMutation({
    mutationFn: (body: { password: string; revoke_tokens?: boolean }) => withStepUp(async () => check(await api.POST('/accounts/{id}/password', { params: { path: { id } }, body }))),
    onSettled: (_data, _error, body) => { body.password = '' },
    onSuccess: (_data, body) => { notifyOk(body.revoke_tokens ? 'Password set; their sessions ended and their API tokens were revoked' : 'Password set; their sessions ended'); setPassword(''); setRevokeTokens(false); void refresh() },
  })
  const reset = useMutation({
    mutationFn: () => withStepUp(async () => check(await api.POST('/accounts/{id}/reset-2fa', { params: { path: { id } } }))),
    onSuccess: () => { notifyOk('Second factor removed'); closeFor('reset'); void refresh() },
    onError: () => closeFor('reset'), // the drawer shows why
  })
  const unlink = useMutation({
    mutationFn: (i: Schemas['AccountsIdentity']) =>
      withStepUp(async () => check(await api.DELETE('/accounts/{id}/identities', { params: { path: { id }, query: { issuer: i.issuer, subject: i.subject } } }))),
    onSuccess: () => notifyOk(me?.user?.id === id ? 'Unlinked; your other sessions ended' : 'Unlinked; their sessions ended'),
    // Also after an error: the identity can be gone with the sessions left.
    onSettled: () => void refresh(),
  })
  const remove = useMutation({
    mutationFn: () => withStepUp(async () => check(await api.DELETE('/accounts/{id}', { params: { path: { id } } }))),
    onSuccess: () => { notifyOk('Account deleted'); closeFor('delete'); void refresh() },
    onError: () => closeFor('delete'), // the drawer shows why
  })
  // The dialog may be the other one by the time the answer comes.
  const closeFor = (which: 'reset' | 'delete') => setConfirm((c) => (c === which ? null : c))

  const a = q.data
  if (!a) return <ErrorAlert error={q.error} />
  const self = me?.user?.id === a.id
  const shown = name ?? a.display_name
  return (
    <Stack gap="md">
      <Group gap="xs">
        <Text fw={600}>{a.username}</Text>
        <Badge variant="light">{a.role}</Badge>
        {self && <Badge variant="light" color="location">you</Badge>}
      </Group>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          rename.mutate(shown.trim())
        }}
      >
        <SaveLock save={rename}>
          <Group align="flex-end" gap="xs">
            <TextInput label="Display name" value={shown} onChange={(e) => setName(e.currentTarget.value)} style={{ flex: 1 }} />
            <Button type="submit" variant="default" loading={rename.isPending} disabled={name === null || name === a.display_name}>Save</Button>
          </Group>
        </SaveLock>
      </form>
      <ProblemAlert error={rename.error} />

      <Divider label="Access" labelPosition="left" />
      <AccessEditor key={`${a.id}:${a.role}:${a.operators.join()}`} account={a} onSaved={() => void refresh()} />

      <Divider label="Password" labelPosition="left" />
      {self ? (
        <Text size="sm" c="dimmed">Change your own password on your account page.</Text>
      ) : (
        <form
          onSubmit={(e) => {
            e.preventDefault()
            setPw.mutate({ password, ...(revokeTokens ? { revoke_tokens: true } : {}) })
          }}
        >
          <SaveLock save={setPw}>
            <Group align="flex-end" gap="xs">
              <PasswordInput label={a.has_password ? 'New password' : 'Set a password'} description={`At least ${MIN_PASSWORD} characters; ends their sessions`}
                autoComplete="new-password" value={password} onChange={(e) => setPassword(e.currentTarget.value)} style={{ flex: 1 }} />
              <Button type="submit" variant="default" loading={setPw.isPending} disabled={password.length < MIN_PASSWORD}>Set</Button>
            </Group>
            <Checkbox mt="xs" label="Also revoke API tokens" checked={revokeTokens} onChange={(e) => setRevokeTokens(e.currentTarget.checked)}
              description="Leave it off for a forgotten password. Switch it on if someone else may have had access; the iOS app then needs a new token." />
          </SaveLock>
        </form>
      )}
      <ProblemAlert error={setPw.error} />

      <Divider label="Second factor" labelPosition="left" />
      <Group justify="space-between">
        <Text size="sm">{a.two_factor ? 'An authenticator app is set up.' : 'None.'}</Text>
        {a.two_factor && !self && <Button size="xs" variant="light" color="urgent" onClick={() => setConfirm('reset')}>Remove</Button>}
      </Group>
      <ProblemAlert error={reset.error} />

      <Divider label="Single sign-on" labelPosition="left" />
      <ErrorAlert error={ids.error} />
      {ids.data?.length ? (
        <Table verticalSpacing={4}>
          <Table.Tbody>
            {ids.data.map((i) => (
              <Table.Tr key={`${i.issuer} ${i.subject}`}>
                <Table.Td>
                  <Text size="sm">{i.email || i.subject}</Text>
                  <Text size="xs" c="dimmed">{i.issuer} · linked {fmtAgo(i.created_at)}</Text>
                </Table.Td>
                <Table.Td ta="right">
                  <Tooltip label="Unlink">
                    <ActionIcon variant="subtle" color="urgent" aria-label={`Unlink ${i.email || i.subject}`} loading={unlink.isPending} onClick={() => unlink.mutate(i)}>
                      <IconTrash size={14} />
                    </ActionIcon>
                  </Tooltip>
                </Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      ) : (
        <Text size="sm" c="dimmed">No linked identities.</Text>
      )}
      <ProblemAlert error={unlink.error} />

      {!self && (
        <>
          <Divider />
          <Button color="urgent" variant="light" w="fit-content" onClick={() => setConfirm('delete')}>Delete account</Button>
        </>
      )}
      <ProblemAlert error={remove.error} />
      <ConfirmModal opened={confirm === 'reset'} onClose={() => setConfirm(null)} title={`Remove ${a.username}'s second factor?`} confirmLabel="Remove" color="urgent"
        loading={reset.isPending} onConfirm={() => reset.mutate()}>
        <Text size="sm">Their password alone signs them in until they set up an authenticator app again.</Text>
      </ConfirmModal>
      <ConfirmModal opened={confirm === 'delete'} onClose={() => setConfirm(null)} title={`Delete ${a.username}?`} confirmLabel="Delete" color="urgent"
        loading={remove.isPending} onConfirm={() => remove.mutate(undefined, { onSuccess: onDeleted })}>
        <Text size="sm">They are signed out everywhere and their API tokens stop working.</Text>
      </ConfirmModal>
    </Stack>
  )
}

/** An account's role and the operators it is linked to: those an operator account sees, and those an admin is. */
function AccessEditor({ account, onSaved }: { account: Schemas['AccountsAccount']; onSaved: () => void }) {
  const [role, setRole] = useState(account.role)
  const [ops, setOps] = useState<string[]>(account.operators)
  const operators = useQuery({
    queryKey: ['config', 'operator'],
    queryFn: async ({ signal }) => unwrap(await api.GET('/config/{kind}', { params: { path: { kind: 'operator' } }, signal })).items,
  })
  const save = useMutation({
    mutationFn: (body: { role: 'admin' | 'operator'; operators: string[] }) =>
      withStepUp(async () => unwrap(await api.PUT('/accounts/{id}/access', { params: { path: { id: account.id } }, body }))),
    onSuccess: () => { notifyOk('Access saved'); onSaved() },
  })
  const changed = role !== account.role || [...ops].sort().join() !== [...account.operators].sort().join()
  return (
    <Stack gap="xs">
      <SaveLock save={save}>
        <SegmentedControl value={role} onChange={setRole} data={[{ value: 'admin', label: 'Admin' }, { value: 'operator', label: 'Operator' }]} />
        <Text size="xs" c="dimmed">
          {role === 'admin'
            ? 'Everything: configuration, secrets, accounts and every operator\'s conversations.'
            : 'Only these operators\' conversations, chats, files, feedback, playground, workers, memory and the iOS app.'}
        </Text>
        <MultiSelect label="Operators" placeholder="Pick operators"
          description={role === 'admin' ? 'Who this admin is. In another operator\'s web chat an admin can write, but can\'t allow what a worker asks for.' : undefined}
          data={(operators.data ?? []).map((o) => o.id)} value={ops} onChange={setOps} searchable />
        <Group><Button variant="default" size="xs" loading={save.isPending} disabled={!changed}
          onClick={() => save.mutate({ role: role as 'admin' | 'operator', operators: ops })}>Save access</Button></Group>
      </SaveLock>
      <ProblemAlert error={save.error} />
    </Stack>
  )
}
