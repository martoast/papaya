// The client for the chat socket (/ws/chat): one per browser tab, carrying
// every thread the page shows (docs/chat/02-protocols.md 2.3 as amended by
// docs/chat/12-review-resolutions.md R1 to R3; field names from
// internal/agent/wire.go).
//
// What it does: opens the socket, parses frames and hands them to listeners,
// adds a clientId to every state-changing command and settles the command's
// promise from the matching ack, and remembers subscriptions so they are sent
// again whenever a socket opens. What it does not do: decide when to
// reconnect. close() and reopen() are the whole API for that (package U7).

import { systemClock } from './helpers/clock.js'

/** How long a state-changing command waits for its ack before its outcome is reported unknown. */
export const ACK_TIMEOUT_MS = 10_000

// wire.go ClientCommand.Mutates: the commands that need a clientId.
const MUTATING = new Set(['message.send', 'run.interrupt', 'task.stop', 'request.respond', 'thread.set', 'queue.edit', 'thread.settle', 'thread.unsettle'])

/**
 * Reports whether a command changes state, and so carries a clientId and is
 * answered by an ack.
 * @param {{type?: string}} command
 * @returns {boolean}
 */
export function isMutating(command) {
  return MUTATING.has(command?.type)
}

/**
 * Why a command did not succeed. `code` is the ack's code (invalid, forbidden,
 * not_found, conflict, already_answered, busy), or one of the client's own:
 * `offline` (never sent), `unknown` (sent, no answer in time or the socket
 * closed first: it may or may not have been applied), `pending` (a command
 * with that clientId is still waiting).
 */
export class CommandError extends Error {
  /**
   * @param {string} code
   * @param {string} message
   * @param {{clientId?: string, ack?: object}} [details]
   */
  constructor(code, message, { clientId, ack } = {}) {
    super(message)
    this.name = 'CommandError'
    this.code = code
    this.clientId = clientId
    this.ack = ack
  }
}

/**
 * @typedef {'connecting' | 'open' | 'closed'} SocketState
 *
 * @typedef {object} ChatSocket
 * @property {(command: object) => Promise<object|null>} send
 *   Sends a command. A state-changing one gets a clientId (unless it already
 *   has one, for a deliberate manual retry) and resolves with its ack.
 * @property {(threadId: string, afterSeq?: number | (() => number|undefined)) => void} subscribeThread
 * @property {(threadId: string) => void} unsubscribeThread
 * @property {(afterSeq?: number | (() => number|undefined)) => void} subscribeShell
 * @property {(fn: (frame: object) => void) => () => void} listen  Adds a frame listener.
 * @property {(fn: (state: SocketState) => void) => () => void} watchState  Adds a state listener.
 * @property {() => Array<{clientId: string, command: object, status: 'waiting'|'unknown'}>} pendingCommands
 * @property {(clientId: string) => void} forgetCommand  Drops a command whose outcome was reconciled.
 * @property {() => void} close
 * @property {() => void} reopen
 * @property {SocketState} state
 */

/**
 * Opens the chat socket.
 * @param {object} options
 * @param {string} options.url
 * @param {(frame: object) => void} [options.onFrame]  Every parsed frame, acks included.
 * @param {(state: SocketState) => void} [options.onState]
 * @param {typeof WebSocket} [options.WebSocketImpl]
 * @param {import('./helpers/clock.js').Clock} [options.clock]
 * @param {number} [options.ackTimeoutMs]
 * @param {() => string} [options.newClientId]
 * @returns {ChatSocket}
 */
export function createSocket({
  url,
  onFrame,
  onState,
  WebSocketImpl = globalThis.WebSocket,
  clock = systemClock,
  ackTimeoutMs = ACK_TIMEOUT_MS,
  newClientId = () => crypto.randomUUID(),
  early = null,
}) {
  // What the hub serves this caller on this connection, from its hello frame
  // (wire.go HelloFrame): commandStatus, planMode, steer, queueEdit,
  // attachments, approveHere, models. Every connection starts with all of
  // them false until its hello arrives; a later hello replaces them.
  const NO_CAPS = Object.freeze({ models: Object.freeze([]) })
  let caps = NO_CAPS
  const capListeners = new Set()
  const setCaps = (next, source = 'identity') => {
    caps = next
    for (const fn of [...capListeners]) fn(caps, source)
  }
  const statusWaiters = new Map() // clientId -> { resolve, reject, timer }
  let ws = null
  let state = 'closed'
  const frameListeners = new Set(onFrame ? [onFrame] : [])
  const stateListeners = new Set(onState ? [onState] : [])
  const pending = new Map() // clientId -> { command, status, resolve, reject, timer }
  const threads = new Map() // threadId -> afterSeq (number | function | undefined)
  let shell = null // null: not subscribed; otherwise { afterSeq }
  // On an adopted early socket, wait until the buffered pre-subscription frames
  // drain and live hello is processed before sending shell/thread subscriptions.
  let awaitingHello = false
  let earlyQueue = null // FIFO queue while buffered frames from early socket drain

  const setState = (next) => {
    if (state === next) return
    state = next
    for (const fn of stateListeners) fn(next)
  }

  const write = (obj) => ws.send(JSON.stringify(obj))

  const cursor = (afterSeq) => {
    const seq = typeof afterSeq === 'function' ? afterSeq() : afterSeq
    return Number.isFinite(seq) ? { afterSeq: seq } : {}
  }

  const sendSubscriptions = () => {
    if (shell) write({ type: 'shell.subscribe', ...cursor(shell.afterSeq) })
    for (const [threadId, afterSeq] of threads) {
      write({ type: 'thread.subscribe', threadId, ...cursor(afterSeq) })
    }
  }

  // A command still waiting when its socket goes away may or may not have
  // reached the hub. It is reported unknown, never re-sent.
  const markUnknown = (clientId, entry) => {
    clock.clearTimeout(entry.timer)
    entry.timer = null
    entry.status = 'unknown'
    entry.reject(
      new CommandError('unknown', 'No answer from Papaya: the command may or may not have been applied.', {
        clientId,
      }),
    )
  }

  const settle = (ack) => {
    const entry = pending.get(ack.clientId)
    if (!entry) return
    pending.delete(ack.clientId)
    // Already reported unknown: the frame listeners see this late ack and
    // reconcile; the promise was settled long ago.
    if (entry.status === 'unknown') return
    clock.clearTimeout(entry.timer)
    if (ack.ok) entry.resolve(ack)
    else entry.reject(new CommandError(ack.code || 'error', ack.error || 'The command was refused.', { clientId: ack.clientId, ack }))
  }

  const receive = (data) => {
    let frame
    try {
      frame = JSON.parse(data)
    } catch {
      return
    }
    if (!frame || typeof frame.type !== 'string') return
    if (frame.type === 'hello') {
      const c = frame.capabilities && typeof frame.capabilities === 'object' ? frame.capabilities : {}
      setCaps(
        Object.freeze({
          ...c,
          models: Object.freeze(Array.isArray(c.models) ? c.models.filter((m) => typeof m === 'string') : []),
          providers: Array.isArray(c.providers) ? c.providers : null,
          usage: c.usage && typeof c.usage === 'object' ? c.usage : null,
        }),
      )
    }
    if (frame.type === 'providers' && Array.isArray(frame.providers)) {
      setCaps(Object.freeze({ ...(caps || {}), providers: frame.providers }), 'providers')
    }
    // Every account's usage limits (admins only; internal/usage).
    if (frame.type === 'usage' && frame.usage && typeof frame.usage === 'object') {
      setCaps(Object.freeze({ ...(caps || {}), usage: frame.usage }), 'usage')
    }
    // An ack with a client id is always the outcome of that command itself.
    if (frame.type === 'ack') settle(frame)
    // A lookup's answer is its own frame (wire.go CommandStatusFrame).
    if (frame.type === 'command.status') {
      const waiter = statusWaiters.get(frame.clientId)
      if (waiter) {
        statusWaiters.delete(frame.clientId)
        clock.clearTimeout(waiter.timer)
        waiter.resolve({ state: frame.state, ack: frame.state === 'found' ? (frame.ack ?? null) : null, error: frame.error ?? '' })
      }
    }
    for (const fn of frameListeners) fn(frame)
    if (frame.type === 'hello' && awaitingHello && !earlyQueue && state === 'open') {
      awaitingHello = false
      sendSubscriptions()
    }
  }

  const detach = () => {
    if (!ws) return
    const old = ws
    ws = null
    awaitingHello = false
    earlyQueue = null
    old.onopen = old.onmessage = old.onclose = old.onerror = null
    old.close()
    for (const [clientId, entry] of pending) if (entry.status === 'waiting') markUnknown(clientId, entry)
    for (const [clientId, waiter] of statusWaiters) {
      clock.clearTimeout(waiter.timer)
      waiter.reject(new CommandError('offline', 'The connection closed before Papaya answered.', { clientId }))
    }
    statusWaiters.clear()
    // What this connection was allowed ends with it.
    if (caps !== NO_CAPS) setCaps(NO_CAPS)
    setState('closed')
  }

  const bind = (socket, alreadyOpen, buffered, waitHello) => {
    ws = socket
    awaitingHello = !!waitHello
    if (alreadyOpen) {
      setState('open')
      if (waitHello || (buffered && buffered.length > 0)) {
        earlyQueue = buffered ? buffered.slice() : []
        queueMicrotask(() => {
          if (ws !== socket || !earlyQueue) return
          let sawHello = false
          while (ws === socket && earlyQueue && earlyQueue.length > 0) {
            const d = earlyQueue.shift()
            try {
              const parsed = JSON.parse(d)
              if (parsed?.type === 'hello') sawHello = true
            } catch {
              // ignored in receive()
            }
            receive(d)
          }
          if (ws !== socket) return
          earlyQueue = null
          if (state === 'open' && awaitingHello && sawHello) {
            awaitingHello = false
            sendSubscriptions()
          }
        })
      }
    } else {
      setState('connecting')
    }
    socket.onopen = () => {
      if (ws !== socket) return
      setState('open')
      if (!awaitingHello) sendSubscriptions()
    }
    socket.onmessage = (event) => {
      if (ws !== socket) return
      if (earlyQueue) earlyQueue.push(event.data)
      else receive(event.data)
    }
    socket.onclose = () => {
      if (ws === socket) detach()
    }
    // An error is always followed by close, which does the work.
    socket.onerror = () => {}
  }

  const open = () => {
    bind(new WebSocketImpl(url), false, null, false)
  }

  const api = {
    send(command) {
      if (!isMutating(command)) {
        if (state !== 'open') return Promise.reject(new CommandError('offline', 'Not connected.'))
        write(command)
        return Promise.resolve(null)
      }
      const clientId = command.clientId || newClientId()
      if (state !== 'open') {
        return Promise.reject(
          new CommandError('offline', 'Not connected: not sent. Try again once it is connected.', { clientId }),
        )
      }
      if (pending.has(clientId)) {
        return Promise.reject(new CommandError('pending', 'That command is still waiting for an answer.', { clientId }))
      }
      const full = { ...command, clientId }
      return new Promise((resolve, reject) => {
        const entry = { command: full, status: 'waiting', resolve, reject, timer: null }
        entry.timer = clock.setTimeout(() => markUnknown(clientId, entry), ackTimeoutMs)
        pending.set(clientId, entry)
        write(full)
      })
    },

    subscribeThread(threadId, afterSeq) {
      threads.set(threadId, afterSeq)
      if (state === 'open' && !awaitingHello && !earlyQueue) {
        write({ type: 'thread.subscribe', threadId, ...cursor(afterSeq) })
      }
    },

    unsubscribeThread(threadId) {
      if (!threads.delete(threadId)) return
      if (state === 'open' && !awaitingHello && !earlyQueue) write({ type: 'thread.unsubscribe', threadId })
    },

    subscribeShell(afterSeq) {
      shell = { afterSeq }
      if (state === 'open' && !awaitingHello && !earlyQueue) {
        write({ type: 'shell.subscribe', ...cursor(afterSeq) })
      }
    },

    listen(fn) {
      frameListeners.add(fn)
      return () => frameListeners.delete(fn)
    },

    watchState(fn) {
      stateListeners.add(fn)
      return () => stateListeners.delete(fn)
    },

    pendingCommands() {
      return [...pending].map(([clientId, { command, status }]) => ({ clientId, command, status }))
    },

    /** Whether this connection's hello grants a capability (false until it arrives). */
    can(name) {
      return caps[name] === true
    },

    /** This connection's capabilities as the hello gave them (frozen). */
    capabilities() {
      return caps
    },

    /** The model aliases the hub offers on this connection. */
    models() {
      return caps.models
    },

    /** Calls fn(capabilities) whenever a hello changes them, or a close clears them. */
    watchCapabilities(fn) {
      capListeners.add(fn)
      return () => capListeners.delete(fn)
    },

    /**
     * Asks what became of an earlier command (command.status). Resolves with
     * {state: "found", ack} (the stored outcome), {state: "none"} (no
     * receipt: uncertain), or {state: "error", error} (the lookup failed:
     * nothing is known). Rejects when the capability is absent
     * ("unsupported"), when not connected ("offline"), or with no answer in
     * time ("unknown").
     */
    status(clientId) {
      if (caps.commandStatus !== true) return Promise.reject(new CommandError('unsupported', 'Papaya cannot say yet.', { clientId }))
      if (state !== 'open') return Promise.reject(new CommandError('offline', 'Not connected.', { clientId }))
      if (statusWaiters.has(clientId)) return statusWaiters.get(clientId).promise
      let resolve, reject
      const promise = new Promise((res, rej) => {
        resolve = res
        reject = rej
      })
      const timer = clock.setTimeout(() => {
        statusWaiters.delete(clientId)
        reject(new CommandError('unknown', 'No answer from Papaya.', { clientId }))
      }, ackTimeoutMs)
      statusWaiters.set(clientId, { resolve, reject, timer, promise })
      write({ type: 'command.status', clientId })
      return promise
    },

    forgetCommand(clientId) {
      const entry = pending.get(clientId)
      if (entry?.status === 'unknown') pending.delete(clientId)
    },

    close() {
      detach()
    },

    reopen() {
      detach()
      open()
    },

    get state() {
      return state
    },
  }

  const adopted = early?.take?.() ?? null
  if (adopted) {
    try {
      const isOpen = adopted.ws.readyState === 1
      bind(adopted.ws, isOpen, isOpen ? adopted.buffered : null, true)
    } catch (err) {
      try {
        adopted.ws.close()
      } catch {
        // already closed
      }
      detach()
      throw err
    }
  } else {
    open()
  }
  return api
}
