import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/routines')({ component: Routines })

function Routines() {
  return (
    <Placeholder title="Routines" description="Work the brain does on a schedule or a trigger." hub="configuration">
      Routines with their schedule or trigger, prompt, last runs and the conversations they started.
    </Placeholder>
  )
}
