import { Stack, Text } from '@mantine/core'
import { createFileRoute } from '@tanstack/react-router'
import { AnchorLink } from '@/components/AnchorLink'
import { PageHeader } from '@/components/PageHeader'
import { SettingsDoc } from '@/components/SettingsDoc'

export const Route = createFileRoute('/front')({ component: FrontSettings })

function FrontSettings() {
  return (
    <>
      <PageHeader title="Front" description="The fast talking model: its model, routing, retries and where notes go." hub="configuration" />
      <Stack gap="md">
        <SettingsDoc id="front" heading={false} />
        <Text size="sm" c="dimmed">Its instructions are the prompt <AnchorLink to="/prompts/$promptId" params={{ promptId: 'front' }}>front</AnchorLink>.</Text>
      </Stack>
    </>
  )
}
