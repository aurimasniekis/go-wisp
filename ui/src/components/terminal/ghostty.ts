import { init, Terminal } from 'ghostty-web'

let ready: Promise<void> | null = null

/** Loads the ghostty-web WebAssembly module once (the UI's CSP allows 'wasm-unsafe-eval' for it). */
export function loadGhostty(): Promise<void> {
  ready ??= init()
  return ready
}

/** The terminal's colors: the dark canvas, with a plain ANSI palette that reads on it. */
const theme = {
  background: '#0F1115',
  foreground: '#E5E7EB',
  cursor: '#A5B4FC',
  selectionBackground: '#2A3350',
  black: '#1F2937',
  red: '#F87171',
  green: '#34D399',
  yellow: '#FBBF24',
  blue: '#818CF8',
  magenta: '#C084FC',
  cyan: '#22D3EE',
  white: '#E5E7EB',
  brightBlack: '#6B7280',
  brightRed: '#FCA5A5',
  brightGreen: '#6EE7B7',
  brightYellow: '#FDE68A',
  brightBlue: '#A5B4FC',
  brightMagenta: '#D8B4FE',
  brightCyan: '#67E8F9',
  brightWhite: '#FFFFFF',
}

/** Creates a watch-only terminal: keyboard input is never sent anywhere. Workers' terminals are 120×40. */
export async function createTerminal(el: HTMLElement, cols = 120, rows = 40): Promise<Terminal> {
  await loadGhostty()
  const term = new Terminal({
    cols,
    rows,
    theme,
    fontSize: 13,
    fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', ui-monospace, Menlo, monospace",
    disableStdin: true,
    scrollback: 10_000,
    cursorBlink: false,
  })
  term.open(el)
  return term
}

/**
 * Disposes a terminal so the next one on the page still works. With ghostty-web 0.4.0, disposing a terminal that drew a
 * full-screen program (Claude Code's alternate screen) leaves the shared WebAssembly module in a state where the next
 * terminal's resize never returns and the tab hangs; a full reset (RIS, ESC c) written first avoids it, and
 * Terminal.reset() does not (found in go-spaceman with a real Claude Code recording).
 */
export function disposeTerminal(term: Terminal) {
  try {
    term.write('\x1bc')
  } finally {
    term.dispose()
  }
}

const MIN_FONT = 6
const MAX_FONT = 13

/**
 * Scales the font so the terminal's 200 columns fit the box's width. Below MIN_FONT the box scrolls sideways instead.
 */
export function fitFont(term: Terminal, box: HTMLElement) {
  const canvas = term.element?.querySelector('canvas')
  if (!canvas) return
  const have = canvas.getBoundingClientRect().width
  const want = box.clientWidth - 14 // the box's padding and border
  if (have <= 0 || want <= 0) return
  const next = Math.max(MIN_FONT, Math.min(MAX_FONT, Math.floor(((term.options.fontSize * want) / have) * 2) / 2))
  if (next !== term.options.fontSize) term.options.fontSize = next
}

/**
 * Lets the mouse wheel scroll the box around the terminal: ghostty-web cancels every wheel event over the terminal, so
 * a terminal taller than its box could not be scrolled. At the box's top or bottom the wheel goes to the scrollback.
 */
export function wheelScrollsBox(term: Terminal, box: HTMLElement): () => void {
  term.attachCustomWheelEventHandler((e) => {
    const max = box.scrollHeight - box.clientHeight
    if (max <= 0) return false
    const dy = e.deltaMode === WheelEvent.DOM_DELTA_LINE ? e.deltaY * 16 : e.deltaMode === WheelEvent.DOM_DELTA_PAGE ? e.deltaY * box.clientHeight : e.deltaY
    if ((dy > 0 && box.scrollTop < max - 1) || (dy < 0 && box.scrollTop > 0)) {
      box.scrollTop = Math.max(0, Math.min(max, box.scrollTop + dy))
      return true
    }
    return false
  })
  return () => term.attachCustomWheelEventHandler(undefined)
}
