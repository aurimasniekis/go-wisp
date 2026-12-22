import { createTheme, v8CssVariablesResolver, type CSSVariablesResolver, type MantineColorsTuple } from '@mantine/core'
import { accentFg, dark, light } from './palette'

// Ten-step tuples. indigo is go-orbit's primary (#6366F1 at 5; #5F62E7, its solid fill for white text, at 6); the
// others are go-orbit's accents: time (amber), location (emerald), urgent (rose) and mcp (purple).
export const indigo: MantineColorsTuple = ['#EEF2FF', '#E0E7FF', '#C7D2FE', '#A5B4FC', '#818CF8', '#6366F1', '#5F62E7', '#5558E3', '#4F46E5', '#4338CA']
export const time: MantineColorsTuple = ['#FFFBEB', '#FEF3C7', '#FDE68A', '#FCD34D', '#FBBF24', '#F59E0B', '#D97706', '#B45309', '#92400E', '#78350F']
export const location: MantineColorsTuple = ['#ECFDF5', '#D1FAE5', '#A7F3D0', '#6EE7B7', '#34D399', '#10B981', '#059669', '#047857', '#065F46', '#064E3B']
export const urgent: MantineColorsTuple = ['#FFF1F2', '#FFE4E6', '#FECDD3', '#FDA4AF', '#FB7185', '#F43F5E', '#E11D48', '#BE123C', '#9F1239', '#881337']
export const mcp: MantineColorsTuple = ['#FAF5FF', '#F3E8FF', '#E9D5FF', '#D8B4FE', '#C084FC', '#A855F7', '#9333EA', '#7E22CE', '#6B21A8', '#581C87']
// Mantine's dark scale, from go-orbit's surfaces: 0 text, 2 dimmed, 4 borders, 5 elevated, 6 hover, 7 surface.
const wispDark: MantineColorsTuple = [dark.text, '#C9CDD4', dark.secondary, dark.muted, dark.borderSolid, dark.elevated, dark.surfaceHover, dark.surface, dark.canvas, dark.sidebar]

export const ACCENTS = { indigo, time, location, urgent, mcp }

export const PRIMARY_SHADE = { light: 7, dark: 6 } as const

export const theme = createTheme({
  primaryColor: 'indigo',
  primaryShade: PRIMARY_SHADE,
  // Filled controls pick black or white text by the fill's luminance, so the bright accents (time, location) get dark text.
  autoContrast: true,
  colors: { indigo, time, location, urgent, mcp, dark: wispDark },
  fontFamily: "'Inter Variable', Inter, system-ui, -apple-system, 'Segoe UI', sans-serif",
  fontFamilyMonospace: "'JetBrains Mono Variable', 'JetBrains Mono', ui-monospace, SFMono-Regular, Menlo, monospace",
  headings: { fontFamily: "'Inter Variable', Inter, system-ui, sans-serif", fontWeight: '600' },
  defaultRadius: 'sm',
  radius: { xs: '2px', sm: '4px', md: '6px', lg: '8px', xl: '10px' },
  fontSizes: { xs: '12px', sm: '13px', md: '14px', lg: '16px', xl: '20px' },
  spacing: { xs: '6px', sm: '8px', md: '12px', lg: '16px', xl: '24px' },
  cursorType: 'pointer',
  // Mantine 9 made the medium weight 600; labels and titles here are 500. global.css keeps the 600 ones.
  fontWeights: { medium: '500' },
  components: {
    // Descriptions go under the field, so inputs in one row stay aligned with or without one.
    InputWrapper: { defaultProps: { inputWrapperOrder: ['label', 'input', 'description', 'error'] } },
    Button: { defaultProps: { size: 'xs' } },
    ActionIcon: { defaultProps: { size: 'md', variant: 'subtle', color: 'gray' } },
    TextInput: { defaultProps: { size: 'xs' } },
    PasswordInput: { defaultProps: { size: 'xs' } },
    NumberInput: { defaultProps: { size: 'xs' } },
    Select: { defaultProps: { size: 'xs' } },
    Textarea: { defaultProps: { size: 'xs' } },
    JsonInput: { defaultProps: { size: 'sm' } },
    SegmentedControl: { defaultProps: { size: 'xs' } },
    Badge: { defaultProps: { size: 'sm', radius: 'sm', variant: 'light' }, styles: { root: { textTransform: 'none', fontWeight: 600, letterSpacing: 0 } } },
    Table: { defaultProps: { fz: 'sm', verticalSpacing: 6, horizontalSpacing: 'sm', highlightOnHover: true } },
    Card: { defaultProps: { withBorder: true, padding: 'md', radius: 'md' }, styles: { root: { background: 'var(--wisp-surface)' } } },
    Tooltip: { defaultProps: { openDelay: 300, fz: 'xs' } },
    NavLink: { defaultProps: { py: 5 } },
    Modal: {
      defaultProps: { closeButtonProps: { 'aria-label': 'Close dialog' } },
      styles: { title: { fontWeight: 600, fontSize: 'var(--mantine-font-size-lg)' }, content: { overflowX: 'hidden' }, body: { overflowWrap: 'break-word' } },
    },
    Drawer: {
      defaultProps: { closeButtonProps: { 'aria-label': 'Close panel' } },
      styles: { title: { fontWeight: 600, fontSize: 'var(--mantine-font-size-lg)' }, content: { overflowX: 'hidden' }, body: { overflowWrap: 'break-word' } },
    },
  },
})

function rgba(hex: string, a: number): string {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16))
  return `rgba(${r}, ${g}, ${b}, ${a})`
}

/**
 * The `light` variant (badges, alerts, light buttons) on the dark scheme, as go-orbit draws its chips: the accent's
 * light text color on a 14 % wash of the accent.
 */
function darkLightVariants(): Record<string, string> {
  const vars: Record<string, string> = {}
  for (const [name, c] of Object.entries(ACCENTS)) {
    const fg = accentFg[name as keyof typeof accentFg]
    vars[`--mantine-color-${name}-light-color`] = fg
    vars[`--mantine-color-${name}-light`] = rgba(c[5], 0.14)
    vars[`--mantine-color-${name}-light-hover`] = rgba(c[5], 0.2)
  }
  return vars
}

/**
 * The exact surfaces and text colors of both schemes as CSS variables, over Mantine 8's color variables: Mantine 9 draws
 * the `light` variants in solid shades instead of washes.
 */
export const cssVariablesResolver: CSSVariablesResolver = (t) => {
  const v8 = v8CssVariablesResolver(t)
  return {
    variables: { ...v8.variables, '--wisp-mono': 'var(--mantine-font-family-monospace)' },
    light: {
      ...v8.light,
      '--mantine-color-body': light.canvas,
      '--mantine-color-text': light.text,
      '--mantine-color-dimmed': light.muted,
      '--mantine-color-default-border': light.border,
      '--mantine-color-anchor': indigo[PRIMARY_SHADE.light],
      '--wisp-surface': light.surface,
      '--wisp-sidebar': light.sidebar,
      '--wisp-elevated': light.elevated,
    },
    dark: {
      ...v8.dark,
      '--mantine-color-body': dark.canvas,
      '--mantine-color-text': dark.text,
      '--mantine-color-dimmed': dark.muted,
      '--mantine-color-default-border': dark.border,
      '--mantine-color-anchor': accentFg.indigo,
      '--wisp-surface': dark.surface,
      '--wisp-sidebar': dark.sidebar,
      '--wisp-elevated': dark.elevated,
      ...darkLightVariants(),
    },
  }
}
