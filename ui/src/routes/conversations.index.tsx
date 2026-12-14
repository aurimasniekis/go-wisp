import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/conversations/')({ component: Conversations })

function Conversations() {
  return (
    <Placeholder title="Conversations" description="Every interaction, from one source or one brain wake, under one conversation id.">
      A searchable list of conversations: source, persona, operator, start and last activity, turns, and feedback, filterable by source, persona and time.
    </Placeholder>
  )
}
