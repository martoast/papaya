// The chat module's entry: mounts a thread view into any element. A grid cell
// or tab calls mountChat with the page's chat socket (socket.js, or
// mockSocket.js for a fixture) and a thread id.
//
// One store per socket: every view on the same socket shares it, and the
// thread is subscribed while at least one view shows it.

import { h, render } from 'preact'
import { ChatThread } from './ChatThread.jsx'
import { createStore } from './store.js'
import { createOutbox } from './composer/outbox.js'
import { createDrafts } from './composer/drafts.js'
import { createRequestsUi } from './requests/ui.js'
import './chat.css'

async function getJSON(url) {
  const res = await fetch(url, { credentials: 'same-origin', headers: { Accept: 'application/json' } })
  if (!res.ok) throw new Error(`${res.status}`)
  return res.json()
}

/** A body left out of the snapshot (04 4.2 History). */
export const fetchItem = (id) => getJSON(`/api/items/${encodeURIComponent(id)}`)

/** A page of earlier items (12 R2 completed). */
export const fetchHistory = (threadId, cursor) =>
  getJSON(`/api/threads/${encodeURIComponent(threadId)}/history?cursor=${encodeURIComponent(cursor)}&limit=100`)

let drafts = null
// One drafts store per page; pending saves are written when the page hides.
function sharedDrafts() {
  if (!drafts) {
    drafts = createDrafts()
    globalThis.addEventListener?.('pagehide', () => drafts.flush())
  }
  return drafts
}

const attached = new WeakMap() // socket -> { store, holders: Map<threadId, count> }

function attach(socket) {
  let entry = attached.get(socket)
  if (!entry) {
    const store = createStore()
    socket.listen((frame) => {
      store.apply(frame)
      // A subscriber that fell behind asks again from its committed cursor.
      if (frame?.type === 'thread.closed' && frame.code === 'behind' && entry.holders.has(frame.threadId)) {
        socket.subscribeThread(frame.threadId, () => store.selectThreadState(frame.threadId)?.seq)
      }
    })
    // Streaming overlays never survive a closed or reopening socket (12 R2).
    socket.watchState((state) => {
      if (state !== 'open') store.disconnected()
    })
    const drafts = sharedDrafts()
    const outbox = createOutbox({ socket, store, onRefused: (threadId, text, reason) => drafts.restore(threadId, text, reason) })
    entry = { store, holders: new Map(), outbox, drafts, requestsUi: createRequestsUi({ socket }) }
    attached.set(socket, entry)
  }
  return entry
}

/**
 * The store fed by a socket, created on first use.
 * @param {import('./socket.js').ChatSocket} socket
 * @returns {ReturnType<typeof createStore>}
 */
export function storeFor(socket) {
  return attach(socket).store
}

/**
 * Mounts one chat thread into a container and subscribes to it.
 * @param {HTMLElement} container
 * @param {{socket: import('./socket.js').ChatSocket, threadId: string, loadItem?: Function|null, loadHistory?: Function|null}} options
 * @returns {() => void} unmount: removes the view and, if it was the last one
 *   showing that thread, unsubscribes and drops the thread's state.
 */
export function mountChat(container, { socket, threadId, loadItem = fetchItem, loadHistory = fetchHistory }) {
  const { store, holders, outbox, drafts, requestsUi } = attach(socket)
  const count = holders.get(threadId) ?? 0
  holders.set(threadId, count + 1)
  // The cursor is read each time a socket opens, so a reopen resumes.
  if (count === 0) socket.subscribeThread(threadId, () => store.selectThreadState(threadId)?.seq)

  render(h(ChatThread, { store, threadId, loadItem, loadHistory, socket, outbox, drafts, requestsUi }), container)

  let mounted = true
  const unmount = () => {
    if (!mounted) return
    mounted = false
    render(null, container)
    const left = holders.get(threadId) - 1
    if (left > 0) {
      holders.set(threadId, left)
      return
    }
    holders.delete(threadId)
    socket.unsubscribeThread(threadId)
    store.forget(threadId)
  }
  /** Re-creates the view only (subscription and store kept), as a navigation would. */
  unmount.remount = () => {
    if (!mounted) return
    render(null, container)
    render(h(ChatThread, { store, threadId, loadItem, loadHistory, socket, outbox, drafts, requestsUi }), container)
  }
  return unmount
}
