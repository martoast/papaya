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

