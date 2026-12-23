import { Button, Card, PasswordInput, Stack, Text, Title } from '@mantine/core'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { auth } from '@/api/auth'
import { useMe } from '@/api/queries'
import { ProblemAlert } from '@/components/ProblemAlert'
import { SaveLock } from '@/components/SaveLock'
import { notifyOk } from '@/lib/notify'
import { withStepUp } from '@/lib/stepUp'

const MIN = 10

/** Change the password (ends the account's other sessions). An SSO-only account sets its first one here. */
export function PasswordCard() {
  const qc = useQueryClient()
  const me = useMe().data
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [again, setAgain] = useState('')
  const change = useMutation({
    mutationFn: (p: { current: string; next: string }) => withStepUp(() => auth.changePassword(p.current, p.next)),
    onSuccess: (fresh) => {
      qc.setQueryData(['me'], fresh)
      setCurrent('')
      setNext('')
      setAgain('')
      notifyOk('Password changed; your other sessions ended')
    },
    // The cache keeps the variables as long as the card is shown: the passwords leave them with the answer.
    onSettled: (_data, _error, p) => { p.current = p.next = '' },
  })
  const mismatch = again !== '' && again !== next
  return (
    <Card p="md">
      <Title order={5} mb="xs">Password</Title>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          change.mutate({ current, next })
        }}
      >
        <Stack gap="sm" maw={360}>
          <SaveLock save={change}>
            {me?.has_password ? (
              <PasswordInput label="Current password" autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.currentTarget.value)} required />
            ) : (
              <Text size="sm" c="dimmed">Your account signs in through single sign-on; you can add a password too.</Text>
            )}
            <PasswordInput label="New password" description={`At least ${MIN} characters`} autoComplete="new-password" value={next}
              onChange={(e) => setNext(e.currentTarget.value)} required minLength={MIN} />
            <PasswordInput label="New password again" autoComplete="new-password" value={again} onChange={(e) => setAgain(e.currentTarget.value)}
              error={mismatch ? 'The passwords differ' : undefined} required />
          </SaveLock>
          <ProblemAlert error={change.error} />
          <Button type="submit" loading={change.isPending} disabled={next.length < MIN || mismatch || again === ''} w="fit-content">Change password</Button>
        </Stack>
      </form>
    </Card>
  )
}
