import { TanStackDevtools } from '@tanstack/react-devtools'
import { ReactQueryDevtoolsPanel } from '@tanstack/react-query-devtools'
import { TanStackRouterDevtoolsPanel } from '@tanstack/react-router-devtools'
import { router } from '@/router'

/** TanStack's devtools in one panel: Query and Router as its tabs. Loaded in development only (main.tsx). */
export default function Devtools() {
  return (
    <TanStackDevtools
      config={{ position: 'bottom-left' }}
      plugins={[
        { name: 'TanStack Query', render: <ReactQueryDevtoolsPanel /> },
        { name: 'TanStack Router', render: <TanStackRouterDevtoolsPanel router={router} /> },
      ]}
    />
  )
}
