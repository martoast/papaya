// "Confirm it is you" (hello approval: "confirm"): this device is enrolled
// and eligible but has no valid person session. The page mints one with
// POST /api/chat/session (same origin, no body), then reconnects the chat
// socket, because a session minted after a socket opened does not reach it;
// the new connection's hello says whether approving is now possible.
// A refused mint leaves the action disabled with the reason.

/**
 * @param {{connection: {refresh: () => void}, socket: {watchCapabilities: Function, capabilities?: () => object}, fetchImpl?: typeof fetch}} o
 */
export function createSessionConfirm({ connection, socket, fetchImpl = (...a) => globalThis.fetch(...a) }) {
  let state = { phase: 'idle', reason: '' } // idle | confirming | reconnecting | refused
  const listeners = new Set()
  const set = (next) => {
    state = next
    for (const fn of [...listeners]) fn(state)
  }
  // The new connection's hello ends the wait, whatever it says.
  socket.watchCapabilities?.((caps) => {
    if (state.phase === 'reconnecting' && caps?.approval) set({ phase: 'idle', reason: '' })
  })
  return {
    get state() {
      return state
    },
    async confirm() {
      if (state.phase === 'confirming' || state.phase === 'reconnecting' || state.phase === 'refused') return false
      set({ phase: 'confirming', reason: '' })
      let res
      try {
        res = await fetchImpl('/api/chat/session', { method: 'POST', credentials: 'same-origin' })
      } catch {
        set({ phase: 'refused', reason: 'Papaya could not be reached.' })
        return false
      }
      if (!res.ok) {
        let reason = ''
        try {
          reason = (await res.json())?.error ?? ''
        } catch {
          reason = ''
        }
        set({ phase: 'refused', reason: reason || `Refused (${res.status}).` })
        return false
      }
      set({ phase: 'reconnecting', reason: '' })
      connection.refresh()
      return true
    },
    subscribe(fn) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
  }
}
