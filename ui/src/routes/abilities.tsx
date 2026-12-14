import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/abilities')({ component: Abilities })

function Abilities() {
  return (
    <Placeholder title="Abilities" description="What Wisp can do." hub="configuration">
      Abilities and tools, which personas and sources may use each, and their settings.
    </Placeholder>
  )
}
