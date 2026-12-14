import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/status')({ component: StatusPage })

function StatusPage() {
  return <ResourcePage kind="status_field" />
}
