import { Badge, Card, Group, SimpleGrid, Stack, Text, Title } from '@mantine/core'
import { createFileRoute } from '@tanstack/react-router'
import { useMe } from '@/api/queries'
import { PasswordCard } from '@/components/account/PasswordCard'
import { SessionsCard } from '@/components/account/SessionsCard'
import { TwoFactorCard } from '@/components/account/TwoFactorCard'
import { PageHeader } from '@/components/PageHeader'

export const Route = createFileRoute('/account')({ component: Account })

/** The signed-in account: password, second factor and sessions. API tokens are on their own page. */
function Account() {
  const me = useMe().data
  return (
    <>
      <PageHeader title="Your account" description="How you sign in, and where you are signed in." />
      <Stack gap="md">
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
        <SessionsCard />
      </Stack>
    </>
  )
}
