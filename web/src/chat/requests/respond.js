// Answering a request (approval, plan, question): one place that sends
// request.respond and remembers each request's outcome, so the card in the
// timeline and the banner above the composer show the same state.
//
// Outcomes (12 R1, T1):
// - ok: "Answering…" until the request leaves pending in the store;
// - forbidden: only an enrolled person device may answer (12 T1), said so;
// - already_answered: someone else did, named when the ack says who;
// - unknown: the answer may not have arrived; answering again reuses the
//   same clientId, so the hub's receipt applies it at most once;
// - anything else: the reason, and the card stays answerable.

/** Words for a failed answer. */
export function respondErrorText(err, kind = 'approval') {
  switch (err?.code) {
    case 'forbidden':
      return kind === 'question' ? 'Answer from your phone or another enrolled device.' : 'Approve from your phone or another enrolled device.'
    case 'already_answered':
      return err.ack?.by ? `Already answered by ${err.ack.by}.` : 'Already answered.'
    case 'unknown':
      return 'Your answer may not have reached Papaya. Answer again: it will not be applied twice.'
    case 'offline':
      return 'Not connected: not answered. Try again once it is connected.'
    default:
      return `Not answered: ${err?.ack?.error || err?.message || err?.code || 'refused'}`
  }
}

/**
 * @param {{socket: {send: Function, forgetCommand?: Function}, newClientId?: () => string}} o
 */
export function createResponder({ socket, newClientId = () => crypto.randomUUID() }) {
  const states = new Map() // requestId -> { phase: 'sending'|'sent'|'error', error, clientId, command }
  const listeners = new Set()
  const notify = () => {
    for (const fn of [...listeners]) fn()
  }
  // A late ack for an answer whose outcome was unknown settles it: an ack is
  // always the outcome of the command itself.
  socket.listen?.((frame) => {
    if (frame?.type !== 'ack') return
    for (const [id, st] of states) {
      if (!st.unknown || st.clientId !== frame.clientId) continue
      if (frame.ok) set(id, { phase: 'sent', error: '', clientId: st.clientId, command: st.command, unknown: false })
      else set(id, { phase: 'error', error: respondErrorText({ code: frame.code, ack: frame }), clientId: st.clientId, command: st.command, unknown: false, code: frame.code })
    }
  })

  const set = (id, next) => {
    if (next) states.set(id, next)
    else states.delete(id)
    notify()
  }

  return {
    /**
     * Sends an answer. body: {decision, feedback?} or {answers}.
     * @returns {Promise<boolean>} whether the hub accepted it
     */
    respond(requestId, body, kind = 'approval') {
      const cur = states.get(requestId)
      if (cur?.phase === 'sending') return Promise.resolve(false)
      // While an earlier answer's outcome is unknown, only that same answer
      // may go, with the same clientId (applied at most once). A different
      // decision, feedback or set of answers would race it: refused here, at
      // the send boundary, whatever the view allows.
      const command = { type: 'request.respond', requestId, ...body }
      const same = cur?.unknown && JSON.stringify(cur.command) === JSON.stringify(command)
      if (cur?.unknown && !same) return Promise.resolve(false)
      const clientId = same ? cur.clientId : newClientId()
      if (same) socket.forgetCommand?.(clientId)
      set(requestId, { phase: 'sending', error: '', clientId, command, unknown: false })
      return socket.send({ ...command, clientId }).then(
        () => {
          set(requestId, { phase: 'sent', error: '', clientId, command, unknown: false })
          return true
        },
        (err) => {
          set(requestId, { phase: 'error', error: respondErrorText(err, kind), clientId, command, unknown: err?.code === 'unknown', code: err?.code })
          return false
        },
      )
    },

    /** Words for an answer whose outcome is not known yet, and which decision it was. */
    pendingAnswer(requestId) {
      const st = states.get(requestId)
      return st?.unknown ? st.command : null
    },

    /** The request's answer state, or null. */
    state: (requestId) => states.get(requestId) ?? null,

    /** Forgets a request once the store says it is no longer pending. */
    settle(requestId) {
      if (states.has(requestId)) set(requestId, null)
    },

    subscribe(fn) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
  }
}
