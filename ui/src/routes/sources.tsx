import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/sources')({ component: Sources })

function Sources() {
  return (
    <Placeholder title="Sources" description="Where conversations come from." hub="configuration">
      Telegram, calls, chat, the companion and other sources: their connection state, credentials (as secrets) and routing to personas.
    </Placeholder>
  )
}
