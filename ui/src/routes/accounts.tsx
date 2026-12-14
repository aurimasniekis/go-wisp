import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/accounts')({ component: Accounts })

function Accounts() {
  return (
    <Placeholder title="Accounts" description="Who may sign in to the console." hub="access">
      Console accounts with their roles, second factor and OIDC links, and their sessions.
    </Placeholder>
  )
}
