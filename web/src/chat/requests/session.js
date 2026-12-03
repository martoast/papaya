import { needsHttps, HTTPS_WORDS, refusalWords } from '../devices/api.js'

// "Confirm it is you" (hello approval: "confirm"): this device is enrolled
// and eligible but has no valid person session. The page mints one with
// POST /api/chat/session (same origin, no body), then reconnects the chat
// socket, because a session minted after a socket opened does not reach it;
// the new connection's hello says whether approving is now possible.
// A refused mint (the hub said no: 4xx) leaves the action disabled with the
// reason. A failure that may pass (no answer, a server error, too many
// requests) offers "Try again"; approving stays off meanwhile.

/**
 * @param {{connection: {refresh: () => void}, socket: {watchCapabilities: Function, capabilities?: () => object}, fetchImpl?: typeof fetch}} o
 */
export function createSessionConfirm({ connection, socket, fetchImpl = (...a) => globalThis.fetch(...a), win = globalThis }) {
  let state = { phase: 'idle', reason: '' } // idle | confirming | reconnecting | failed | refused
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
      // A page that cannot keep the Secure session cookie never asks for one.
      if (needsHttps(win)) {
        set({ phase: 'refused', reason: HTTPS_WORDS })
        return false
      }
      set({ phase: 'confirming', reason: '' })
      let res
      try {
        res = await fetchImpl('/api/chat/session', { method: 'POST', credentials: 'same-origin' })
      } catch {
        set({ phase: 'failed', reason: 'Papaya could not be reached. Try again.' })
        return false
      }
      if (!res.ok) {
        let reason = ''
        let code = ''
        try {
          const body = await res.json()
          reason = body?.error ?? ''
          code = typeof body?.code === 'string' ? body.code : ''
        } catch {
          reason = ''
        }
        // The page's words for a known refusal code; the hub's words otherwise.
        if (code) reason = refusalWords(code, reason)
        // A server error or "too many requests" may pass; anything else is the
        // hub's answer. The session cap does not pass by waiting.
        const temporary = code !== 'too_many_sessions' && (res.status >= 500 || res.status === 429 || res.status === 408)
        set(
          temporary
            ? { phase: 'failed', reason: `${reason || `Papaya could not do it now (${res.status}).`} Try again.` }
            : { phase: 'refused', reason: reason || `Refused (${res.status}).` },
        )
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
