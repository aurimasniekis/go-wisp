import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/prompts/')({ component: Prompts })

function Prompts() {
  return (
    <Placeholder title="Prompts" description="The prompts the front and brain run with, versioned in the database." hub="configuration">
      Every prompt with its scope, current version and last change; open one to edit it, compare versions and roll back.
    </Placeholder>
  )
}
