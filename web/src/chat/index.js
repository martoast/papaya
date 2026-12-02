// The chat module's entry: mounts a thread view into any element. A grid cell
// or tab calls mountChat with the page's chat socket (socket.js, or
// mockSocket.js for a fixture) and a thread id.
//
// One store per socket: every view on the same socket shares it, and the
// thread is subscribed while at least one view shows it.

import { h, render } from 'preact'
import { ChatThread } from './ChatThread.jsx'
import { createStore } from './store.js'
import './chat.css'

const attached = new WeakMap() // socket -> { store, holders: Map<threadId, count> }

function attach(socket) {
  let entry = attached.get(socket)
  if (!entry) {
    const store = createStore()
    socket.listen(store.apply)
    entry = { store, holders: new Map() }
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
 * @param {{socket: import('./socket.js').ChatSocket, threadId: string}} options
 * @returns {() => void} unmount: removes the view and, if it was the last one
 *   showing that thread, unsubscribes and drops the thread's state.
 */
export function mountChat(container, { socket, threadId }) {
  const { store, holders } = attach(socket)
  const count = holders.get(threadId) ?? 0
  holders.set(threadId, count + 1)
  // The cursor is read each time a socket opens, so a reopen resumes.
  if (count === 0) socket.subscribeThread(threadId, () => store.selectThreadState(threadId)?.seq)

  render(h(ChatThread, { store, threadId }), container)

  let mounted = true
  return () => {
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
}
