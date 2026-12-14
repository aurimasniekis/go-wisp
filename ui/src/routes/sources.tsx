import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/sources')({ component: SourcesPage })

function SourcesPage() {
  return <ResourcePage kind="source" />
}
