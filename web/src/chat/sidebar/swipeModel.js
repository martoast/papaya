// The phone row's trailing swipe, as T3's (18-mobile 18.2,
// m/features/home/thread-swipe-actions.tsx): each action a 58 px slot; the
// actions reveal past 42% of their width; a full swipe past
// max(actions + 44, 58% of the row) arms the primary, which commits on release.
// Pure, tested in Node.

export const ACTION_W = 58
export const REVEAL = 0.42
export const FULL = 0.58

/** The commit distance for a row this wide with this many actions. */
export const fullAt = (rowWidth, actions = 1) => Math.max(actions * ACTION_W + 44, FULL * rowWidth)

/**
 * Where a drag of dx (negative = left) leaves the row.
 * @returns {{offset: number, armed: boolean}}  offset ≤ 0; armed when a release commits
 */
export function dragState(dx, rowWidth, actions = 1) {
  const offset = Math.min(0, Math.max(dx, -rowWidth))
  return { offset, armed: -offset >= fullAt(rowWidth, actions) }
}

/**
 * Where the row rests on release: 'commit', 'open' (actions shown) or 'closed'.
 */
export function release(dx, rowWidth, actions = 1, wasOpen = false) {
  const d = -Math.min(0, dx)
  if (d >= fullAt(rowWidth, actions)) return 'commit'
  const width = actions * ACTION_W
  if (wasOpen) return d >= width * (1 - REVEAL) ? 'open' : 'closed'
  return d >= width * REVEAL ? 'open' : 'closed'
}
