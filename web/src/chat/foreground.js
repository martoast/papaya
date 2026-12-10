// Which chat is in front, for the page (Sol, review of 54fc9b6, blocking 3):
// the one chat a person can see and act in right now, or none (a phone on
// its home, a terminal in front). Only that chat may answer a request; a
// chat that leaves the front loses any answer still on its way.

let current = null // threadId in front, or null
// Home in front (home/HomeView.jsx, Alex 2026-12-10): the chats whose
// request card Home shows right now; null while Home is not in front. A
// request card on Home is one the person can see and act on, as in its chat.
let home = null
const listeners = new Set()
const tell = () => {
  for (const fn of [...listeners]) fn(current)
}

/** Sets the chat in front (null: none). */
export function setForeground(threadId) {
  const next = threadId || null
  if (next === current) return
  current = next
  tell()
}

/**
 * Sets what Home shows while it is in front: the chats whose request cards
 * it shows (null: Home is not in front, or hidden).
 */
export function setHomeFront(threadIds) {
  const next = threadIds ? new Set(threadIds) : null
  const same = next === home || (next && home && next.size === home.size && [...next].every((id) => home.has(id)))
  if (same) return
  home = next
  tell()
}

/** Whether this chat may answer now: the one in front, or one whose card Home shows. */
export const isForeground = (threadId) => !!threadId && (threadId === current || !!home?.has(threadId))

export const foreground = () => current

/** Hears every change of the chat in front. */
export function watchForeground(fn) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

/** An isolated copy for unit tests (the page has one). */
export function createForegroundForTest() {
  let now = null
  let home = null
  const fns = new Set()
  return {
    setForeground(id) {
      const next = id || null
      if (next === now) return
      now = next
      for (const fn of [...fns]) fn(now)
    },
    setHomeFront(ids) {
      home = ids ? new Set(ids) : null
      for (const fn of [...fns]) fn(now)
    },
    setForegroundSilently: (id) => (now = id || null),
    isForeground: (id) => !!id && (id === now || !!home?.has(id)),
    watchForeground: (fn) => (fns.add(fn), () => fns.delete(fn)),
  }
}
