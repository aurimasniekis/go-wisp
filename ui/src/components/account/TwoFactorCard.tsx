import { Badge, Button, Card, Code, Group, Stack, Text, TextInput, Title } from '@mantine/core'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { auth } from '@/api/auth'
import { useMe } from '@/api/queries'
import { ConfirmModal } from '@/components/ConfirmModal'
import { ProblemAlert } from '@/components/ProblemAlert'
import { SaveLock } from '@/components/SaveLock'
import { notifyLost, notifyOk } from '@/lib/notify'
import { withStepUp } from '@/lib/stepUp'
import { useGone } from '@/lib/useGone'
import { useHeld } from '@/lib/unsaved'
import { QrCode } from './QrCode'
import { RecoveryCodes } from './RecoveryCodes'

/**
 * The second factor: turn on an authenticator app (scan, then confirm with a code; recovery codes are shown once),
 * make new recovery codes, or turn it off. Each needs a recent sign-in.
 */
export function TwoFactorCard() {
  const qc = useQueryClient()
  const me = useMe().data
  const [enrollment, setEnrollment] = useState<{ secret: string; otpauth_uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [codes, setCodes] = useState<string[] | null>(null)
  const [confirmOff, setConfirmOff] = useState(false)
  const refresh = () => qc.invalidateQueries({ queryKey: ['me'] })
  const gone = useGone()
  // A held page is signed out: a key and codes shown once are not left on it.
  const held = useHeld()
  // Recovery codes are shown only here: without the card, say what to do.
  const showCodes = (c: string[], lost: string) => (gone.current ? notifyLost(lost) : setCodes(c))

  const enroll = useMutation({ gcTime: 1_000 /* the answer holds the TOTP secret */, mutationFn: () => withStepUp(() => auth.enroll()), onSuccess: (e) => { setEnrollment(e); setCode('') } })
  const confirm = useMutation({
    gcTime: 1_000, // the answer holds the recovery codes
    mutationFn: (entered: { code: string }) => withStepUp(() => auth.confirm(entered.code)),
    onSettled: (_data, _error, entered) => { entered.code = '' },
    onSuccess: (c) => {
      setEnrollment(null)
      showCodes(c.recovery_codes, 'Two-factor authentication is on, but your recovery codes were not shown: make new recovery codes on your account page.')
      if (c.me) qc.setQueryData(['me'], c.me)
      else void refresh()
    },
  })
  const regenerate = useMutation({
    gcTime: 1_000, // the answer holds the recovery codes
    mutationFn: () => withStepUp(() => auth.newRecoveryCodes()),
    onSuccess: (c) => showCodes(c.recovery_codes, 'New recovery codes were made but not shown, and the old ones no longer work: make new recovery codes on your account page.'),
  })
  const disable = useMutation({
    mutationFn: () => withStepUp(() => auth.disable()),
    onSuccess: () => {
      setConfirmOff(false)
      notifyOk('Two-factor authentication is off')
      void refresh()
    },
    onError: () => setConfirmOff(false), // the card shows why
  })
  const on = !!me?.two_factor_enabled
  return (
    <Card p="md">
      <Group gap="xs" mb="xs">
        <Title order={5}>Two-factor authentication</Title>
        <Badge color={on ? 'location' : 'gray'} variant="light">{on ? 'on' : 'off'}</Badge>
      </Group>
      <Stack gap="sm">
        {codes && !held && <RecoveryCodes codes={codes} onDone={() => setCodes(null)} />}
        {!on && !enrollment && (
          <>
            <Text size="sm" c="dimmed">Sign in with a code from an authenticator app as well as your password.</Text>
            <Button w="fit-content" loading={enroll.isPending} onClick={() => enroll.mutate()}>Set up an authenticator app</Button>
          </>
        )}
        {enrollment && !held && (
          <form
            onSubmit={(e) => {
              e.preventDefault()
              confirm.mutate({ code: code.trim() })
            }}
          >
            <Stack gap="sm">
              <Text size="sm">Scan this with your authenticator app, then enter the code it shows.</Text>
              <QrCode text={enrollment.otpauth_uri} label="QR code for the authenticator app" />
              <Text size="xs" c="dimmed">Or enter this key by hand: <Code>{enrollment.secret}</Code></Text>
              <SaveLock save={confirm}>
                <TextInput label="Code" autoComplete="one-time-code" inputMode="numeric" value={code} onChange={(e) => setCode(e.currentTarget.value)} maw={200} required />
              </SaveLock>
              <Group gap="xs">
                <Button type="submit" loading={confirm.isPending}>Turn on</Button>
                <Button variant="default" onClick={() => setEnrollment(null)}>Cancel</Button>
              </Group>
            </Stack>
          </form>
        )}
        {on && (
          <Group gap="xs">
            <Button variant="default" loading={regenerate.isPending} onClick={() => regenerate.mutate()}>New recovery codes</Button>
            <Button color="urgent" variant="light" onClick={() => setConfirmOff(true)}>Turn off</Button>
          </Group>
        )}
        <ProblemAlert error={enroll.error ?? confirm.error ?? regenerate.error ?? disable.error} />
      </Stack>
      <ConfirmModal opened={confirmOff} onClose={() => setConfirmOff(false)} title="Turn two-factor authentication off?" confirmLabel="Turn off"
        color="urgent" loading={disable.isPending} onConfirm={() => disable.mutate()}>
        <Text size="sm">Your password alone will sign you in, and your recovery codes stop working.</Text>
      </ConfirmModal>
    </Card>
  )
}
