import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/phrases')({ component: Phrases })

function Phrases() {
  return (
    <Placeholder title="Phrases" description="Fixed lines for common moments." hub="configuration">
      Pre-written phrases and voice lines by moment and persona, with previews.
    </Placeholder>
  )
}
