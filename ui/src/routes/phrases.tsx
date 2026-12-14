import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/phrases')({ component: PhrasesPage })

function PhrasesPage() {
  return <ResourcePage kind="phrase_list" />
}
