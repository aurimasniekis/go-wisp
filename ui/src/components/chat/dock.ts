import { useLocalStorage } from '@mantine/hooks'

export type Source = 'web_chat' | 'api'

/** Where the chat window is and what it shows, kept across pages and reloads. */
export interface DockState {
  open: boolean
  w: number
  h: number
  operator?: string
  source: Source
}

export const DOCK_KEY = 'wisp.chat'
export const DEFAULT: DockState = { open: false, w: 380, h: 560, source: 'web_chat' }
export const MIN_W = 320
export const MIN_H = 360

/** The chat window's state; every caller shares it (and a /chat link opens it). */
export function useDock() {
  return useLocalStorage<DockState>({ key: DOCK_KEY, defaultValue: DEFAULT, getInitialValueInEffect: false })
}
