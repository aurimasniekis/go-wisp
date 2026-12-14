import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/secrets')({ component: Secrets })

function Secrets() {
  return (
    <Placeholder title="Secrets" description="Encrypted credentials used by sources, MCP servers and abilities." hub="access">
      Secrets stored encrypted in the database: name, where each is used and when it was last rotated. Values are write-only.
    </Placeholder>
  )
}
