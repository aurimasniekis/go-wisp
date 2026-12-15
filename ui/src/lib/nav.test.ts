import { describe, expect, it } from 'vitest'
import { routeTree } from '@/routeTree.gen'
import { QueryClient } from '@tanstack/react-query'
import { createRouter } from '@tanstack/react-router'
import { hubs, nav, onPath, visibleHubs, visibleNav } from './nav'

describe('nav', () => {
  const router = createRouter({ routeTree, context: { queryClient: new QueryClient() } })
  const paths = new Set(Object.keys(router.routesByPath))

  it('every entry and hub tab has a route', () => {
    for (const to of [...nav.map((n) => n.to), ...hubs.flatMap((h) => [h.to, ...h.tabs.map((t) => t.to)])]) {
      expect(paths.has(to), to).toBe(true)
    }
  })

  it('hides administrator pages from other roles', () => {
    const operator = { roles: ['operator'] }
    expect(visibleNav(operator).some((n) => n.to === '/audit')).toBe(false)
    expect(visibleHubs(operator).find((h) => h.key === 'access')?.tabs.map((t) => t.to)).toEqual(['/tokens'])
    expect(visibleHubs(operator).some((h) => h.key === 'configuration')).toBe(false)
    expect(visibleNav(operator).map((n) => n.to)).toEqual(['/', '/conversations', '/feedback', '/playground', '/brain', '/memory', '/workers'])
    expect(visibleNav({ roles: ['admin'] }).some((n) => n.to === '/audit')).toBe(true)
  })

  it('matches detail pages', () => {
    expect(onPath('/prompts/front', '/prompts')).toBe(true)
    expect(onPath('/promptsx', '/prompts')).toBe(false)
    expect(onPath('/conversations', '/')).toBe(false)
  })
})
