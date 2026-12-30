// Keeping the chat socket connected (package U7). The page has one policy for
// both kinds of socket: the terminal's (terminal.js) and this one follow the
// same backoff (500 ms doubling to 10 s, reset by a wake), probe the server
// with the shared reachability check (connectivity.js) before reopening, and
// are woken by the same page events in main.js (each tab's wake() and
// reconnectNow()). This module is the chat socket's half of that owner.
//
// - A close the page did not ask for schedules a reopen with backoff.
// - Before every reopen the hub is probed (/healthz). While it does not
//   answer, nothing is reopened; the moment reachability returns, it is.
// - wake(): a closed socket reconnects at once; an open one is pinged and
//   replaced if it does not answer in time (a socket can look open and be
//   dead after a laptop sleeps).
// - Resume: the socket resubscribes with each thread's committed cursor
//   (socket.js); the store drops streaming overlays on every non-open state
//   (store.disconnected) and marks threads unsynced until the hub says synced.

import { systemClock } from './helpers/clock.js'

export const BACKOFF_START_MS = 500
export const BACKOFF_MAX_MS = 10_000
export const PING_TIMEOUT_MS = 3000
export const FAST_PING_MS = 1000
const HANDSHAKE_MS = 10_000

/** The wait before reconnect attempt n (0-based). */
export const backoff = (n) => Math.min(BACKOFF_START_MS * 2 ** n, BACKOFF_MAX_MS)

/**
 * @param {object} o
 * @param {{state: string, reopen: Function, close: Function, watchState: Function, listen: Function, send: Function}} o.socket
 * @param {{check: () => Promise<boolean>, subscribe: (fn: (ok: boolean) => void) => () => void}} o.reachability
 * @param {import('./helpers/clock.js').Clock} [o.clock]
 */
export function createConnection({ socket, reachability, clock = systemClock }) {
  let attempt = 0
  let timer = null
  let pingTimer = null
  let handshake = null
  let closing = false // a close the page asked for: no reconnect
  let waitingForRoute = null // unsubscribe from reachability while it is down
  let disposed = false
  const listeners = new Set()
  let phase = socket.state === 'open' ? 'open' : 'connecting' // open | connecting | reconnecting | unreachable

  const setPhase = (p) => {
    if (p === phase) return
    phase = p
    for (const fn of [...listeners]) fn(p)
  }
  const cancel = () => {
    if (timer !== null) clock.clearTimeout(timer)
    timer = null
  }

  // Probe, then reopen; if the hub is not reachable, wait for it to be.
  const attemptNow = async () => {
    timer = null
    if (disposed || socket.state !== 'closed') return
    const ok = await reachability.check()
    if (disposed || socket.state !== 'closed') return
    if (!ok) {
      setPhase('unreachable')
      if (!waitingForRoute) {
        let first = true
        waitingForRoute = reachability.subscribe((up) => {
          if (first) {
            first = false // subscribe calls at once with the current value
            if (!up) return
          }
          if (!up) return
          waitingForRoute?.()
          waitingForRoute = null
          attempt = 0
          attemptNow()
        })
      }
      return
    }
    setPhase('reconnecting')
    attempt += 1
    socket.reopen()
  }

  const schedule = () => {
    if (timer !== null || waitingForRoute || disposed) return
    setPhase('reconnecting')
    timer = clock.setTimeout(attemptNow, backoff(attempt))
  }

  // A suspended browser can also strand a half-open handshake. Give it
  // one deadline, without restarting it on every focus or resync event.
  const watchHandshake = () => {
    clock.clearTimeout(handshake)
    handshake = socket.state === 'connecting'
      ? clock.setTimeout(() => { if (!disposed && socket.state === 'connecting') socket.close() }, HANDSHAKE_MS)
      : null
  }
  watchHandshake()
  const offState = socket.watchState((state) => {
    watchHandshake()
    if (state === 'open') {
      attempt = 0
      cancel()
      setPhase('open')
      return
    }
    if (state === 'closed') {
      clock.clearTimeout(pingTimer)
      pingTimer = null
      if (closing) {
        closing = false
        return
      }
      schedule()
    }
  })

  const offFrames = socket.listen((frame) => {
    if (frame?.type === 'pong' && pingTimer !== null) {
      clock.clearTimeout(pingTimer)
      pingTimer = null
    }
  })

  return {
    get phase() {
      return phase
    },

    /** The page came back (visible, online, focus): check at once. */
    wake() {
      if (disposed) return
      if (socket.state !== 'open') {
        this.reconnectNow()
        return
      }
      if (pingTimer !== null) return
      socket.send({ type: 'ping' }).catch(() => {})
      const replace = () => {
        pingTimer = null
        // Looked open, did not answer: replace it now (no backoff).
        closing = true
        socket.close()
        attempt = 0
        attemptNow()
      }
      const started = clock.now()
      const pending = pingTimer = clock.setTimeout(replace, PING_TIMEOUT_MS)
      // Share resync's route probe. If HTTP is already back but the old
      // socket stays silent, don't wait out the slow-network allowance.
      reachability.check().then((up) => {
        if (!up || disposed || pingTimer !== pending) return
        const elapsed = clock.now() - started
        if (elapsed > FAST_PING_MS / 3) return
        clock.clearTimeout(pending)
        pingTimer = clock.setTimeout(replace, FAST_PING_MS - elapsed)
      })
    },

    /**
     * Close and reopen now. A person session minted after the socket opened
     * (after "confirm it is you") does not reach that socket: call this when
     * it succeeds, and the new connection's hello carries approveHere.
     */
    refresh() {
      if (disposed) return
      cancel()
      if (socket.state !== 'closed') {
        closing = true
        socket.close()
      }
      attempt = 0
      attemptNow()
    },

    /** Drop the backoff and try now (after a probe). */
    reconnectNow() {
      if (disposed || socket.state !== 'closed') return
      cancel()
      attempt = 0
      attemptNow()
    },

    /** Calls fn(phase) on every change. */
    subscribe(fn) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },

    dispose() {
      disposed = true
      clock.clearTimeout(handshake)
      cancel()
      clock.clearTimeout(pingTimer)
      waitingForRoute?.()
      offState()
      offFrames()
    },
  }
}
