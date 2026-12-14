import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/conversations/$conversationId')({ component: Conversation })

function Conversation() {
  const { conversationId } = Route.useParams()
  return (
    <Placeholder title={<>Conversation <span className="mono">{conversationId}</span></>} description="One conversation from start to end.">
      The conversation&apos;s timeline: messages and calls, front and brain turns, tool calls and wakes, with feedback on the
      whole conversation or a single turn.
    </Placeholder>
  )
}
