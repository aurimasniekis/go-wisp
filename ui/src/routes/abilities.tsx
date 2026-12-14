import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/abilities')({ component: AbilitiesPage })

function AbilitiesPage() {
  return <ResourcePage kind="ability" />
}
