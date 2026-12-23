import { Alert, Badge, Button, Card, Code, Group, List, PasswordInput, Stack, Text, TextInput } from '@mantine/core'
import { IconBrandTelegram, IconLogout } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { ConfirmModal } from '@/components/ConfirmModal'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { SaveLock } from '@/components/SaveLock'
import { withStepUp } from '@/lib/stepUp'

export const Route = createFileRoute('/telegram')({ component: Telegram })

type Status = Schemas['TelegramStatus']

const key = ['telegram']

const COLOR: Record<string, string> = { ready: 'location', off: 'gray', phone: 'blue', code: 'blue', password: 'blue', starting: 'gray' }

/** What a state means, for the states that are not a login step. */
const EXPLAIN: Record<string, string> = {
  off: 'Telegram is off: turn it on in the telegram settings (enabled: true).',
  no_libraries: 'TDLib is not installed on the server.',
  not_configured: 'The settings need api_id and api_hash (a ${SECRET} reference), from my.telegram.org.',
  failed: 'TDLib did not start.',
  not_started: 'The Telegram account did not start.',
  starting: 'TDLib is starting.',
  unsupported: 'Telegram asks for a step Wisp does not do.',
  logging_out: 'Logging out…',
  closed: 'The session closed; a new login starts in a moment.',
}

/** The Telegram gateway: the account she uses, its login, and who it found (docs/gateways.md). */
function Telegram() {
  const qc = useQueryClient()
  const q = useQuery({
    queryKey: key,
    queryFn: async ({ signal }) => unwrap(await api.GET('/telegram', { signal })),
    refetchInterval: (query) => (query.state.data?.state === 'ready' ? 15_000 : 2_000),
  })
  const done = (s: Status) => qc.setQueryData<Status>(key, s)
  const [phone, setPhone] = useState('')
  const [code, setCode] = useState('')
  const [password, setPassword] = useState('')
  const [confirmLogout, setConfirmLogout] = useState(false)
  const login = useMutation({
    mutationFn: (body: { phone: string }) => withStepUp(async () => unwrap(await api.POST('/telegram/login', { body }))),
    onSuccess: done,
  })
  const sendCode = useMutation({
    mutationFn: (body: { code: string }) => withStepUp(async () => unwrap(await api.POST('/telegram/code', { body }))),
    onSuccess: (s) => { setCode(''); done(s) },
    // The cache keeps the variables as long as the page is shown: code and password leave them with the answer.
    onSettled: (_data, _error, body) => { body.code = '' },
  })
  const sendPassword = useMutation({
    mutationFn: (body: { password: string }) => withStepUp(async () => unwrap(await api.POST('/telegram/password', { body }))),
    onSuccess: (s) => { setPassword(''); done(s) },
    onSettled: (_data, _error, body) => { body.password = '' },
  })
  const logout = useMutation({
    mutationFn: () => withStepUp(async () => unwrap(await api.POST('/telegram/logout'))),
    onSuccess: (s) => { setConfirmLogout(false); done(s) },
    onError: () => setConfirmLogout(false), // the page shows why
  })
  const s = q.data
  const submit = (send: () => void) => (e: FormEvent) => { e.preventDefault(); send() }
  return (
    <>
      <PageHeader title="Telegram" description="The Telegram account she uses: operators chat with her and call her there; she answers no one else."
        actions={s?.state === 'ready' && (
          <Button variant="default" color="urgent" leftSection={<IconLogout size={14} />} onClick={() => setConfirmLogout(true)}>Log out</Button>
        )} />
      <ErrorAlert error={q.error ?? login.error ?? sendCode.error ?? sendPassword.error ?? logout.error} />
      {s && (
        <Stack maw={720}>
          <Card>
            <Stack gap="xs">
              <Group gap="xs">
                <IconBrandTelegram size={18} />
                <Text fw={600}>Account</Text>
                <Badge variant="light" color={COLOR[s.state] ?? 'yellow'}>{s.state.replace('_', ' ')}</Badge>
                <Badge variant="light" color={s.calls ? 'location' : 'gray'}>{s.calls ? 'calls on' : 'calls off'}</Badge>
              </Group>
              {s.me && <Text size="sm">Logged in as <b>{s.me.name}</b>{s.me.username && <> (@{s.me.username})</>}</Text>}
              {EXPLAIN[s.state] && <Text size="sm" c="dimmed">{EXPLAIN[s.state]}</Text>}
              {s.hint && s.state !== 'password' && <Text size="sm">{s.hint}</Text>}
              {s.state === 'no_libraries' && <Text size="sm">On the server, run <Code>wisp telegram libs install</Code>; it restarts on the next settings change.</Text>}
              {s.enabled && !s.calls && s.state === 'ready' && (
                <Text size="xs" c="dimmed">NTgCalls is not loaded on this server, so calls are declined; chat works.</Text>
              )}
            </Stack>
          </Card>

          {s.state === 'phone' && (
            <Card component="form" onSubmit={submit(() => login.mutate({ phone: phone.trim() }))}>
              <Stack gap="xs">
                <Text fw={600}>Log in</Text>
                <Text size="sm" c="dimmed">Telegram sends a code to the account's other sessions, or by SMS.</Text>
                <SaveLock save={login}>
                  <TextInput label="Phone number" placeholder="+370 600 00000" value={phone} onChange={(e) => setPhone(e.currentTarget.value)} autoComplete="tel" />
                </SaveLock>
                <Group><Button type="submit" loading={login.isPending} disabled={phone.trim().length < 5}>Send the code</Button></Group>
              </Stack>
            </Card>
          )}
          {s.state === 'code' && (
            <Card component="form" onSubmit={submit(() => sendCode.mutate({ code: code.trim() }))}>
              <Stack gap="xs">
                <Text fw={600}>The code</Text>
                <SaveLock save={sendCode}>
                  <TextInput label="Code Telegram sent" value={code} onChange={(e) => setCode(e.currentTarget.value)} autoComplete="one-time-code" inputMode="numeric" />
                </SaveLock>
                <Group><Button type="submit" loading={sendCode.isPending} disabled={code.trim().length < 3}>Continue</Button></Group>
              </Stack>
            </Card>
          )}
          {s.state === 'password' && (
            <Card component="form" onSubmit={submit(() => sendPassword.mutate({ password }))}>
              <Stack gap="xs">
                <Text fw={600}>Two-step verification</Text>
                <SaveLock save={sendPassword}>
                  <PasswordInput label="Password" description={s.hint ? `Hint: ${s.hint}` : undefined} value={password}
                    onChange={(e) => setPassword(e.currentTarget.value)} autoComplete="current-password" />
                </SaveLock>
                <Group><Button type="submit" loading={sendPassword.isPending} disabled={password === ''}>Log in</Button></Group>
              </Stack>
            </Card>
          )}

          {s.state === 'ready' && (
            <Card>
              <Stack gap="xs">
                <Text fw={600}>Operators found</Text>
                {(s.operators ?? []).length === 0
                  ? <Text size="sm" c="dimmed">No operator found. Set telegram: on the operator (a user id, @username or +phone); if it is set, the problems below say why it wasn't found.</Text>
                  : <Group gap="xs">{(s.operators ?? []).map((o) => <Badge key={o} variant="default">{o}</Badge>)}</Group>}
              </Stack>
            </Card>
          )}
          {(s.problems ?? []).length > 0 && (
            <Alert color="yellow" title="Not found">
              <List size="sm">{(s.problems ?? []).map((p) => <List.Item key={p}>{p}</List.Item>)}</List>
            </Alert>
          )}
          {s.tdlib && <Text size="xs" c="dimmed">TDLib {s.tdlib}{s.ntgcalls && <> · NTgCalls {s.ntgcalls}</>}</Text>}
        </Stack>
      )}
      <ConfirmModal opened={confirmLogout} onClose={() => setConfirmLogout(false)} title="Log the account out?" color="urgent"
        confirmLabel="Log out" loading={logout.isPending} onConfirm={() => logout.mutate()}>
        Her Telegram session ends: operators can't reach her there until the account logs in again.
      </ConfirmModal>
    </>
  )
}
