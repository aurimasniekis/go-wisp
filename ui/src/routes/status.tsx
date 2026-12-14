import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/status')({ component: Status })

function Status() {
  return (
    <Placeholder title="Status" description="What the operator is doing now, as Wisp sees it." hub="configuration">
      Status providers and the current status: presence, location, focus and calendar, and how each affects replies.
    </Placeholder>
  )
}
