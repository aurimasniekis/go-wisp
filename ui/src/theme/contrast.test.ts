import { describe, expect, it } from 'vitest'
import { accentFg, dark, light } from './palette'
import { ACCENTS, indigo, PRIMARY_SHADE } from './theme'

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

export function contrast(a: string, b: string): number {
  const [x, y] = [luminance(a), luminance(b)].sort((p, q) => q - p)
  return (x + 0.05) / (y + 0.05)
}

const mix = (fg: string, bg: string, a: number) =>
  '#' + [1, 3, 5].map((i) => Math.round(parseInt(fg.slice(i, i + 2), 16) * a + parseInt(bg.slice(i, i + 2), 16) * (1 - a)).toString(16).padStart(2, '0')).join('')

// WCAG 2.1 AA: 4.5:1 for normal text, on every surface the text appears on.
describe('text contrast', () => {
  const surfaces = (s: typeof dark) => [s.canvas, s.sidebar, s.surface, s.surfaceHover, s.elevated]
  const cases: [string, string, string][] = []
  for (const [scheme, s] of [['dark', dark], ['light', light]] as const) {
    for (const bg of surfaces(s)) {
      cases.push([`${scheme} text on ${bg}`, s.text, bg])
      cases.push([`${scheme} secondary on ${bg}`, s.secondary, bg])
      cases.push([`${scheme} muted on ${bg}`, s.muted, bg])
    }
  }
  it.each(cases)('%s', (_, fg, bg) => {
    expect(contrast(fg, bg)).toBeGreaterThanOrEqual(4.5)
  })
})

describe('primary', () => {
  it('white on the filled shades and their hover', () => {
    for (const shade of [PRIMARY_SHADE.dark, PRIMARY_SHADE.dark + 1, PRIMARY_SHADE.light, PRIMARY_SHADE.light + 1]) {
      expect(contrast('#FFFFFF', indigo[shade])).toBeGreaterThanOrEqual(4.5)
    }
  })
  it('links on the light surfaces', () => {
    for (const bg of [light.canvas, light.surface]) expect(contrast(indigo[PRIMARY_SHADE.light], bg)).toBeGreaterThanOrEqual(4.5)
  })
})

// Light-variant chips on the dark scheme: the accent's text color on its wash over each surface.
describe('dark accent chips', () => {
  it.each(Object.entries(ACCENTS))('%s', (name, c) => {
    const fg = accentFg[name as keyof typeof accentFg]
    for (const bg of [dark.canvas, dark.surface, dark.elevated]) {
      expect(contrast(fg, bg)).toBeGreaterThanOrEqual(4.5)
      expect(contrast(fg, mix(c[5], bg, 0.2))).toBeGreaterThanOrEqual(4.5)
    }
  })
})
