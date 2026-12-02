// Which streamed blocks have already faded in, so a block never fades twice
// when its row is re-created (14.2, checklist 4). Bounded: past the cap the
// oldest keys go first (a Set iterates in insertion order), so a block of a
// retained, recently seen message is never forgotten wholesale.

export const FADE_MEMORY_CAP = 20000

/** @param {number} [cap] */
export function createFadeMemory(cap = FADE_MEMORY_CAP) {
  const seen = new Set()
  return {
    /** True once for a key: the first time it is seen. */
    firstTime(key) {
      if (seen.has(key)) {
        // Touched again: move to the newest end.
        seen.delete(key)
        seen.add(key)
        return false
      }
      seen.add(key)
      if (seen.size > cap) {
        const drop = seen.size - cap
        let n = 0
        for (const k of seen) {
          if (n++ >= drop) break
          seen.delete(k)
        }
      }
      return true
    },
    has: (key) => seen.has(key),
    get size() {
      return seen.size
    },
  }
}
