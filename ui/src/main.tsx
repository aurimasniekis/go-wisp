import '@fontsource-variable/inter'
import '@fontsource-variable/jetbrains-mono'
import '@mantine/core/styles.css'
import '@mantine/notifications/styles.css'
import './theme/global.css'

import { MantineProvider } from '@mantine/core'
import { Notifications } from '@mantine/notifications'
import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { lazy, StrictMode, Suspense } from 'react'
import { createRoot } from 'react-dom/client'
import { installChunkReload } from './lib/chunkReload'
import { queryClient, router } from './router'
import { cssVariablesResolver, theme } from './theme/theme'

// One devtools panel (Query and Router), in development only.
const Devtools = import.meta.env.DEV ? lazy(() => import('./components/Devtools')) : () => null

// Before the app renders, so a chunk that fails on the first navigation already reloads once.
installChunkReload()

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <MantineProvider theme={theme} cssVariablesResolver={cssVariablesResolver} defaultColorScheme="dark">
      <Notifications position="bottom-right" limit={4} allowDragDismiss={false} allowScrollDismiss={false} pauseResetOnHover="notification" />
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
        <Suspense fallback={null}>
          <Devtools />
        </Suspense>
      </QueryClientProvider>
    </MantineProvider>
  </StrictMode>,
)
