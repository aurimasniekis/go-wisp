import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/playground')({ component: Playground })

function Playground() {
  return (
    <Placeholder title="Playground" description="Simulate a source without touching the real one.">
      Send a simulated Telegram message or call, a chat line or a companion event through the front, and watch the reply, tool calls and brain hand-offs as a conversation.
    </Placeholder>
  )
}
