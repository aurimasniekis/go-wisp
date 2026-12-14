import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/sso-providers')({ component: SSOProvidersPage })

function SSOProvidersPage() {
  return <ResourcePage kind="sso_provider" />
}
