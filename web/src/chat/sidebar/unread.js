// Unread results (14.5): a thread with a result the person has not seen. A
// result is seen only while the window is visible and focused on that
// thread. Kept per browser in localStorage (it can be missing or throw; then
// in memory only). The first shell ever seen marks everything read, so a new
// browser does not light up every row.

const KEY = 'papaya.chat.seen.v1'
const ATTENTION_KEY = 'papaya.chat.attentionSeen.v1'

function load(storage) {
  try {
    const raw = storage?.getItem(KEY)
    return raw ? JSON.parse(raw) : null
  } catch {
    return null
  }
}

/** @param {{storage?: Storage|null}} [o] */
export function createUnread({ storage = (() => { try { return globalThis.localStorage } catch { return null } })() } = {}) {
  let seen = load(storage)
  let attention = {}
  try {
    attention = JSON.parse(storage?.getItem(ATTENTION_KEY) ?? '{}') || {}
  } catch {
    attention = {}
  }
  const listeners = new Set()
  const save = () => {
    try {
      storage?.setItem(KEY, JSON.stringify(seen))
    } catch {
      // Full or blocked: memory only.
    }
  }
  const notify = () => {
    for (const fn of [...listeners]) fn()
  }
  return {
    /** Called with each shell: the first one ever marks everything as read. */
    adopt(threads) {
      if (seen) return
      seen = {}
      for (const t of threads ?? []) seen[t.id] = t.lastSeq ?? 0
      save()
    },
    /** A finished result newer than what was seen. */
    isUnread(t) {
      if (!seen) return false
      // An idle agent the hub closed ('stopped') still has its result.
      if (t.status !== 'idle' && t.status !== 'stopped') return false
      return (t.lastSeq ?? 0) > (seen[t.id] ?? 0)
    },
    /** Anything newer than what was seen, whatever the status (a failure is news until opened). */
    hasNew(t) {
      if (!seen) return false
      return (t.lastSeq ?? 0) > (seen[t.id] ?? 0)
    },
        /** Whether the person has opened the chat since this attention was raised. */
    attentionSeen(t) {
      const a = t.attention
      if (!a) return true
      return attention[t.id] === `${a.kind}:${a.text}`
    },
    /** The chat was opened: its current attention, if any, is seen. */
    seeAttention(t) {
      const a = t?.attention
      if (!a || attention[t.id] === `${a.kind}:${a.text}`) return
      attention[t.id] = `${a.kind}:${a.text}`
      try {
        storage?.setItem(ATTENTION_KEY, JSON.stringify(attention))
      } catch {
        // memory only
      }
      notify()
    },
        /** "Mark unread": its latest result counts as not seen again. */
    markUnread(t) {
      if (!seen) return
      seen[t.id] = Math.max(0, (t.lastSeq ?? 1) - 1)
      save()
      notify()
    },
        /** The person saw the thread up to this sequence. */
    markSeen(threadId, seq) {
      // Before the first shell is adopted there is nothing to compare with;
      // creating the map here would make adopt() skip and leave every other
      // thread looking unread.
      if (!Number.isFinite(seq) || !seen) return
      if ((seen[threadId] ?? -1) >= seq) return
      seen[threadId] = seq
      save()
      notify()
    },
    subscribe(fn) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
  }
}
