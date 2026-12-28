import { Affix, Alert, Button, Group, Text } from '@mantine/core'
import { toSignIn } from '@/api/session'
import { STEP_UP_Z_INDEX } from './StepUpModal'

/** Over a held page (lib/unsaved), above its dialogs and drawers, and leaving its text selectable. */
export function SignedOutNotice() {
  return (
    <Affix position={{ top: 48, left: 16, right: 16 }} zIndex={STEP_UP_Z_INDEX}>
      <Alert role="alert" color="urgent" variant="filled" title="You are signed out" maw={520} mx="auto">
        <Group justify="space-between" gap="xs">
          <Text size="sm">Copy your text, then sign in again.</Text>
          <Button size="xs" variant="white" onClick={toSignIn}>Sign in</Button>
        </Group>
      </Alert>
    </Affix>
  )
}
