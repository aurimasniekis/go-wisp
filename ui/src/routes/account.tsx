import { Alert, Badge, Card, Group, SimpleGrid, Stack, Text, Title } from '@mantine/core'
import { createFileRoute } from '@tanstack/react-router'
import { SSO_ERRORS } from '@/api/auth'
import { useMe } from '@/api/queries'
import { IdentitiesCard } from '@/components/account/IdentitiesCard'
import { PasswordCard } from '@/components/account/PasswordCard'
import { SessionsCard } from '@/components/account/SessionsCard'
import { TwoFactorCard } from '@/components/account/TwoFactorCard'
import { PageHeader } from '@/components/PageHeader'

interface Search {
  sso_error?: string
  linked?: string
}

export const Route = createFileRoute('/account')({
  component: Account,
  validateSearch: (s: Record<string, unknown>): Search => ({
    ...(typeof s.sso_error === 'string' ? { sso_error: s.sso_error } : {}),
    ...(s.linked !== undefined ? { linked: String(s.linked) } : {}),
  }),
})

/** The signed-in account: password, second factor, SSO identities and sessions. API tokens are on their own page. */
function Account() {
  const me = useMe().data
  const { sso_error, linked } = Route.useSearch()
  return (
    <>
      <PageHeader title="Your account" description="How you sign in, and where you are signed in." />
      <Stack gap="md">
        {sso_error && <Alert color="urgent" title="Not linked">{SSO_ERRORS[sso_error] ?? SSO_ERRORS.failed}</Alert>}
        {linked && !sso_error && <Alert color="location" title="Linked">The identity now signs in to this account.</Alert>}
        <Card p="md">
          <Group gap="xs">
            <Title order={5}>{me?.user?.name || me?.user?.username}</Title>
            {me?.roles.map((r) => <Badge key={r} variant="light">{r}</Badge>)}
          </Group>
          <Text size="sm" c="dimmed">User name <Text span className="mono">{me?.user?.username}</Text></Text>
        </Card>
        <SimpleGrid cols={{ base: 1, md: 2 }} spacing="md">
          <PasswordCard />
          <TwoFactorCard />
        </SimpleGrid>
        <IdentitiesCard />
        <SessionsCard />
      </Stack>
    </>
  )
}
