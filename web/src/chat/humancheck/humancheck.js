// The human-check card's arithmetic (HumanCheck.jsx). Pure, tested in Node.

/** Seconds left, as "1:05". */
export function left(until, now = Date.now()) {
  const s = Math.max(0, Math.round((until - now) / 1000))
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

/** A pointer event's place on the picture, as fractions of its size. */
export function fraction(e, rect) {
  const x = (e.clientX - rect.left) / rect.width
  const y = (e.clientY - rect.top) / rect.height
  return { x: Math.min(1, Math.max(0, x)), y: Math.min(1, Math.max(0, y)) }
}


// Legacy remote launchers identify a chat by its normalized lease name.
// Never guess a destination from the site, machine or currently open chat.
export function sourceFor(check, threadId, threads) {
  const slug = (name) => (name || '').replace(/[^A-Za-z0-9:_.@-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 60)
  let from
  if (check.threadId) from = threads.find((t) => t.id === check.threadId)
  else if (slug(check.threadName)) {
    const matches = threads.filter((t) => slug(t.name) === slug(check.threadName))
    if (matches.length === 1) from = matches[0]
  }
  if (!from) return null
  if (from.id === threadId) return from
  const here = threads.find((t) => t.id === threadId)
  return here?.projectLead && from.projectId && here.projectId === from.projectId ? from : null
}
