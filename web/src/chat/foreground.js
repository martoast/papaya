// Which chat is in front, for the page (Sol, review of 54fc9b6, blocking 3):
// the one chat a person can see and act in right now, or none (a phone on
// its home, a terminal in front). Only that chat may answer a request; a
// chat that leaves the front loses any answer still on its way.

let current = null // threadId in front, or null
const listeners = new Set()

/** Sets the chat in front (null: none). */
export function setForeground(threadId) {
  const next = threadId || null
  if (next === current) return
  current = next
  for (const fn of [...listeners]) fn(current)
}

/** Whether this chat is the one in front now. */
export const isForeground = (threadId) => !!threadId && threadId === current

export const foreground = () => current

/** Hears every change of the chat in front. */
export function watchForeground(fn) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

/** An isolated copy for unit tests (the page has one). */
export function createForegroundForTest() {
  let now = null
  const fns = new Set()
  return {
    setForeground(id) {
      const next = id || null
      if (next === now) return
      now = next
      for (const fn of [...fns]) fn(now)
    },
    setForegroundSilently: (id) => (now = id || null),
    isForeground: (id) => !!id && id === now,
    watchForeground: (fn) => (fns.add(fn), () => fns.delete(fn)),
  }
}
