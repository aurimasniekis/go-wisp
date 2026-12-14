import { Alert, Button, Card, Center, Divider, Group, Stack, Text, Title } from '@mantine/core'
import { IconInfoCircle, IconKey } from '@tabler/icons-react'
import { createFileRoute } from '@tanstack/react-router'
import { useState } from 'react'
import { useAppForm } from '@/components/form/appForm'
import { Logo } from '@/components/Logo'
import { required } from '@/lib/form'

export const Route = createFileRoute('/sign-in')({
  component: SignIn,
  validateSearch: (s: Record<string, unknown>): { return_to?: string } => (typeof s.return_to === 'string' ? { return_to: s.return_to } : {}),
})

/**
 * Sign-in: user name and password, then a second factor; or a configured OIDC provider. The form is not wired yet: it
 * will post to go-x's auth web API (POST /api/v1/auth/login, then /auth/2fa) and follow return_to afterwards.
 */
function SignIn() {
  const [notice, setNotice] = useState(false)
  const form = useAppForm({
    defaultValues: { username: '', password: '' },
    onSubmit: async () => {
      setNotice(true)
    },
  })

  return (
    <Center mih="100vh" p="md">
      <Card w="100%" maw={360} p="lg">
        <Stack gap="md">
          <Group gap="xs" justify="center">
            <Logo size={24} />
            <Title order={3}>Wisp</Title>
          </Group>
          <Text size="sm" c="dimmed" ta="center">Sign in to the console.</Text>
          <form
            onSubmit={(e) => {
              e.preventDefault()
              void form.handleSubmit()
            }}
          >
            <Stack gap="sm">
              <form.AppField name="username" validators={{ onChange: required('User name') }}>
                {(f) => <f.TextField label="User name" autoComplete="username" autoFocus required />}
              </form.AppField>
              <form.AppField name="password" validators={{ onChange: required('Password') }}>
                {(f) => <f.PasswordField label="Password" autoComplete="current-password" required />}
              </form.AppField>
              <form.AppForm>
                <form.SubmitButton fullWidth>Sign in</form.SubmitButton>
              </form.AppForm>
            </Stack>
          </form>
          <Divider label="or" labelPosition="center" />
          <Button variant="default" fullWidth leftSection={<IconKey size={14} />} disabled>
            Sign in with single sign-on
          </Button>
          {notice && (
            <Alert color="time" icon={<IconInfoCircle size={16} />} role="status">
              Sign-in is not available yet: the console API is still being built.
            </Alert>
          )}
        </Stack>
      </Card>
    </Center>
  )
}
