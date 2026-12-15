import { createContext, useContext } from 'react'
import type { Thread } from '@/api/client'

/** What every item row on a conversation page needs: its feedback, the item to bring into view, and how to comment. */
export interface ConversationView {
  conversation: string
  /** The conversation's operator, whose files its messages name. */
  operator?: string
  /** Feedback threads by item id. */
  threads: Map<string, Thread[]>
  /** The item to bring into view and highlight (?item=). */
  focus?: string
  labels: string[]
  /** Opens the feedback form for one item. */
  comment: (item: string) => void
}

export const ConversationContext = createContext<ConversationView>({ conversation: '', threads: new Map(), labels: [], comment: () => {} })

export const useConversationView = () => useContext(ConversationContext)
