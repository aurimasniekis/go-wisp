import {
  IconActivity, IconBrain, IconBrandTelegram, IconHeartbeat, IconMicrophone, IconFlask, IconLayoutDashboard, IconMessageCircle, IconMessages, IconMessageStar, IconAdjustments, IconShieldLock, IconListDetails, IconTerminal2,
} from '@tabler/icons-react'
import type { Me } from '@/api/client'

export type Path =
  | '/' | '/conversations' | '/feedback' | '/chat' | '/playground' | '/brain' | '/workers' | '/voice' | '/telegram' | '/health' | '/audit'
  | '/operators' | '/personas' | '/front' | '/brain-settings' | '/sources' | '/status' | '/abilities' | '/phrases' | '/prompts'
  | '/mcp-servers' | '/routines' | '/settings'
  | '/accounts' | '/tokens' | '/secrets' | '/sso-providers'

interface Visibility {
  /** Shown only to administrators (the API decides; this only hides links that would be refused). */
  admin?: boolean
}

export interface NavItem extends Visibility {
  to: Path
  label: string
  icon: typeof IconActivity
  /** Shows the number of open feedback items. */
  feedbackBadge?: boolean
}

/** A page that belongs to a hub: listed as a tab on every member page and in the hub's sidebar entry. */
export interface HubTab extends Visibility {
  to: Path
  label: string
}

export type HubKey = 'configuration' | 'access'

export interface Hub {
  key: HubKey
  /** The hub's own entry route; it redirects to the first tab the user may see. */
  to: '/configuration' | '/access'
  label: string
  icon: typeof IconActivity
  tabs: HubTab[]
}

/** The sidebar's plain entries (docs/console.md, "Web UI"). */
export const nav: NavItem[] = [
  { to: '/', label: 'Overview', icon: IconLayoutDashboard },
  { to: '/conversations', label: 'Conversations', icon: IconMessages },
  { to: '/feedback', label: 'Feedback', icon: IconMessageStar, feedbackBadge: true },
  { to: '/chat', label: 'Chat', icon: IconMessageCircle },
  { to: '/playground', label: 'Playground', icon: IconFlask },
  { to: '/brain', label: 'Brain', icon: IconBrain },
  { to: '/workers', label: 'Workers', icon: IconTerminal2 },
  { to: '/voice', label: 'Voice', icon: IconMicrophone, admin: true },
  { to: '/telegram', label: 'Telegram', icon: IconBrandTelegram, admin: true },
  { to: '/health', label: 'Health', icon: IconHeartbeat, admin: true },
  { to: '/audit', label: 'Audit', icon: IconListDetails, admin: true },
]

/** Every page keeps its own URL; a hub only groups them. */
export const hubs: Hub[] = [
  {
    key: 'configuration', to: '/configuration', label: 'Configuration', icon: IconAdjustments,
    tabs: [
      { to: '/operators', label: 'Operators', admin: true },
      { to: '/personas', label: 'Personas', admin: true },
      { to: '/front', label: 'Front', admin: true },
      { to: '/brain-settings', label: 'Brain', admin: true },
      { to: '/sources', label: 'Sources', admin: true },
      { to: '/status', label: 'Status', admin: true },
      { to: '/abilities', label: 'Abilities', admin: true },
      { to: '/phrases', label: 'Phrases', admin: true },
      { to: '/prompts', label: 'Prompts', admin: true },
      { to: '/mcp-servers', label: 'MCP servers', admin: true },
      { to: '/routines', label: 'Routines', admin: true },
      { to: '/settings', label: 'Settings', admin: true },
    ],
  },
  {
    key: 'access', to: '/access', label: 'Access', icon: IconShieldLock,
    tabs: [
      { to: '/accounts', label: 'Accounts', admin: true },
      { to: '/tokens', label: 'API tokens' },
      { to: '/secrets', label: 'Secrets', admin: true },
      { to: '/sso-providers', label: 'SSO providers', admin: true },
    ],
  },
]

/** Whether `me` may see an entry (the API refuses what the account may not do in any case). */
const shown = (v: Visibility, me: Pick<Me, 'roles'> | null | undefined) => !v.admin || !me || me.roles.includes('admin')

export function visibleNav(me: Pick<Me, 'roles'> | null | undefined): NavItem[] {
  return nav.filter((n) => shown(n, me))
}

/** The tabs of a hub the user may see. */
export function visibleTabs(hub: Hub, me: Pick<Me, 'roles'> | null | undefined): HubTab[] {
  return hub.tabs.filter((t) => shown(t, me))
}

/** The hubs with at least one visible tab, each with only its visible tabs. */
export function visibleHubs(me: Pick<Me, 'roles'> | null | undefined): Hub[] {
  return hubs.map((h) => ({ ...h, tabs: visibleTabs(h, me) })).filter((h) => h.tabs.length > 0)
}

export function hubOf(key: HubKey): Hub {
  return hubs.find((h) => h.key === key) as Hub
}

/** True when `path` is the page `to` or one of its detail pages. */
export function onPath(path: string, to: string): boolean {
  return to === '/' ? path === '/' : path === to || path.startsWith(`${to}/`)
}
