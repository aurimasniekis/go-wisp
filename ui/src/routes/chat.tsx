import { Navigate, createFileRoute } from '@tanstack/react-router'
import { useEffect } from 'react'
import { useDock } from '@/components/chat/ChatDock'

export const Route = createFileRoute('/chat')({ component: OpenChat })

/** The web chat lives in the messenger at the bottom right of every page: an old /chat link opens it there. */
function OpenChat() {
  const [dock, setDock] = useDock()
  useEffect(() => {
    if (!dock.open) setDock({ ...dock, open: true })
  }, [dock, setDock])
  return <Navigate to="/" replace />
}
