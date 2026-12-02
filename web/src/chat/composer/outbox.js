// Messages the person sent that the hub has not confirmed yet (12 R1 and the
// send rules of 12 Part 5):
//
// - A valid Send adds an entry at once (the view shows it as "Sending" in the
//   same paint that clears the composer).
// - ok: the entry stays until the committed user_message (the ack's itemId)
//   is in the store, so the row never blinks out and back.
// - A confirmed refusal (offline, or an ack with ok:false): the entry goes and
//   the text goes back to the composer, in front of anything typed since.
// - Unknown (no ack in time, or the socket closed first): the entry stays,
//   marked, and offers "Send again". The retry carries the same clientId, so
//   the hub's receipt answers it with the first result: it can never be sent
//   twice.
//
// Framework-free; the composer and the timeline read it.

/**
 * @typedef {object} Pending
 * @property {string} clientId
 * @property {string} threadId
 * @property {string} text
 * @property {'sending'|'sent'|'unknown'} status
 * @property {string|null} itemId  from the ack
 * @property {number} at
 */

const words = {
  offline: 'Not connected: message not sent. Try again once it is connected.',
  unknown: 'The message may have been sent. Send again only checks: it cannot be sent twice.',
}

/** The text that explains a failed send. */
export function sendErrorText(err) {
  if (err?.code === 'offline') return words.offline
  if (err?.code === 'unknown') return words.unknown
  const detail = err?.ack?.error || err?.message || err?.code || 'refused'
  return `Not sent: ${detail}`
}

/**
 * @param {object} o
 * @param {{send: Function, forgetCommand: Function}} o.socket
 * @param {{selectEntry: Function, subscribe: Function}} o.store
 * @param {(threadId: string, text: string, error: string) => void} o.onRefused  puts the text back
 * @param {() => string} [o.newClientId]
 * @param {() => number} [o.now]
 */
export function createOutbox({ socket, store, onRefused, newClientId = () => crypto.randomUUID(), now = () => Date.now() }) {
  const byThread = new Map() // threadId -> Pending[]
  const listeners = new Map()
  const watching = new Map() // threadId -> unsubscribe from the store

  const list = (threadId) => byThread.get(threadId) ?? []
  const notify = (threadId) => {
    for (const fn of [...(listeners.get(threadId) ?? [])]) fn()
  }
  const replace = (threadId, next) => {
    if (next.length) byThread.set(threadId, next)
    else byThread.delete(threadId)
    if (!next.some((e) => e.status === 'sent')) {
      watching.get(threadId)?.()
      watching.delete(threadId)
    }
    notify(threadId)
  }
  const update = (threadId, clientId, patch) => {
    const cur = list(threadId)
    if (!cur.some((e) => e.clientId === clientId)) return
    replace(
      threadId,
      cur.map((e) => (e.clientId === clientId ? { ...e, ...patch } : e)),
    )
  }
  const remove = (threadId, clientId) => replace(threadId, list(threadId).filter((e) => e.clientId !== clientId))

  // A sent entry goes once its committed item is in the store. Without an
  // item id in the ack, a committed message of the person's with the same
  // text that was not there when it was sent stands in for it.
  const arrived = (threadId, e) => {
    if (e.itemId) return Boolean(store.selectEntry(threadId, e.itemId))
    return store
      .selectTimeline(threadId)
      .some((x) => x.type === 'user_message' && !x.overlay && x.payload?.text === e.text && !e.before.has(x.id))
  }
  const prune = (threadId) => {
    const cur = list(threadId)
    const next = cur.filter((e) => !(e.status === 'sent' && arrived(threadId, e)))
    if (next.length !== cur.length) replace(threadId, next)
  }
  const watch = (threadId) => {
    if (!watching.has(threadId)) watching.set(threadId, store.subscribe(threadId, () => prune(threadId)))
  }

  const dispatch = (entry) => {
    const { threadId, clientId } = entry
    socket.send({ type: 'message.send', clientId, threadId, text: entry.text, mode: 'auto' }).then(
      (ack) => {
        update(threadId, clientId, { status: 'sent', itemId: ack?.itemId ?? null })
        watch(threadId)
        prune(threadId)
      },
      (err) => {
        if (err?.code === 'unknown') {
          update(threadId, clientId, { status: 'unknown' })
          return
        }
        remove(threadId, clientId)
        socket.forgetCommand?.(clientId)
        onRefused(threadId, entry.text, sendErrorText(err))
      },
    )
  }

  return {
    /** Sends a message; returns its entry. */
    send(threadId, text) {
      const before = new Set(store.selectTimeline(threadId).filter((x) => x.type === 'user_message').map((x) => x.id))
      const entry = { clientId: newClientId(), threadId, text, status: 'sending', itemId: null, at: now(), before }
      replace(threadId, [...list(threadId), entry])
      dispatch(entry)
      return entry
    },

    /** Asks again with the same clientId: the receipt answers if it was applied. */
    retry(threadId, clientId) {
      const entry = list(threadId).find((e) => e.clientId === clientId && e.status === 'unknown')
      if (!entry) return
      socket.forgetCommand?.(clientId)
      update(threadId, clientId, { status: 'sending' })
      dispatch(entry)
    },

    /** Drops an unknown entry; its text goes back to the composer. */
    dismiss(threadId, clientId) {
      const entry = list(threadId).find((e) => e.clientId === clientId && e.status === 'unknown')
      if (!entry) return
      socket.forgetCommand?.(clientId)
      remove(threadId, clientId)
      onRefused(threadId, entry.text, '')
    },

    /** The thread's entries; the same array until one changes. */
    list,

    subscribe(threadId, fn) {
      if (!listeners.has(threadId)) listeners.set(threadId, new Set())
      listeners.get(threadId).add(fn)
      return () => listeners.get(threadId)?.delete(fn)
    },
  }
}
