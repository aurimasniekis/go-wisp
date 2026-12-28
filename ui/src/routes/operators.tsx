import { createFileRoute } from '@tanstack/react-router'
import { AppTalks } from '@/components/AppTalks'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/operators')({ component: OperatorsPage })

function OperatorsPage() {
  return (
    <ResourcePage kind="operator">
      <AppTalks />
    </ResourcePage>
  )
}
