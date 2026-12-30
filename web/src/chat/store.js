// The chat client's state: the sidebar's thread list and, per subscribed
// thread, its thread row, runs, items, requests, last applied sequence and the
// overlays of text still streaming. Framework-free; the views read it through
// the selectors at the bottom.
//
// Rules (docs/chat/12-review-resolutions.md R2):
// - a thread.event applies only if its seq is above the last applied one;
// - a thread.snapshot replaces the thread's state and drops every overlay;
// - a thread.stream frame is an overlay, applied only while no committed item
//   with that id exists and only if its rev is above the overlay's last rev;
// - a committed item removes the overlay for its id for good;
// - an overlay that is never committed (thinking the agent did not disclose)
//   goes when its run's message is committed or the run ends.
// Updates are immutable: a changed item is a new object, unchanged items keep
// their identity, and any change replaces the items array.

import { deepEqual } from './helpers/equal.js'

const EMPTY = Object.freeze([])
const NO_OVERLAYS = Object.freeze({})
const EMPTY_SHELL = Object.freeze({ seq: null, threads: EMPTY, machines: EMPTY })
const SHELL = Symbol('shell')

/**
 * Orders items by (pos, id), the total order the hub pages by (12 R2).
 * @param {{pos: number, id: string}} a
 * @param {{pos: number, id: string}} b
 * @returns {number}
 */
export function compareItems(a, b) {
  if (a.pos !== b.pos) return a.pos < b.pos ? -1 : 1
  if (a.id === b.id) return 0
  return a.id < b.id ? -1 : 1
}

// Index of the first element of a sorted array that sorts after `item`.
function insertionPoint(sorted, item, compare) {
  let lo = 0
  let hi = sorted.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (compare(sorted[mid], item) <= 0) lo = mid + 1
    else hi = mid
  }
  return lo
}

const compareRuns = (a, b) => (a.ordinal ?? 0) - (b.ordinal ?? 0) || (a.id === b.id ? 0 : a.id < b.id ? -1 : 1)
const keepOrder = () => 0

// Returns `list` with `value` put in place of the element with the same id, or
// inserted where `compare` sorts it. The same array comes back when an equal
// element is already there, so nothing downstream sees a change.
function upsert(list, value, compare) {
  const at = list.findIndex((x) => x.id === value.id)
  if (at >= 0 && deepEqual(list[at], value)) return list
  const next = at >= 0 ? [...list.slice(0, at), ...list.slice(at + 1)] : [...list]
  if (at >= 0 && compare(list[at], value) === 0) {
    next.splice(at, 0, value)
    return next
  }
  next.splice(insertionPoint(next, value, compare), 0, value)
  return next
}

function sorted(list, compare) {
  return Array.isArray(list) ? [...list].sort(compare) : []
}

function withoutKey(obj, key) {
  if (!(key in obj)) return obj
  const next = { ...obj }
  delete next[key]
  return Object.keys(next).length ? next : NO_OVERLAYS
}

function snapshotState(frame, prev) {
  return {
    threadId: frame.threadId,
    // Rises with every snapshot or closure: a history page asked for under an
    // older generation is dropped (it could reinsert closed or replaced data).
    gen: (prev?.gen ?? 0) + 1,
    closed: null,
    seq: frame.seq,
    synced: false,
    thread: frame.thread ?? null,
    runs: sorted(frame.runs, compareRuns),
    items: sorted(frame.items, compareItems),
    requests: Array.isArray(frame.requests) ? frame.requests : [],
    overlays: NO_OVERLAYS,
    historyCursor: frame.historyCursor ?? null,
  }
}

/**
 * A refused or ended subscription (wire.go ThreadClosedFrame):
 * - forbidden: the transcript is dropped from memory at once;
 * - not_found: the thread is gone; nothing is kept;
 * - behind: the subscriber fell behind; committed state and cursor stay,
 *   streaming overlays go, and the view waits for the resubscribe.
 */
function closedState(threadId, prev, code) {
  if (code === 'behind' && prev) return { ...prev, synced: false, overlays: NO_OVERLAYS, gen: prev.gen + 1 }
  return {
    threadId,
    gen: (prev?.gen ?? 0) + 1,
    closed: code === 'forbidden' ? 'forbidden' : 'not_found',
    seq: prev?.seq ?? null,
    synced: false,
    thread: code === 'forbidden' ? null : (prev?.thread ?? null),
    runs: EMPTY,
    items: EMPTY,
    requests: EMPTY,
    overlays: NO_OVERLAYS,
    historyCursor: null,
  }
}

const ENDED_RUN = new Set(['completed', 'interrupted', 'failed', 'cancelled'])

// The overlays without those that match; the same object when none does.
function withoutOverlays(overlays, drop) {
  const keys = Object.keys(overlays).filter((k) => drop(overlays[k]))
  if (!keys.length) return overlays
  const next = { ...overlays }
  for (const k of keys) delete next[k]
  return next
}

// Applies one committed event; returns the next state (seq set by the caller).
function applyEvent(state, event) {
  const payload = event?.payload
  if (!payload || typeof payload !== 'object') return state
  switch (event.kind) {
    case 'item': {
      if (typeof payload.id !== 'string') return state
      const items = upsert(state.items, payload, compareItems)
      let overlays = withoutKey(state.overlays, payload.id)
      // Thinking the agent did not disclose streams but is never committed:
      // its message has come, so the "Thinking…" overlay goes.
      if (payload.type === 'assistant_message') overlays = withoutOverlays(overlays, (o) => o.runId === payload.runId && o.itemType === 'reasoning')
      return items === state.items && overlays === state.overlays ? state : { ...state, items, overlays }
    }
    case 'run': {
      const runs = upsert(state.runs, payload, compareRuns)
      // A finished run commits nothing more: what only streamed in it goes.
      const overlays = ENDED_RUN.has(payload.status) ? withoutOverlays(state.overlays, (o) => o.runId === payload.id) : state.overlays
      return runs === state.runs && overlays === state.overlays ? state : { ...state, runs, overlays }
    }
    case 'request': {
      const requests = upsert(state.requests, payload, keepOrder)
      return requests === state.requests ? state : { ...state, requests }
    }
    case 'thread':
      return deepEqual(state.thread, payload) ? state : { ...state, thread: payload }
    default:
      // A kind this client does not know yet: the sequence still advances.
      return state
  }
}

function applyStream(state, frame) {
  const id = frame.itemId
  if (typeof id !== 'string' || !Number.isFinite(frame.rev)) return state
  if (state.items.some((item) => item.id === id)) return state
  const last = state.overlays[id]
  if (last && frame.rev <= last.rev) return state
  const overlay = {
    itemId: id,
    itemType: frame.itemType,
    runId: frame.runId,
    pos: frame.pos,
    rev: frame.rev,
    text: typeof frame.text === 'string' ? frame.text : '',
  }
  return { ...state, overlays: { ...state.overlays, [id]: overlay } }
}

// An overlay shown as an item, so a view needs one shape only.
function overlayEntry(threadId, overlay) {
  return {
    id: overlay.itemId,
    threadId,
    runId: overlay.runId,
    pos: overlay.pos,
    type: overlay.itemType,
    status: 'running',
    streaming: true,
    overlay: true,
    rev: overlay.rev,
    payload: { text: overlay.text },
  }
}

/**
 * @typedef {object} ThreadState
 * @property {string} threadId
 * @property {number} seq  Last applied committed sequence.
 * @property {boolean} synced  thread.synced has arrived since the last snapshot.
 * @property {object|null} thread
 * @property {object[]} runs  Sorted by ordinal.
 * @property {object[]} items  Committed items, sorted by (pos, id).
 * @property {object[]} requests
 * @property {Record<string, object>} overlays  Streaming text by item id.
 * @property {string|null} historyCursor
 * @property {number} gen  Rises with each snapshot and closure.
 * @property {'forbidden'|'not_found'|null} closed  Set by thread.closed until the next snapshot.
 */

/**
 * Creates an empty chat store.
 * @returns {{
 *   apply: (frame: object) => boolean,
 *   forget: (threadId: string) => void,
 *   subscribe: (threadId: string, fn: () => void) => () => void,
 *   subscribeShell: (fn: () => void) => () => void,
 *   selectShell: () => {seq: number|null, threads: object[], machines: object[]},
 *   selectThreadState: (threadId: string) => ThreadState|null,
 *   selectThread: (threadId: string) => object|null,
 *   selectTimeline: (threadId: string) => object[],
 *   selectTimelineIds: (threadId: string) => string[],
 *   selectEntry: (threadId: string, itemId: string) => object|null,
 * }}
 */
export function createStore() {
  let shell = null
  const threads = new Map()
  const listeners = new Map()
  const timelines = new Map() // threadId -> { items, overlays, entries, ids, byId }
  const overlayEntries = new WeakMap() // overlay -> entry, so an unchanged overlay keeps its entry

  const notify = (key) => {
    const set = listeners.get(key)
    if (set) for (const fn of [...set]) fn()
  }

  const listen = (key, fn) => {
    if (!listeners.has(key)) listeners.set(key, new Set())
    listeners.get(key).add(fn)
    return () => {
      const set = listeners.get(key)
      set?.delete(fn)
      if (set && !set.size) listeners.delete(key)
    }
  }

  const setThread = (threadId, next) => {
    if (threads.get(threadId) === next) return false
    threads.set(threadId, next)
    notify(threadId)
    return true
  }

  const applyShell = (frame) => {
    if (frame.type === 'shell.snapshot') {
      shell = {
        seq: frame.seq,
        threads: Array.isArray(frame.threads) ? frame.threads : EMPTY,
        machines: Array.isArray(frame.machines) ? frame.machines : EMPTY,
      }
    } else {
      // Updates before the first snapshot, or already applied, are dropped.
      if (!shell || !(frame.seq > shell.seq)) return false
      let list = shell.threads
      if (frame.type === 'shell.thread' && frame.thread?.id) list = upsert(list, frame.thread, keepOrder)
      if (frame.type === 'shell.removed') list = list.filter((t) => t.id !== frame.threadId)
      shell = { ...shell, seq: frame.seq, threads: list }
    }
    notify(SHELL)
    return true
  }

  const applyThreadFrame = (frame) => {
    const id = frame.threadId
    if (typeof id !== 'string') return false
    if (frame.type === 'thread.snapshot') return setThread(id, snapshotState(frame, threads.get(id)))
    if (frame.type === 'thread.closed') return setThread(id, closedState(id, threads.get(id), frame.code))
    const state = threads.get(id)
    // Without a snapshot, or after a closure, there is nothing to apply a change to.
    if (!state || state.closed) return false
    if (frame.type === 'thread.synced') return setThread(id, state.synced ? state : { ...state, synced: true })
    if (frame.type === 'thread.stream') return setThread(id, applyStream(state, frame))
    if (!(frame.seq > state.seq)) return false
    return setThread(id, { ...applyEvent(state, frame.event), seq: frame.seq })
  }

  const timeline = (threadId) => {
    const state = threads.get(threadId)
    if (!state) return null
    const cached = timelines.get(threadId)
    if (cached && cached.items === state.items && cached.overlays === state.overlays) return cached

    const extra = Object.values(state.overlays).map((overlay) => {
      let entry = overlayEntries.get(overlay)
      if (!entry) {
        entry = overlayEntry(threadId, overlay)
        overlayEntries.set(overlay, entry)
      }
      return entry
    })
    const entries = extra.length ? [...state.items, ...extra].sort(compareItems) : state.items
    let ids = entries.map((e) => e.id)
    if (cached && cached.ids.length === ids.length && cached.ids.every((x, i) => x === ids[i])) ids = cached.ids
    const next = { items: state.items, overlays: state.overlays, entries, ids, byId: new Map(entries.map((e) => [e.id, e])) }
    timelines.set(threadId, next)
    return next
  }

  return {
    /**
     * Drops a chat this page just deleted (the hub answered 204) from the
     * list at once, without waiting for the shell's shell.removed frame,
     * which can lag behind a busy hub (2026-12-06: Alex pressed Delete again,
     * thinking it had not worked). The seq is left as it is, so the hub's
     * own frames still apply in order.
     */
    dropThread(id) {
      if (!shell || !shell.threads.some((t) => t.id === id)) return false
      shell = { ...shell, threads: shell.threads.filter((t) => t.id !== id) }
      notify(SHELL)
      return true
    },
    /** Applies one frame from the socket. Returns whether anything changed. */
    apply(frame) {
      if (!frame || typeof frame.type !== 'string') return false
      switch (frame.type) {
        case 'shell.snapshot':
        case 'shell.thread':
        case 'shell.removed':
          return applyShell(frame)
        case 'thread.snapshot':
        case 'thread.event':
        case 'thread.stream':
        case 'thread.synced':
        case 'thread.closed':
          return applyThreadFrame(frame)
        default:
          return false
      }
    },

    /**
     * Adds a page of earlier items from GET /api/threads/{id}/history.
     * Items already present keep the committed version the socket gave.
     * @param {string} threadId
     * @param {{items?: object[], runs?: object[], nextCursor?: string|null}} page
     * @param {string} cursor  the cursor the page was asked with; a stale page is dropped
     * @param {number} [gen]   the state's generation when it was asked; a page from before a snapshot or closure is dropped
     */
    applyHistory(threadId, page, cursor, gen = undefined) {
      const state = threads.get(threadId)
      if (!state || state.closed || state.historyCursor !== cursor) return false
      if (gen !== undefined && gen !== state.gen) return false
      const known = new Set(state.items.map((i) => i.id))
      const older = (Array.isArray(page?.items) ? page.items : []).filter((i) => i && typeof i.id === 'string' && !known.has(i.id))
      const items = older.length ? [...state.items, ...older].sort(compareItems) : state.items
      // A live run update may have overtaken the history response.
      const runIds = new Set(state.runs.map((r) => r.id))
      const prior = (Array.isArray(page?.runs) ? page.runs : []).filter((r) => r && typeof r.id === 'string' && !runIds.has(r.id))
      const runs = prior.length ? [...state.runs, ...prior].sort(compareRuns) : state.runs
      return setThread(threadId, { ...state, items, runs, historyCursor: page?.nextCursor ?? null })
    },

    /**
     * The socket closed or is reopening (12 R2): every streaming overlay goes
     * and every thread waits for its replay again. Committed items and the
     * cursor stay, so the resubscribe asks only for what is missing.
     */
    disconnected() {
      for (const [id, state] of threads) {
        if (state.overlays === NO_OVERLAYS && !state.synced) continue
        setThread(id, { ...state, overlays: NO_OVERLAYS, synced: false })
      }
    },

    /** Drops a thread's state, after its last view unsubscribed. */
    forget(threadId) {
      if (!threads.delete(threadId)) return
      timelines.delete(threadId)
      notify(threadId)
    },

    /** Calls fn after every change to one thread. Returns the unsubscribe function. */
    subscribe(threadId, fn) {
      return listen(threadId, fn)
    },

    /** Calls fn after every change to the thread list. Returns the unsubscribe function. */
    subscribeShell(fn) {
      return listen(SHELL, fn)
    },

    selectShell() {
      return shell ?? EMPTY_SHELL
    },

    selectThreadState(threadId) {
      return threads.get(threadId) ?? null
    },

    selectThread(threadId) {
      return threads.get(threadId)?.thread ?? null
    },

    /** One request by id, or null. */
    selectRequest(threadId, requestId) {
      return threads.get(threadId)?.requests.find((r) => r.id === requestId) ?? null
    },

    /** The request that needs the person now: the oldest still pending, or null. */
    selectPendingRequest(threadId) {
      const list = threads.get(threadId)?.requests ?? EMPTY
      let found = null
      for (const r of list) if (r.status === 'pending' && (!found || (r.createdAt ?? 0) < (found.createdAt ?? 0))) found = r
      return found
    },

    /** Committed items and streaming overlays in (pos, id) order; the same array until one changes. */
    selectTimeline(threadId) {
      return timeline(threadId)?.entries ?? EMPTY
    },

    /** The ids of selectTimeline; the same array until the order or membership changes. */
    selectTimelineIds(threadId) {
      return timeline(threadId)?.ids ?? EMPTY
    },

    /** One timeline entry; the same object until that item or overlay changes. */
    selectEntry(threadId, itemId) {
      return timeline(threadId)?.byId.get(itemId) ?? null
    },
  }
}
