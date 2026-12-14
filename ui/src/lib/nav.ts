import {
  IconActivity, IconBrain, IconFlask, IconLayoutDashboard, IconMessages, IconMessageStar, IconAdjustments, IconShieldLock, IconListDetails,
} from '@tabler/icons-react'
import type { Me } from '@/api/client'

export type Path =
  | '/' | '/conversations' | '/feedback' | '/playground' | '/brain' | '/audit'
  | '/operators' | '/personas' | '/front' | '/brain-settings' | '/sources' | '/status' | '/abilities' | '/phrases' | '/prompts'
  | '/mcp-servers' | '/routines' | '/settings'
  | '/accounts' | '/tokens' | '/secrets'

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
  { to: '/playground', label: 'Playground', icon: IconFlask },
  { to: '/brain', label: 'Brain', icon: IconBrain },
  { to: '/audit', label: 'Audit', icon: IconListDetails, admin: true },
]

/** Every page keeps its own URL; a hub only groups them. */
export const hubs: Hub[] = [
  {
    key: 'configuration', to: '/configuration', label: 'Configuration', icon: IconAdjustments,
    tabs: [
      { to: '/operators', label: 'Operators' },
      { to: '/personas', label: 'Personas' },
      { to: '/front', label: 'Front' },
      { to: '/brain-settings', label: 'Brain' },
      { to: '/sources', label: 'Sources' },
      { to: '/status', label: 'Status' },
      { to: '/abilities', label: 'Abilities' },
      { to: '/phrases', label: 'Phrases' },
      { to: '/prompts', label: 'Prompts' },
      { to: '/mcp-servers', label: 'MCP servers' },
      { to: '/routines', label: 'Routines' },
      { to: '/settings', label: 'Settings' },
    ],
  },
  {
    key: 'access', to: '/access', label: 'Access', icon: IconShieldLock,
    tabs: [
      { to: '/accounts', label: 'Accounts', admin: true },
      { to: '/tokens', label: 'API tokens' },
      { to: '/secrets', label: 'Secrets', admin: true },
    ],
  },
]

/**
 * Whether `me` may see an entry. Without an account (sign-in is not wired yet) everything is shown; the API refuses
 * what the account may not do.
 */
const shown = (v: Visibility, me: Me | null | undefined) => !v.admin || !me || me.roles.includes('admin')

export function visibleNav(me: Me | null | undefined): NavItem[] {
  return nav.filter((n) => shown(n, me))
}

/** The tabs of a hub the user may see. */
export function visibleTabs(hub: Hub, me: Me | null | undefined): HubTab[] {
  return hub.tabs.filter((t) => shown(t, me))
}

/** The hubs with at least one visible tab, each with only its visible tabs. */
export function visibleHubs(me: Me | null | undefined): Hub[] {
  return hubs.map((h) => ({ ...h, tabs: visibleTabs(h, me) })).filter((h) => h.tabs.length > 0)
}

export function hubOf(key: HubKey): Hub {
  return hubs.find((h) => h.key === key) as Hub
}

/** True when `path` is the page `to` or one of its detail pages. */
export function onPath(path: string, to: string): boolean {
  return to === '/' ? path === '/' : path === to || path.startsWith(`${to}/`)
}
