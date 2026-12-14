import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/personas')({ component: Personas })

function Personas() {
  return (
    <Placeholder title="Personas" description="Who Wisp is: voice, character and behavior." hub="configuration">
      The persona bundles: profile, voice, prompts and assets, and which one is active.
    </Placeholder>
  )
}
