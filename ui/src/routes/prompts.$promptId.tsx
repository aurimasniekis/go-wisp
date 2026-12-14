import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/prompts/$promptId')({ component: Prompt })

function Prompt() {
  const { promptId } = Route.useParams()
  return (
    <Placeholder title={<>Prompt <span className="mono">{promptId}</span></>} description="One prompt and its versions." hub="configuration">
      The prompt editor with its draft, published versions and diffs, and the feedback that led to each change.
    </Placeholder>
  )
}
