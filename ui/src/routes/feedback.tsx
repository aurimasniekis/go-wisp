import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/feedback')({ component: Feedback })

function Feedback() {
  return (
    <Placeholder title="Feedback" description="Operators' reviews of conversations, for improving prompts and behavior.">
      Open and resolved feedback on conversations and single turns: ratings, comments and suggested changes, with what was done about each.
    </Placeholder>
  )
}
