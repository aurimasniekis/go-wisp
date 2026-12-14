import { ApiError } from '@/api/client'

/**
 * Step-up for sensitive actions (docs/console.md, "Accounts and sign-in"): when the API answers 401 reauth_required
 * or mfa_required, the page asks for the password (and the second factor) in a modal, calls POST /auth/reauth, and
 * the action is tried once more. The modal (StepUpModal, in the shell) registers itself here.
 */

export type StepUpNeed = 'password' | 'mfa'

let ask: ((need: StepUpNeed) => Promise<boolean>) | null = null

/** Called by the modal: how to ask. Returns the unregister function. */
export function registerStepUp(fn: (need: StepUpNeed) => Promise<boolean>): () => void {
  ask = fn
  return () => {
    if (ask === fn) ask = null
  }
}

export function stepUpNeed(e: unknown): StepUpNeed | null {
  if (!(e instanceof ApiError) || e.status !== 401) return null
  return e.code === 'reauth_required' ? 'password' : e.code === 'mfa_required' ? 'mfa' : null
}

/** Runs fn; if it needs a recent sign-in, asks for one and runs it again. */
export async function withStepUp<T>(fn: () => Promise<T>): Promise<T> {
  try {
    return await fn()
  } catch (e) {
    const need = stepUpNeed(e)
    if (!need || !ask || !(await ask(need))) throw e
    return await fn()
  }
}
