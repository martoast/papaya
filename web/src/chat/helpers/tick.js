// One shared one-second tick for elapsed times ("Working for 1 m 12 s"). Each
// registered element gets its textContent written directly; nothing
// re-renders (docs/chat/14-interface-feel.md 14.3, 04-chat-ui.md 4.9). The
// element gets a class for tabular numerals, so digits do not shift.

import { systemClock } from './clock.js'

/** The class that gives an element tabular numerals (chat.css). */
export const TABULAR_CLASS = 'chat-tabular'

/**
 * Formats a duration the way the chat says it: "42 s", "1 m 12 s", "2 h 5 m".
 * @param {number} ms
 * @returns {string}
 */
export function formatElapsed(ms) {
  const s = Math.max(0, Math.floor(ms / 1000))
  if (s < 60) return `${s} s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} m ${s % 60} s`
  return `${Math.floor(m / 60)} h ${m % 60} m`
}

/**
 * Creates a ticker. The timer runs only while at least one element is
 * registered. An element that has left the document is dropped on the next
 * tick even if nobody unregistered it.
 * @param {object} [options]
 * @param {import('./clock.js').Clock} [options.clock]
 * @param {number} [options.intervalMs]
 * @returns {{
 *   register: (el: Element, since: number, format?: (ms: number) => string) => () => void,
 *   unregister: (el: Element) => void,
 *   readonly size: number,
 * }}
 */
export function createTicker({ clock = systemClock, intervalMs = 1000 } = {}) {
  const entries = new Map() // element -> { since, format }
  let timer = null

  const write = (el, { since, format }) => {
    const text = format(clock.now() - since)
    if (el.textContent !== text) el.textContent = text
  }

  const stop = () => {
    if (timer === null) return
    clock.clearTimeout(timer)
    timer = null
  }

  const tick = () => {
    timer = null
    for (const [el, entry] of entries) {
      if (el.isConnected === false) entries.delete(el)
      else write(el, entry)
    }
    if (entries.size) timer = clock.setTimeout(tick, intervalMs)
  }

  const api = {
    register(el, since, format = formatElapsed) {
      el.classList?.add(TABULAR_CLASS)
      const entry = { since, format }
      entries.set(el, entry)
      write(el, entry)
      if (timer === null) timer = clock.setTimeout(tick, intervalMs)
      return () => api.unregister(el)
    },

    unregister(el) {
      entries.delete(el)
      if (!entries.size) stop()
    },

    get size() {
      return entries.size
    },
  }
  return api
}

let shared = null

/**
 * The page's one shared ticker.
 * @returns {ReturnType<typeof createTicker>}
 */
export function sharedTicker() {
  shared ??= createTicker()
  return shared
}
