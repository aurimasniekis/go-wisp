/**
 * What is left in a message box once `sent` has gone out: what was typed after it while it was on its way, or all of it
 * when the box no longer starts with what was sent.
 */
export function unsent(now: string, sent: string): string {
  if (!now.startsWith(sent)) return now
  const rest = now.slice(sent.length)
  return rest === '' || /\s$/.test(sent) || /^\s/.test(rest) ? rest.trimStart() : now
}
