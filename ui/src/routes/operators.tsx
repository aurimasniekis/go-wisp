import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/operators')({ component: OperatorsPage })

function OperatorsPage() {
  return <ResourcePage kind="operator" />
}
