import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/front')({ component: FrontSettings })

function FrontSettings() {
  return (
    <Placeholder title="Front" description="The fast talking model's settings." hub="configuration">
      The front's model, voice, latency and turn-taking settings, and the tools it may call.
    </Placeholder>
  )
}
