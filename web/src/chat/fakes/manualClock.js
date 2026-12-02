// A clock that moves only when a test says so. Used by the unit tests of the
// socket, the mock socket and the helpers; never imported by the page.

/**
 * Creates a manual clock with the same shape as systemClock plus controls.
 * Timers due at the same moment run in the order they were set.
 * @param {number} [start]
 * @returns {import('../helpers/clock.js').Clock & {
 *   advance: (ms: number) => void,
 *   runAll: (limit?: number) => number,
 *   pending: () => number,
 * }}
 */
export function createManualClock(start = 0) {
  let now = start
  let nextId = 1
  const timers = new Map()

  const earliest = () => {
    let best = null
    for (const t of timers.values()) {
      if (!best || t.at < best.at || (t.at === best.at && t.id < best.id)) best = t
    }
    return best
  }

  const runOne = (t) => {
    timers.delete(t.id)
    now = Math.max(now, t.at)
    t.fn()
  }

  return {
    now: () => now,
    setTimeout(fn, ms = 0) {
      const id = nextId++
      timers.set(id, { id, at: now + Math.max(0, ms), fn })
      return id
    },
    clearTimeout(id) {
      timers.delete(id)
    },
    /** Moves time forward by ms, running every timer that falls due. */
    advance(ms) {
      const end = now + ms
      for (let t = earliest(); t && t.at <= end; t = earliest()) runOne(t)
      now = end
    },
    /** Runs timers, moving time as needed, until none is left. Returns how many ran. */
    runAll(limit = 100_000) {
      let n = 0
      for (let t = earliest(); t; t = earliest()) {
        if (++n > limit) throw new Error('manual clock: timers never settle')
        runOne(t)
      }
      return n
    },
    /** How many timers are waiting. */
    pending: () => timers.size,
  }
}
