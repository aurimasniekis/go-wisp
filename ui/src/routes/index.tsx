import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/')({ component: Overview })

function Overview() {
  return (
    <Placeholder title="Overview" description="What Wisp is doing now.">
      The front and brain at a glance: active conversations, the brain's queue and recent wakes, source health, open feedback and today's usage.
    </Placeholder>
  )
}
