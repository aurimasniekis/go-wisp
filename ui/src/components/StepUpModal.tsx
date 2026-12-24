import { Alert, Button, Group, Modal, PasswordInput, SegmentedControl, Stack, Text, TextInput } from '@mantine/core'
import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { auth } from '@/api/auth'
import { useMe } from '@/api/queries'
import { ProblemAlert } from '@/components/ProblemAlert'
import { registerStepUp, type StepUpNeed } from '@/lib/stepUp'

/**
 * Above Mantine's modals and drawers (200) and popovers (300), so a step-up opened from a dialog or a drawer is the
 * layer the person sees and types in. Below its notifications (400), which stay visible above it.
 */
export const STEP_UP_Z_INDEX = 350

/**
 * Asks for the password (and, for actions that need it, a fresh second factor) before a sensitive action, then
 * reauthenticates (POST /auth/reauth). Mounted once in the shell; withStepUp opens it.
 */
export function StepUpModal() {
  const qc = useQueryClient()
  const me = useMe().data
  const [need, setNeed] = useState<StepUpNeed | null>(null)
  // The one question that is open: whoever needs a sign-in meanwhile waits for the same answer.
  const open = useRef<{ promise: Promise<boolean>; resolve: (ok: boolean) => void } | null>(null)
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [kind, setKind] = useState<'code' | 'recovery'>('code')
  const [err, setErr] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    const unregister = registerStepUp((n) => {
      if (open.current) {
        if (n === 'mfa') setNeed(n)
        return open.current.promise
      }
      let resolve!: (ok: boolean) => void
      const promise = new Promise<boolean>((r) => (resolve = r))
      open.current = { promise, resolve }
      setNeed(n)
      setPassword('')
      setCode('')
      setErr(null)
      return promise
    })
    return () => {
      unregister()
      open.current?.resolve(false)
      open.current = null
    }
  }, [])

  const close = (ok: boolean) => {
    open.current?.resolve(ok)
    open.current = null
    setNeed(null)
  }
  // Every open Mantine modal closes on Escape through its own listener on window, so one key would also close the
  // dialog that asked. This listener is registered before theirs (a layout effect runs first) and keeps the key.
  useLayoutEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.isComposing || !open.current) return
      e.stopImmediatePropagation()
      open.current.resolve(false)
      open.current = null
      setNeed(null)
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [])
  const askPassword = !!me?.has_password && (need === 'password' || need === 'mfa')
  const askCode = need === 'mfa' && !!me?.two_factor_enabled
  const submit = async () => {
    setBusy(true)
    setErr(null)
    try {
      const body: { password?: string; code?: string; recovery_code?: string } = {}
      if (askPassword) body.password = password
      if (askCode) body[kind === 'code' ? 'code' : 'recovery_code'] = code.trim()
      const fresh = await auth.reauth(body)
      qc.setQueryData(['me'], fresh)
      close(true)
    } catch (e) {
      setErr(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal opened={need !== null} onClose={() => close(false)} title="Confirm it's you" centered zIndex={STEP_UP_Z_INDEX}>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          void submit()
        }}
      >
        <Stack gap="sm">
          <Text size="sm" c="dimmed">
            {need === 'mfa' ? 'This needs a recent sign-in with your second factor.' : 'This needs a recent sign-in.'}
          </Text>
          {!askPassword && !askCode && (
            <Alert color="time">Your account has no password: sign out and in again through single sign-on, then retry.</Alert>
          )}
          {askPassword && (
            <PasswordInput label="Password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.currentTarget.value)} data-autofocus required />
          )}
          {askCode && (
            <>
              <SegmentedControl size="xs" value={kind} onChange={(v) => setKind(v as 'code' | 'recovery')}
                data={[{ value: 'code', label: 'Authenticator code' }, { value: 'recovery', label: 'Recovery code' }]} />
              <TextInput label={kind === 'code' ? 'Code' : 'Recovery code'} autoComplete="one-time-code" inputMode={kind === 'code' ? 'numeric' : 'text'}
                value={code} onChange={(e) => setCode(e.currentTarget.value)} required />
            </>
          )}
          <ProblemAlert error={err} />
          <Group justify="flex-end" gap="xs">
            <Button variant="default" onClick={() => close(false)}>Cancel</Button>
            <Button type="submit" loading={busy} disabled={!askPassword && !askCode}>Confirm</Button>
          </Group>
        </Stack>
      </form>
    </Modal>
  )
}
