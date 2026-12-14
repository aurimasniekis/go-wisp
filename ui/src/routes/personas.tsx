import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/personas')({ component: PersonasPage })

function PersonasPage() {
  return <ResourcePage kind="persona" />
}
