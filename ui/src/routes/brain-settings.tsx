import { Stack, Text } from '@mantine/core'
import { createFileRoute } from '@tanstack/react-router'
import { AnchorLink } from '@/components/AnchorLink'
import { PageHeader } from '@/components/PageHeader'
import { SettingsDoc } from '@/components/SettingsDoc'

export const Route = createFileRoute('/brain-settings')({ component: BrainSettings })

function BrainSettings() {
  return (
    <>
      <PageHeader title="Brain" description="The brain's model, image, limits, question timeouts and MCP servers." hub="configuration" />
      <Stack gap="md">
        <SettingsDoc id="brain" heading={false} />
        <Text size="sm" c="dimmed">
          Its instructions are the prompt <AnchorLink to="/prompts/$promptId" params={{ promptId: 'brain' }}>brain</AnchorLink>; the servers
          it names are under <AnchorLink to="/mcp-servers">MCP servers</AnchorLink>.
        </Text>
      </Stack>
    </>
  )
}
