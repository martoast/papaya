// Messages the person sent that the hub has not confirmed (12 R1, the send
// rules of 12 Part 5, and the review of df28b53):
//
// - A valid Send adds an entry at once: the view shows it as "Sending" in the
//   same paint that clears the composer.
// - ok: the entry stays until the committed user_message (the ack's itemId) is
//   in the store, so the row never blinks out and back.
// - A confirmed refusal (offline, or an ack with ok:false): the entry goes and
//   the text returns to the composer, in front of anything typed since.
// - Unknown (no ack in time, or the socket closed first): the attempt stays on
//   screen as "May not have been sent". It is never sent again from here. It
//   is reconciled instead: by a late ack, or by asking the hub
//   (command.status) when the socket reports that capability. The stored ack
//   settles it either way; "no receipt" leaves it uncertain for good, said so.
//   The one action offered is "Keep as draft copy": a copy of the text goes to
//   the composer and the unresolved attempt stays visible.
// - Unsettled attempts (sending, unknown, uncertain) survive a reload, with
//   their client ids, so a reload never silently forgets one.
// - A thread closed as forbidden or not found drops its attempts; late
//   answers for them are ignored.

/**
 * @typedef {object} Pending
 * @property {string} clientId
 * @property {string} threadId
 * @property {string} text
 * @property {'sending'|'sent'|'unknown'|'checking'|'uncertain'} status
 * @property {string|null} itemId  from the ack
 * @property {number} at
 * @property {boolean} [copied]  a copy was put in the composer
 */

const words = {
  offline: 'Not connected: message not sent. Try again once it is connected.',
}

/** The text that explains a refused send. */
export function sendErrorText(err) {
  if (err?.code === 'offline') return words.offline
  const detail = err?.ack?.error || err?.message || err?.code || 'refused'
  return `Not sent: ${detail}`
}

const STORE_KEY = 'papaya.chat.outbox.v1'

// A refused message's attachments go back with its text. The ones the hub no
// longer takes (not_found: gone or another's; conflict: claimed by another
// message) are marked to upload again: the ids the refusal names, else all.
function giveBack(entry, ack) {
  const attachments = entry.attachments ?? []
  if (!attachments.length) return undefined
  const ids = attachments.map((r) => r.id)
  let stale = []
  if (ack?.code === 'not_found' || ack?.code === 'conflict') {
    const named = [ack.attachments, ack.attachment ? [ack.attachment] : null].find(Array.isArray)?.filter((id) => ids.includes(id))
    stale = named?.length ? named : ids
  }
  return { attachments, stale }
}
const UNSETTLED = new Set(['sending', 'unknown', 'checking', 'uncertain'])

function safeStorage() {
  try {
    return globalThis.localStorage ?? null
  } catch {
    return null
  }
}

/**
 * @param {object} o
 * @param {{send: Function, forgetCommand?: Function, listen: Function, watchState: Function, state: string, can?: Function, status?: Function}} o.socket
 * @param {{selectEntry: Function, selectTimeline: Function, subscribe: Function, selectThreadState: Function}} o.store
 * @param {(threadId: string, text: string, reason: string, back?: {attachments: object[], stale: string[]}) => void} o.onRefused
 *   puts the text back, with the message's attachments (stale: the ids the hub no longer takes)
 * @param {(threadId: string, entry: object) => void} [o.onAccepted]  the hub took the message (its attachments are claimed)
 * @param {Storage|null} [o.storage]
 * @param {() => string} [o.newClientId]
 * @param {() => number} [o.now]
 */
export function createOutbox({ socket, store, onRefused, onAccepted = () => {}, storage = safeStorage(), newClientId = () => crypto.randomUUID(), now = () => Date.now() }) {
  // The text goes back; the attachments with it when the message had some.
  const refuse = (threadId, text, reason, back) => (back ? onRefused(threadId, text, reason, back) : onRefused(threadId, text, reason))
  const byThread = new Map() // threadId -> Pending[]
  const listeners = new Map()
  const watching = new Map() // threadId -> unsubscribe from the store

  const all = () => [...byThread.values()].flat()
  const save = () => {
    try {
      const keep = all()
        .filter((e) => UNSETTLED.has(e.status))
        .map(({ clientId, threadId, text, at, status, answered, attachments }) => ({ clientId, threadId, text, at, uncertain: status === 'uncertain', answered: answered === true, ...(attachments?.length ? { attachments } : {}) }))
      if (keep.length) storage?.setItem(STORE_KEY, JSON.stringify(keep))
      else storage?.removeItem(STORE_KEY)
    } catch {
      // Storage full or blocked: memory only.
    }
  }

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
    save()
    notify(threadId)
  }
  const find = (clientId) => all().find((e) => e.clientId === clientId) ?? null
  const update = (threadId, clientId, patch) => {
    const cur = list(threadId)
    if (!cur.some((e) => e.clientId === clientId)) return
    replace(
      threadId,
      cur.map((e) => (e.clientId === clientId ? { ...e, ...patch } : e)),
    )
  }
  const remove = (threadId, clientId) => replace(threadId, list(threadId).filter((e) => e.clientId !== clientId))
  // How each attempt ended, kept after its entry goes (a sent entry is pruned
  // as soon as its item is in the store, which can be in the same moment):
  // 'sent' (the hub took it), 'refused' (not applied, its words given back),
  // 'withdrawn' (the person took it back or sent it again as a new one),
  // 'dropped' (its thread closed). Recorded before anyone is told.
  const outcomes = new Map()
  const ended = (clientId, how) => {
    outcomes.set(clientId, how)
    while (outcomes.size > 200) outcomes.delete(outcomes.keys().next().value)
  }

  // A sent entry goes once its committed item is in the store. Without an item
  // id in the ack, a committed message of the person's with the same text that
  // was not there when it was sent stands in for it.
  const arrived = (threadId, e) => {
    if (e.itemId) return Boolean(store.selectEntry(threadId, e.itemId))
    return store
      .selectTimeline(threadId)
      .some((x) => x.type === 'user_message' && !x.overlay && x.payload?.text === e.text && !(e.before ?? new Set()).has(x.id))
  }
  const prune = (threadId) => {
    const cur = list(threadId)
    const next = cur.filter((e) => !(e.status === 'sent' && arrived(threadId, e)))
    if (next.length !== cur.length) replace(threadId, next)
  }
  const watch = (threadId) => {
    if (!watching.has(threadId)) watching.set(threadId, store.subscribe(threadId, () => prune(threadId)))
  }

  // What an ack (on time, late, or from command.status) means for an attempt.
  const settleWith = (entry, ack) => {
    if (!find(entry.clientId)) return // dropped meanwhile (thread closed)
    const { threadId, clientId } = entry
    if (ack.ok) {
      ended(clientId, 'sent')
      onAccepted(threadId, entry)
      update(threadId, clientId, { status: 'sent', itemId: ack.itemId ?? null })
      watch(threadId)
      prune(threadId)
      return
    }
    // A refusal of the command itself (on time, late, or stored and found):
    // it was not applied. The words go back.
    ended(clientId, 'refused')
    remove(threadId, clientId)
    socket.forgetCommand?.(clientId)
    refuse(threadId, entry.text, sendErrorText({ code: ack.code, ack }), giveBack(entry, ack))
  }

  // After a failed lookup: unknown again, asked again after a pause (and on
  // every reconnect meanwhile).
  const RETRY_MS = 5000
  const retryLater = (entry) => {
    update(entry.threadId, entry.clientId, { status: 'unknown' })
    setTimeout(() => {
      if (find(entry.clientId)?.status === 'unknown') reconcile(entry)
    }, RETRY_MS)
  }

  // Ask the hub, when it can answer and the socket is open.
  const reconcile = (entry) => {
    if (!socket.can?.('commandStatus') || socket.state !== 'open') return
    const cur = find(entry.clientId)
    if (!cur || (cur.status !== 'unknown' && cur.status !== 'checking')) return
    update(entry.threadId, entry.clientId, { status: 'checking' })
    // A real ack that arrived meanwhile has settled the attempt: a lookup's
    // answer then changes nothing (the real ack always wins, either order).
    const stillAsking = () => find(entry.clientId)?.status === 'checking'
    socket.status(entry.clientId).then(
      (answer) => {
        if (!stillAsking()) return
        if (answer.state === 'found' && answer.ack) settleWith(cur, answer.ack)
        else if (answer.state === 'none') update(entry.threadId, entry.clientId, { status: 'uncertain', answered: true })
        else retryLater(entry) // "error": nothing is known; ask again later
      },
      () => {
        // No answer this time: still unknown; asked again later.
        if (stillAsking()) retryLater(entry)
      },
    )
  }

  // Late acks: the socket hands every ack to its listeners.
  socket.listen((frame) => {
    if (frame?.type !== 'ack') return
    const e = find(frame.clientId)
    if (e && (e.status === 'unknown' || e.status === 'checking' || e.status === 'uncertain')) settleWith(e, frame)
  })
  // Ask about attempts still unknown whenever the hub can answer: on every
  // hello that grants commandStatus (the first frame of each connection).
  socket.watchCapabilities?.(() => {
    for (const e of all()) if (e.status === 'unknown') reconcile(e)
  })
  socket.watchState((state) => {
    if (state !== 'open') return
    for (const e of all()) if (e.status === 'unknown') reconcile(e)
  })

  const dispatch = (entry) => {
    const { threadId, clientId } = entry
    const ids = (entry.attachments ?? []).map((r) => r.id).filter(Boolean)
    socket.send({ type: 'message.send', clientId, threadId, text: entry.text, mode: 'auto', ...(ids.length ? { attachments: ids } : {}) }).then(
      (ack) => settleWith(entry, ack),
      (err) => {
        if (!find(clientId)) return
        if (err?.code === 'unknown') {
          update(threadId, clientId, { status: 'unknown' })
          reconcile(entry)
          return
        }
        ended(clientId, 'refused')
        remove(threadId, clientId)
        socket.forgetCommand?.(clientId)
        refuse(threadId, entry.text, sendErrorText(err), giveBack(entry, { ...err?.ack, code: err?.ack?.code ?? err?.code }))
      },
    )
  }

  // Attempts left unsettled by a reload come back as unknown.
  try {
    const saved = JSON.parse(storage?.getItem(STORE_KEY) ?? '[]')
    for (const e of Array.isArray(saved) ? saved : []) {
      if (!e || typeof e.clientId !== 'string' || typeof e.threadId !== 'string') continue
      const attachments = Array.isArray(e.attachments) ? e.attachments.filter((r) => r && typeof r.id === 'string') : []
      const entry = { clientId: e.clientId, threadId: e.threadId, text: String(e.text ?? ''), attachments, at: e.at ?? 0, status: e.uncertain ? 'uncertain' : 'unknown', answered: e.answered === true, itemId: null }
      byThread.set(e.threadId, [...list(e.threadId), entry])
    }
  } catch {
    // Unreadable: nothing to restore.
  }
  if (socket.state === 'open') for (const e of all()) if (e.status === 'unknown') reconcile(e)

  return {
    /** Sends a message; returns its entry (null for a closed thread). */
    send(threadId, text, attachments = []) {
      if (store.selectThreadState(threadId)?.closed) return null
      const before = new Set(store.selectTimeline(threadId).filter((x) => x.type === 'user_message').map((x) => x.id))
      const entry = { clientId: newClientId(), threadId, text, attachments, status: 'sending', itemId: null, at: now(), before }
      replace(threadId, [...list(threadId), entry])
      dispatch(entry)
      return entry
    },

    /**
     * Puts a copy of an unresolved attempt's text in the composer. The attempt
     * stays: it may still have been delivered.
     */
    keepCopy(threadId, clientId) {
      const entry = list(threadId).find((e) => e.clientId === clientId && (e.status === 'unknown' || e.status === 'uncertain' || e.status === 'checking'))
      if (!entry) return
      // A copy: the images too, marked to upload again (the attempt may have claimed them).
      refuse(threadId, entry.text, '', giveBack(entry, { code: 'conflict' }))
      update(threadId, clientId, { copied: true })
    },

    /**
     * Only after the hub answered command.status with "no receipt": the person
     * sends the text again as a new message (it may have arrived already;
     * the row said so), or takes it back to edit.
     */
    sendAgain(threadId, clientId) {
      const entry = list(threadId).find((e) => e.clientId === clientId && e.status === 'uncertain' && e.answered)
      if (!entry || !socket.can?.('commandStatus')) return null
      socket.forgetCommand?.(clientId)
      ended(clientId, 'withdrawn')
      remove(threadId, clientId)
      return this.send(threadId, entry.text, entry.attachments ?? [])
    },

    edit(threadId, clientId) {
      const entry = list(threadId).find((e) => e.clientId === clientId && e.status === 'uncertain' && e.answered)
      if (!entry || !socket.can?.('commandStatus')) return
      socket.forgetCommand?.(clientId)
      ended(clientId, 'withdrawn')
      remove(threadId, clientId)
      refuse(threadId, entry.text, '', giveBack(entry, null))
    },

    /** The thread was closed (forbidden, not found): its attempts go, for good. */
    dropThread(threadId) {
      if (!byThread.has(threadId)) return
      for (const e of list(threadId)) {
        socket.forgetCommand?.(e.clientId)
        if (e.status !== 'sent') ended(e.clientId, 'dropped')
      }
      replace(threadId, [])
    },

    /** The thread's entries; the same array until one changes. */
    list,

    /** How the attempt clientId ended ('sent', 'refused', 'withdrawn', 'dropped'), or '' while it has not. */
    outcome: (clientId) => outcomes.get(clientId) ?? '',

    subscribe(threadId, fn) {
      if (!listeners.has(threadId)) listeners.set(threadId, new Set())
      listeners.get(threadId).add(fn)
      return () => listeners.get(threadId)?.delete(fn)
    },
  }
}
