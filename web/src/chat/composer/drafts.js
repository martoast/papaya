// Composer drafts per thread, kept across reloads (04 4.8). Browser storage
// can be missing or throw (private windows, blocked storage); the drafts then
// live in memory only. Attachments join the draft when uploads exist (S3).

const PREFIX = 'papaya.chat.draft.v1.'

function safeStorage() {
  try {
    const s = globalThis.localStorage
    const probe = `${PREFIX}probe`
    s.setItem(probe, '1')
    s.removeItem(probe)
    return s
  } catch {
    return null
  }
}

/**
 * @param {object} [o]
 * @param {Storage|null} [o.storage]
 * @param {number} [o.saveDelayMs]
 * @param {{setTimeout: Function, clearTimeout: Function}} [o.timers]
 */
export function createDrafts({ storage = safeStorage(), saveDelayMs = 300, timers = globalThis } = {}) {
  const memory = new Map()
  const listeners = new Map()
  const timersById = new Map()

  const read = (threadId) => {
    if (memory.has(threadId)) return memory.get(threadId)
    let text = ''
    try {
      text = storage?.getItem(PREFIX + threadId) ?? ''
    } catch {
      text = ''
    }
    memory.set(threadId, text)
    return text
  }

  const write = (threadId) => {
    timersById.delete(threadId)
    const text = memory.get(threadId) ?? ''
    try {
      if (text) storage?.setItem(PREFIX + threadId, text)
      else storage?.removeItem(PREFIX + threadId)
    } catch {
      // Storage full or blocked: the draft stays in memory.
    }
  }

  const schedule = (threadId, now = false) => {
    timers.clearTimeout(timersById.get(threadId))
    if (now) write(threadId)
    else timersById.set(threadId, timers.setTimeout(() => write(threadId), saveDelayMs))
  }

  const notify = (threadId, reason) => {
    for (const fn of [...(listeners.get(threadId) ?? [])]) fn(read(threadId), reason)
  }

  return {
    get: read,

    /** The composer's text changed (saved after a short pause). */
    set(threadId, text) {
      if (read(threadId) === text) return
      memory.set(threadId, text)
      schedule(threadId)
    },

    /** Cleared by a send: saved at once, so a reload cannot bring it back. */
    clear(threadId) {
      memory.set(threadId, '')
      schedule(threadId, true)
    },

    /**
     * Puts returned text in front of what was typed since (12 Part 5), with
     * the reason it came back ('' for none).
     */
    restore(threadId, text, reason = '') {
      if (!text) return
      const now = read(threadId)
      memory.set(threadId, now.trim() ? `${text}\n\n${now}` : text)
      schedule(threadId, true)
      notify(threadId, reason)
    },

    /** Takes the draft away (Keep planning or Deny use it as feedback); the composer clears. */
    take(threadId) {
      const text = read(threadId)
      if (!text) return ''
      memory.set(threadId, '')
      schedule(threadId, true)
      notify(threadId, '')
      return text.trim()
    },

    /** Calls fn(text, reason) when text is changed from outside the composer. */
    subscribe(threadId, fn) {
      if (!listeners.has(threadId)) listeners.set(threadId, new Set())
      listeners.get(threadId).add(fn)
      return () => listeners.get(threadId)?.delete(fn)
    },

    /** Writes pending saves now (page hide). */
    flush() {
      for (const id of [...timersById.keys()]) schedule(id, true)
    },
  }
}
