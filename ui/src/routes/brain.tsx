import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/brain')({ component: Brain })

function Brain() {
  return (
    <Placeholder title="Brain" description="The brain's sessions, queue and wakes.">
      Live brain sessions by thread, queued and running work, scheduled wakes and the last runs, with their conversations.
    </Placeholder>
  )
}
