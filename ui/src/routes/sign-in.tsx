import { Alert, Anchor, Button, Card, Center, Divider, Group, Loader, PasswordInput, Stack, Text, TextInput, Title } from '@mantine/core'
import { IconAlertTriangle, IconKey } from '@tabler/icons-react'
import { useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useRouter } from '@tanstack/react-router'
import { useEffect, useState } from 'react'
import { auth, signOut, ssoStart, SSO_ERRORS, type Me } from '@/api/auth'
import { ApiError } from '@/api/client'
import { useMe } from '@/api/queries'
import { safeReturnTo } from '@/api/session'
import { Logo } from '@/components/Logo'

interface Search {
  return_to?: string
  sso_error?: string
}

export const Route = createFileRoute('/sign-in')({
  component: SignIn,
  validateSearch: (s: Record<string, unknown>): Search => ({
    ...(typeof s.return_to === 'string' ? { return_to: s.return_to } : {}),
    ...(typeof s.sso_error === 'string' ? { sso_error: s.sso_error } : {}),
  }),
})

/** What a failed sign-in step says. */
function failure(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === 'invalid_credentials') return 'Wrong user name or password.'
    if (e.code === 'invalid_code') return 'That code is wrong, or was already used.'
    if (e.code === 'rate_limited' || e.status === 429) return 'Too many attempts. Wait a little and try again.'
    if (e.code === 'unauthenticated') return 'Your sign-in ended before it was finished. Sign in again.'
    if (e.code === 'csrf_failed') return 'The page was out of date. Try again.'
  }
  return e instanceof Error ? e.message : 'Sign-in failed.'
}

/**
 * Sign-in (docs/console.md, "Accounts and sign-in"): user name and password, then a code from the authenticator app (or
 * a recovery code) when the account has a second factor; or a single sign-on provider. Afterwards the browser goes back
 * to return_to.
 */
function SignIn() {
  const { return_to, sso_error } = Route.useSearch()
  const router = useRouter()
  const qc = useQueryClient()
  const me = useMe()
  const next = safeReturnTo(return_to)
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [recovery, setRecovery] = useState(false)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  const signedIn = !!me.data?.authenticated && !me.data.limited
  useEffect(() => {
    // A link flow that failed comes back here: the account page says why.
    if (signedIn) router.history.replace(sso_error ? `/account?sso_error=${encodeURIComponent(sso_error)}` : next)
  }, [signedIn, next, router, sso_error])
  const secondStep = !!me.data?.authenticated && me.data.limited

  const step = async (fn: () => Promise<Me>) => {
    setBusy(true)
    setErr('')
    try {
      qc.setQueryData(['me'], await fn())
    } catch (e) {
      setErr(failure(e))
      // A stale CSRF token: fetch a fresh session document for the next try.
      if (e instanceof ApiError && e.code === 'csrf_failed') void me.refetch()
    } finally {
      setBusy(false)
    }
  }

  if (me.isPending || signedIn) {
    return (
      <Center mih="100vh">
        <Loader aria-label="Loading" />
      </Center>
    )
  }
  const providers = me.data?.providers ?? []
  return (
    <Center mih="100vh" p="md">
      <Card w="100%" maw={360} p="lg">
        <Stack gap="md">
          <Group gap="xs" justify="center">
            <Logo size={24} />
            <Title order={3}>Wisp</Title>
          </Group>
          {sso_error && (
            <Alert color="urgent" icon={<IconAlertTriangle size={16} />} role="alert">
              {SSO_ERRORS[sso_error] ?? SSO_ERRORS.failed}
            </Alert>
          )}
          {secondStep ? (
            <form
              onSubmit={(e) => {
                e.preventDefault()
                void step(() => auth.secondFactor(recovery ? { recovery_code: code.trim() } : { code: code.trim() }))
              }}
            >
              <Stack gap="sm">
                <Text size="sm" c="dimmed" ta="center">
                  {recovery ? 'Enter one of your recovery codes.' : 'Enter the code from your authenticator app.'}
                </Text>
                <TextInput label={recovery ? 'Recovery code' : 'Code'} autoComplete="one-time-code" inputMode={recovery ? 'text' : 'numeric'}
                  value={code} onChange={(e) => setCode(e.currentTarget.value)} autoFocus required />
                {err && <Text c="urgent" size="sm" role="alert">{err}</Text>}
                <Button type="submit" fullWidth loading={busy}>Continue</Button>
                <Group justify="space-between">
                  <Anchor component="button" type="button" size="xs" onClick={() => { setRecovery(!recovery); setCode('') }}>
                    {recovery ? 'Use the authenticator app' : 'Use a recovery code'}
                  </Anchor>
                  <Anchor component="button" type="button" size="xs" c="dimmed" onClick={() => { setErr(''); void signOut(me.data?.user?.id).catch((e: unknown) => setErr(failure(e))).finally(() => void me.refetch()) }}>
                    Start over
                  </Anchor>
                </Group>
              </Stack>
            </form>
          ) : (
            <>
              <Text size="sm" c="dimmed" ta="center">Sign in to the console.</Text>
              <form
                onSubmit={(e) => {
                  e.preventDefault()
                  void step(() => auth.login(username, password))
                }}
              >
                <Stack gap="sm">
                  <TextInput label="User name" autoComplete="username" value={username} onChange={(e) => setUsername(e.currentTarget.value)} autoFocus required />
                  <PasswordInput label="Password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.currentTarget.value)} required />
                  {err && <Text c="urgent" size="sm" role="alert">{err}</Text>}
                  <Button type="submit" fullWidth loading={busy}>Sign in</Button>
                </Stack>
              </form>
              {providers.length > 0 && (
                <>
                  <Divider label="or" labelPosition="center" />
                  {providers.map((p) => (
                    <Button key={p.id} component="a" href={ssoStart(p.id, next)} variant="default" fullWidth leftSection={<IconKey size={14} />}>
                      Sign in with {p.label}
                    </Button>
                  ))}
                </>
              )}
            </>
          )}
        </Stack>
      </Card>
    </Center>
  )
}
