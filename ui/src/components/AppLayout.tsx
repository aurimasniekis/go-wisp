import { ActionIcon, AppShell, Badge, Group, Menu, NavLink, ScrollArea, Stack, Text, Tooltip, UnstyledButton, useComputedColorScheme, useMantineColorScheme, VisuallyHidden } from '@mantine/core'
import { useDisclosure, useLocalStorage } from '@mantine/hooks'
import { IconLayoutSidebarLeftCollapse, IconLayoutSidebarLeftExpand, IconLogout, IconMoon, IconSettings, IconSun, IconUserCircle } from '@tabler/icons-react'
import { Link, useRouterState } from '@tanstack/react-router'
import type { ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { signOut } from '@/api/auth'
import { useFeedback, useMe } from '@/api/queries'
import { onPath, visibleHubs, visibleNav } from '@/lib/nav'
import { notifyError } from '@/lib/notify'
import { useWatch, type LiveState } from '@/lib/watch'
import { ChatDock } from './chat/ChatDock'
import { Logo } from './Logo'
import { StepUpModal } from './StepUpModal'

export type { LiveState }

/** The change feed's state (GET /api/v1/watch, followed by useWatch). */
function LiveIndicator({ state }: { state: LiveState }) {
  const color = state === 'live' ? 'location' : state === 'connecting' ? 'time' : 'gray'
  const label = state === 'live' ? 'Live updates connected' : state === 'connecting' ? 'Connecting to live updates…' : 'Live updates offline'
  return (
    <Tooltip label={label}>
      <Badge color={color} variant="dot" size="sm" aria-label={label}>{state}</Badge>
    </Tooltip>
  )
}

function UserMenu() {
  const me = useMe().data
  const qc = useQueryClient()
  const name = me?.user?.name || me?.user?.username || 'Not signed in'
  const leave = async () => {
    try {
      await signOut(me?.user?.id)
    } catch (e) {
      notifyError(e, 'Still signed in')
      return
    }
    qc.clear()
    window.location.assign('/sign-in')
  }
  return (
    <Menu position="bottom-end" width={200}>
      <Menu.Target>
        <UnstyledButton aria-label={`${name}, account menu`}>
          <Group gap={6} wrap="nowrap">
            <IconUserCircle size={18} />
            <Text size="sm" visibleFrom="sm">{name}</Text>
          </Group>
        </UnstyledButton>
      </Menu.Target>
      <Menu.Dropdown>
        <Menu.Label>{me?.user?.username ?? name}</Menu.Label>
        {me?.user ? (
          <>
            <Menu.Item component={Link} to="/account" leftSection={<IconSettings size={14} />}>Account</Menu.Item>
            <Menu.Item leftSection={<IconLogout size={14} />} onClick={() => void leave()}>Sign out</Menu.Item>
          </>
        ) : (
          <Menu.Item component={Link} to="/sign-in" leftSection={<IconUserCircle size={14} />}>Sign in</Menu.Item>
        )}
      </Menu.Dropdown>
    </Menu>
  )
}

export function AppLayout({ children }: { children: ReactNode }) {
  const [collapsed, setCollapsed] = useLocalStorage({ key: 'wisp.sidebar.collapsed', defaultValue: false })
  const [mobileOpen, { toggle: toggleMobile, close: closeMobile }] = useDisclosure(false)
  const { setColorScheme } = useMantineColorScheme()
  const scheme = useComputedColorScheme('dark')
  const path = useRouterState({ select: (s) => s.location.pathname })
  const me = useMe().data
  const items = visibleNav(me)
  const hubItems = visibleHubs(me)
  const live = useWatch()
  // Unresolved (open or acknowledged) feedback; a full page reads as its size.
  const openFeedback = useFeedback({ state: 'unresolved' }, 200).data?.pages[0]?.items.length ?? 0
  const width = collapsed ? 52 : 200

  return (
    <AppShell header={{ height: 40 }} navbar={{ width, breakpoint: 'sm', collapsed: { mobile: !mobileOpen } }} padding="md">
      <AppShell.Header px="sm">
        <Group h="100%" justify="space-between" wrap="nowrap">
          <Group gap="xs" wrap="nowrap">
            <ActionIcon hiddenFrom="sm" onClick={toggleMobile} aria-label="Toggle navigation">
              <IconLayoutSidebarLeftExpand size={16} />
            </ActionIcon>
            <Logo />
            <Text fw={600} size="md" visibleFrom="sm">Wisp</Text>
            <VisuallyHidden hiddenFrom="sm">Wisp</VisuallyHidden>
          </Group>
          <Group gap="sm" wrap="nowrap">
            <LiveIndicator state={live} />
            <Tooltip label={scheme === 'dark' ? 'Light scheme' : 'Dark scheme'}>
              <ActionIcon onClick={() => setColorScheme(scheme === 'dark' ? 'light' : 'dark')} aria-label="Toggle color scheme">
                {scheme === 'dark' ? <IconSun size={16} /> : <IconMoon size={16} />}
              </ActionIcon>
            </Tooltip>
            <UserMenu />
          </Group>
        </Group>
      </AppShell.Header>

      <AppShell.Navbar p={6} aria-label="Main navigation">
        <AppShell.Section grow component={ScrollArea}>
          <Stack gap={8}>
            <Stack gap={1}>
              {!collapsed && <Text size="xs" c="dimmed" fw={600} tt="uppercase" px={8} pt={4}>Work</Text>}
              {items.map((n) => {
                const badge = n.feedbackBadge && openFeedback > 0
                const link = (
                  <NavLink key={n.to} component={Link} to={n.to} active={onPath(path, n.to)} label={collapsed ? undefined : n.label}
                    leftSection={<n.icon size={16} stroke={1.6} />} onClick={closeMobile}
                    // Collapsed links show no text, so they are named; expanded ones are named by their visible text.
                    aria-label={collapsed ? (badge ? `${n.label}, ${openFeedback} unresolved` : n.label) : undefined}
                    rightSection={badge && !collapsed ? <Badge size="xs" color="time" circle={openFeedback < 10}>{openFeedback}<VisuallyHidden> unresolved</VisuallyHidden></Badge> : undefined} />
                )
                return collapsed ? <Tooltip key={n.to} label={n.label} position="right">{link}</Tooltip> : link
              })}
            </Stack>
            {hubItems.length > 0 && (
              <Stack gap={1}>
                {!collapsed && <Text size="xs" c="dimmed" fw={600} tt="uppercase" px={8} pt={4}>Settings</Text>}
                {hubItems.map((h) => {
                  // A hub is active on any of its pages; it opens on the first tab the user may see.
                  const link = (
                    <NavLink key={h.key} component={Link} to={h.tabs[0].to} active={h.tabs.some((t) => onPath(path, t.to))} label={collapsed ? undefined : h.label}
                      leftSection={<h.icon size={16} stroke={1.6} />} onClick={closeMobile} aria-label={collapsed ? h.label : undefined} />
                  )
                  return collapsed ? <Tooltip key={h.key} label={h.label} position="right">{link}</Tooltip> : link
                })}
              </Stack>
            )}
          </Stack>
        </AppShell.Section>
        <AppShell.Section visibleFrom="sm">
          <NavLink onClick={() => setCollapsed(!collapsed)} label={collapsed ? undefined : 'Collapse'} aria-label={collapsed ? 'Expand sidebar' : 'Collapse sidebar'}
            leftSection={collapsed ? <IconLayoutSidebarLeftExpand size={16} /> : <IconLayoutSidebarLeftCollapse size={16} />} />
        </AppShell.Section>
      </AppShell.Navbar>

      {/* Room below the page for the chat bubble. */}
      <AppShell.Main pb={96}>{children}</AppShell.Main>
      <ChatDock />
      <StepUpModal />
    </AppShell>
  )
}
