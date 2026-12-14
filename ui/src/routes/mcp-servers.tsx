import { createFileRoute } from '@tanstack/react-router'
import { ResourcePage } from '@/components/ResourcePage'

export const Route = createFileRoute('/mcp-servers')({ component: McpServersPage })

function McpServersPage() {
  return <ResourcePage kind="mcp_server" />
}
