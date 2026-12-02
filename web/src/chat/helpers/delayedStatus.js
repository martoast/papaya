// A transient status ("Reconnecting", "Saving") that never flickers: it shows
// only once it has lasted 400 ms, and once shown it stays at least 400 ms
// (docs/chat/14-interface-feel.md 14.3; T3's delayedStatus.ts). Urgent states
// (a permission request, a failure) skip the wait and show at once (12,
// "Observable triggers"); they still stay the minimum time.

import { systemClock } from './clock.js'

/** How long a status must last before it shows. */
export const SHOW_AFTER_MS = 400
/** How long a shown status stays at least. */
export const MIN_VISIBLE_MS = 400

/**
 * Creates a delayed status. Call set() with every change of the underlying
 * state; onChange receives what should be on screen (null for nothing), only
 * when that changes.
 * @param {object} options
 * @param {(shown: unknown) => void} options.onChange
 * @param {import('./clock.js').Clock} [options.clock]
 * @param {number} [options.showAfterMs]
 * @param {number} [options.minVisibleMs]
 * @returns {{
 *   set: (status: unknown, opts?: {urgent?: boolean}) => void,
 *   readonly shown: unknown,
 *   dispose: () => void,
 * }}
 */
export function createDelayedStatus({
  onChange,
  clock = systemClock,
  showAfterMs = SHOW_AFTER_MS,
  minVisibleMs = MIN_VISIBLE_MS,
}) {
  let shown = null
  let shownAt = 0
  let timer = null

  const cancel = () => {
    if (timer === null) return
    clock.clearTimeout(timer)
    timer = null
  }

  const display = (status) => {
    if (status === shown) return
    if (shown === null) shownAt = clock.now()
    shown = status
    onChange(status)
  }

  return {
    set(status, { urgent = false } = {}) {
      const wanted = status ?? null
      cancel()
      if (wanted === null) {
        if (shown === null) return
        const left = shownAt + minVisibleMs - clock.now()
        if (left <= 0) display(null)
        else timer = clock.setTimeout(() => {
          timer = null
          display(null)
        }, left)
        return
      }
      // Already on screen, or urgent: the new status replaces it at once.
      if (shown !== null || urgent) {
        display(wanted)
        return
      }
      timer = clock.setTimeout(() => {
        timer = null
        display(wanted)
      }, showAfterMs)
    },

    get shown() {
      return shown
    },

    dispose() {
      cancel()
    },
  }
}
