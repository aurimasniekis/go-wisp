import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/routines')({ component: RoutinesPage })

function RoutinesPage() {
  return <ResourcePage kind="routine" />
}
