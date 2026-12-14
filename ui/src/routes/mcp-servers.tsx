import { createFileRoute } from '@tanstack/react-router'
import { Placeholder } from '@/components/Placeholder'

export const Route = createFileRoute('/mcp-servers')({ component: McpServers })

function McpServers() {
  return (
    <Placeholder title="MCP servers" description="Tool servers passed to the brain and its helpers." hub="configuration">
      MCP servers configured in the database (from the UI, the API, Terralink or YAML): transport, URL or command, secrets, and which agents get each.
    </Placeholder>
  )
}
