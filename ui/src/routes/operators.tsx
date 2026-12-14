import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/operators')({ component: Operators })

function Operators() {
  return (
    <Placeholder title="Operators" description="The people Wisp works for and with." hub="configuration">
      Operators with their contact channels, roles and per-source identities.
    </Placeholder>
  )
}
