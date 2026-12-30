// The chat module's entry: mounts a thread view into any element. A grid cell
// or tab calls mountChat with the page's chat socket (socket.js, or
// mockSocket.js for a fixture) and a thread id.
//
// One store per socket: every view on the same socket shares it, and the
// thread is subscribed while at least one view shows it.

import { replies } from './reply/reply.js'
import { h, render } from 'preact'
import { ChatShell } from './ChatShell.jsx'
import { createUnread } from './sidebar/unread.js'
import { createNoticeList } from './humancheck/noticeList.js'
import { createStore } from './store.js'
import { createOutbox } from './composer/outbox.js'
import { attachmentQueue } from './composer/attachmentQueue.js'
import { isForeground, homeShows, watchForeground } from './foreground.js'
import { createDrafts } from './composer/drafts.js'
import { createRequestsUi } from './requests/ui.js'
import { createConnection } from './connection.js'
import { createSessionConfirm } from './requests/session.js'
import { refreshForSession } from './sessionRefresh.js'
import { reachability } from '../connectivity.js'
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

const attached = new WeakMap()
const connections = new Set() // { connection, socket }

// A person session minted elsewhere on the page (Settings > Devices) reaches
// no open socket: every chat connection reconnects to read its new hello.
// The asker learns how many connections there are (detail.onCount) and what
// each NEW hello says about approving (detail.onHello): that hello, not the
// session request, is the confirmation.
globalThis.addEventListener?.('papaya:chat-session', (e) => {
  const d = e?.detail ?? {}
  // The asker gets the cancel back on its own detail (synchronous dispatch).
  d.cancel = refreshForSession(connections, d)
}) // socket -> { store, holders: Map<threadId, count> }

function attach(socket) {
  let entry = attached.get(socket)
  if (!entry) {
    const store = createStore()
    // Pausable views inherit this same subscription from the socket store.
    store.noticeList = createNoticeList()
    socket.listen((frame) => {
      if (frame?.type === 'hello') store.noticeList.identity(true)
      store.apply(frame)
      // A closed thread (forbidden, not found) keeps nothing it could act on.
      if (frame?.type === 'thread.closed' && (frame.code === 'forbidden' || frame.code === 'not_found')) {
        entry.outbox.dropThread(frame.threadId)
        entry.requestsUi.dropThread(frame.threadId)
      }
      // A subscriber that fell behind asks again from its committed cursor.
      if (frame?.type === 'thread.closed' && frame.code === 'behind' && entry.holders.has(frame.threadId)) {
        socket.subscribeThread(frame.threadId, () => store.selectThreadState(frame.threadId)?.seq)
      }
    })
    // Streaming overlays never survive a closed or reopening socket (12 R2).
    socket.watchState((state) => {
      if (state !== 'open') {
        store.noticeList.identity(false)
        store.disconnected()
      }
    })
    const drafts = sharedDrafts()
    const outbox = createOutbox({
      socket,
      store,
      onRefused: (threadId, text, reason, back) => {
        drafts.restore(threadId, text, reason)
        if (back?.attachments?.length) attachmentQueue(socket).restore(threadId, back.attachments, back.stale)
      },
      onReplyBack: (threadId, quote) => replies.restore(threadId, quote),
      onAccepted: (_threadId, entry) => attachmentQueue(socket).release(entry.attachments),
    })
    entry = {
      store,
      holders: new Map(),
      outbox,
      drafts,
      // Only the chat in front answers, with the authority it needs now (Sol).
      requestsUi: createRequestsUi({ socket, store, isForeground, homeShows, watchForeground, mayApprove: () => (socket.capabilities?.()?.approval ?? 'here') === 'here' }),
      // One reconnect owner per socket, on the page's shared policy (connection.js).
      connection: createConnection({ socket, reachability }),
    }
    connections.add({ connection: entry.connection, socket })
    // "Confirm it is you": mint a person session, then reconnect for a new hello.
    entry.session = createSessionConfirm({ connection: entry.connection, socket })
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
 * The page's chat on a socket without a view yet: its store, subscribed to the
 * shell (threads and machines), with its reconnect owner and session confirm.
 * @param {import('./socket.js').ChatSocket} socket
 */
export function chatPage(socket) {
  const entry = attach(socket)
  entry.unread ??= createUnread()
  if (!entry.shell) {
    entry.shell = true
    socket.subscribeShell(() => entry.store.selectShell().seq ?? undefined)
  }
  return entry
}

/**
 * What Home (home/HomeView.jsx) needs from the page's chat on a socket: the
 * shared store, request answering, session confirm and outbox, and a way to
 * keep a thread loaded while its request card is shown.
 * @param {import('./socket.js').ChatSocket} socket
 */
export function homeKit(socket) {
  const entry = holdings(chatPage(socket), socket)
  return {
    store: entry.store,
    requestsUi: entry.requestsUi,
    session: entry.session,
    outbox: entry.outbox,
    approval: () => socket.capabilities?.()?.approval ?? 'here',
    // A new hello (identity, policy, approval): Home loads again from nothing.
    watchIdentity: (fn) => socket.watchCapabilities?.((caps, source) => {
      // Quota and model updates leave the authority unchanged.
      if (source !== 'providers' && source !== 'usage') fn(caps)
    }) ?? (() => {}),
    hold: (id) => entry.hold(id),
    release: (id) => entry.release(id),
  }
}

/**
 * A view of the store for one chat page that can be paused: while its page is
 * hidden, change notifications are held (the state itself keeps updating) and
 * delivered once when it is shown, so a hidden page does no rendering.
 */
function pausable(store) {
  let paused = false
  const pending = new Set()
  const view = Object.create(store)
  const wrap = (fn) => () => {
    if (paused) pending.add(fn)
    else fn()
  }
  view.subscribe = (threadId, fn) => store.subscribe(threadId, wrap(fn))
  view.subscribeShell = (fn) => store.subscribeShell(wrap(fn))
  view.pause = () => {
    paused = true
  }
  view.resume = () => {
    if (!paused) return
    paused = false
    const due = [...pending]
    pending.clear()
    for (const fn of due) fn()
  }
  return view
}

/**
 * Starts loading a thread on intent (a press, a hover), before its page
 * opens, and lets go after `ms` unless the page has taken it by then (T3:
 * startOpeningEnvironmentThread, useThreadIntentPrefetch).
 */
export function prefetchThread(socket, threadId, ms = 3000) {
  const entry = holdings(attach(socket), socket)
  entry.hold(threadId)
  setTimeout(() => entry.release(threadId), ms)
}

/** How many threads left behind keep their state for a quick way back. */
export const KEEP_RECENT = 8

// Subscriptions by holder count. A thread nobody shows is unsubscribed but
// its state is kept for the last KEEP_RECENT of them (coming back shows it at
// once and resumes from its cursor); older ones are dropped.
function holdings(entry, socket) {
  if (entry.hold) return entry
  const { store, holders } = entry
  const recent = [] // released thread ids, oldest first
  entry.hold = (threadId) => {
    const count = holders.get(threadId) ?? 0
    holders.set(threadId, count + 1)
    const at = recent.indexOf(threadId)
    if (at >= 0) recent.splice(at, 1)
    // The cursor is read each time a socket opens, so a reopen resumes.
    if (count === 0) socket.subscribeThread(threadId, () => store.selectThreadState(threadId)?.seq)
  }
  entry.release = (threadId) => {
    const left = (holders.get(threadId) ?? 0) - 1
    if (left > 0) {
      holders.set(threadId, left)
      return
    }
    holders.delete(threadId)
    socket.unsubscribeThread(threadId)
    recent.push(threadId)
    while (recent.length > KEEP_RECENT) store.forget(recent.shift())
  }
  return entry
}

/**
 * Mounts a chat window into a container: the sidebar and one thread at a
 * time, starting with `threadId`.
 * @param {HTMLElement} container
 * @param {{socket: import('./socket.js').ChatSocket, threadId: string, loadItem?: Function|null, loadHistory?: Function|null}} options
 * @returns {(() => void) & {remount: () => void}} unmount: removes the view and lets go of its thread
 */
export function mountChat(container, { socket, threadId, loadItem = fetchItem, loadHistory = fetchHistory, openThread = null, navOutside = false, onHome = null, menu = null, terminal = null, conductorCall = null }) {
  const entry = holdings(attach(socket), socket)
  const { outbox, drafts, requestsUi, connection } = entry
  const store = pausable(entry.store)
  if (!entry.shell) {
    entry.shell = true
    socket.subscribeShell(() => store.selectShell().seq ?? undefined)
  }
  entry.unread ??= createUnread()

  let current = null
  const hold = (id) => entry.hold(id)
  const release = (id) => entry.release(id)
  const onShow = (id) => {
    if (id === current) return
    if (id) hold(id)
    if (current) release(current)
    current = id
  }
  const props = {
    store,
    socket,
    outbox,
    drafts,
    requestsUi,
    unread: entry.unread,
    connection,
    conductorCall,
    session: entry.session,
    loadItem,
    loadHistory,
    initialThreadId: threadId,
    openThread,
    navOutside,
    onHome,
    menu,
    terminal,
    // The shell tells which thread is shown; holding follows it.
    onShow,
    hold,
    release,
  }
  // Subscribe the initial thread immediately before Preact renders ChatShell so
  // the thread.subscribe round-trip overlaps initial UI mount instead of waiting
  // for ChatShell's post-paint useEffect.
  if (threadId) onShow(threadId)
  try {
    render(h(ChatShell, props), container)
  } catch (err) {
    if (current) release(current)
    current = null
    throw err
  }

  let mounted = true
  const unmount = () => {
    if (!mounted) return
    mounted = false
    render(null, container)
    if (current) release(current)
    current = null
  }
  /** A hidden page holds its rendering; shown, it catches up at once. */
  unmount.pause = () => store.pause()
  unmount.resume = () => store.resume()
  /** Re-creates the view (subscriptions and store kept), as a navigation would. */
  unmount.remount = () => {
    if (!mounted) return
    // The re-created shell shows the same thread: onShow sees it is current
    // and holding does not change.
    render(null, container)
    render(h(ChatShell, { ...props, initialThreadId: current ?? threadId }), container)
  }
  unmount.connection = connection
  return unmount
}
