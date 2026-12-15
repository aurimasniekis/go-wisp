import { Card, Stack, Text, Title } from '@mantine/core'
import { createFileRoute } from '@tanstack/react-router'
import { useLiveBrains } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PulseWorld } from '@/components/PulseWorld'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/status')({ component: StatusPage })

function StatusPage() {
  return (
    <ResourcePage kind="status_field">
      <LiveWorlds />
    </ResourcePage>
  )
}

/** What the status rules read now, per live operator: to write a field's expr against. */
function LiveWorlds() {
  const live = useLiveBrains()
  return (
    <Stack gap="md" mt="lg">
      <Stack gap={2}>
        <Title order={4}>What the rules see</Title>
        <Text size="sm" c="dimmed">
          A field's <b>Expr</b> computes it from the operator's Pulse states and events (the operator's pulse section, on{' '}
          <AnchorLink to="/operators">Operators</AnchorLink>). Open a field above to write one; the{' '}
          <AnchorLink to="/playground">playground</AnchorLink> tries one against states you make up.
        </Text>
      </Stack>
      <ErrorAlert error={live.error} />
      {live.data?.length === 0 && <Text size="sm" c="dimmed">No live assistants run now, so there is nothing to show.</Text>}
      {live.data?.map((b) => (
        <Card key={b.operator}>
          <Text fw={600} mb="sm">Operator <span className="mono">{b.operator}</span></Text>
          <PulseWorld world={b.world} />
        </Card>
      ))}
    </Stack>
  )
}
