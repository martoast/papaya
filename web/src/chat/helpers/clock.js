// The clock every chat module takes as an option, so tests can drive time by
// hand (see ../fakes/manualClock.js) while the page uses the real one.

/**
 * @typedef {object} Clock
 * @property {() => number} now  Milliseconds; only differences are used.
 * @property {(fn: () => void, ms: number) => unknown} setTimeout
 * @property {(handle: unknown) => void} clearTimeout
 */

/**
 * The browser's own clock.
 * @type {Clock}
 */
export const systemClock = {
  now: () => Date.now(),
  setTimeout: (fn, ms) => setTimeout(fn, ms),
  clearTimeout: (handle) => clearTimeout(handle),
}
