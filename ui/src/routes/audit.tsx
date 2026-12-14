import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/audit')({ component: Audit })

function Audit() {
  return (
    <Placeholder title="Audit" description="Who changed what, and when.">
      The audit log of every change through the API, UI and Terralink: actor, action, resource and the change itself, filterable by actor and resource.
    </Placeholder>
  )
}
