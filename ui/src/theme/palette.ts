// Wisp's colors: go-orbit's design tokens (web/src/styles/tokens.css in go-orbit) for the dark scheme, and a light
// scheme derived from them. contrast.test.ts checks every text color against the surfaces it appears on. go-orbit's
// elevated-hover (#2A303D) is left out: its muted text would fall below 4.5:1 there.

export const dark = {
  canvas: '#0F1115',
  sidebar: '#0C0E12',
  surface: '#161920',
  surfaceHover: '#1C2029',
  elevated: '#212632',
  border: 'rgba(255, 255, 255, 0.1)',
  borderSolid: '#2A2E36',
  text: '#F3F4F6',
  secondary: '#9CA3AF',
  muted: '#868D9B',
  faint: '#6B7280',
}

export const light = {
  canvas: '#F6F7F9',
  sidebar: '#EEF0F3',
  surface: '#FFFFFF',
  surfaceHover: '#F1F3F6',
  elevated: '#FFFFFF',
  border: '#E2E5EA',
  borderSolid: '#E2E5EA',
  text: '#111827',
  secondary: '#4B5563',
  muted: '#5B6270',
  faint: '#9CA3AF',
}

/** Accent text colors on the dark scheme (go-orbit's *-fg tokens): readable on every dark surface and on their wash. */
export const accentFg = {
  indigo: '#A5B4FC',
  time: '#FBBF24',
  location: '#34D399',
  urgent: '#FB7185',
  mcp: '#C084FC',
}
