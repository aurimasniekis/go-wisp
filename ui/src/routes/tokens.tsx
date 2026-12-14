import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/tokens')({ component: Tokens })

function Tokens() {
  return (
    <Placeholder title="API tokens" description="Tokens for the API and Terralink." hub="access">
      API tokens with their scopes, last use and expiry; a new token is shown once.
    </Placeholder>
  )
}
