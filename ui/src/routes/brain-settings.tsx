import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/brain-settings')({ component: BrainSettings })

function BrainSettings() {
  return (
    <Placeholder title="Brain" description="The brain's model, limits and tools." hub="configuration">
      The brain's model, effort, session limits, working directory, MCP servers and the settings passed to its helpers.
    </Placeholder>
  )
}
