// A chat window: the sidebar beside one thread (04 4.1). On a narrow window
// it is one column: the sidebar is the home screen and a thread pushes over
// it, with a way back. Switching threads re-creates the thread view (a
// committed navigation: nothing animates in its first two frames, 14.2).
//
// Unread clears only while the window is visible and focused on the thread.

import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { ChatThread } from './ChatThread.jsx'
import { Sidebar } from './sidebar/Sidebar.jsx'
import { NewThread } from './sidebar/NewThread.jsx'

/** Below this width (CSS px of the chat window) the sidebar and the thread take turns. */
export const NARROW_PX = 640
/** A pressed row's thread is loaded at once; if it is not opened, let go after this. */
export const PREFETCH_HOLD_MS = 5000

export function ChatShell(props) {
  const { store, unread, initialThreadId, onShow, hold, release } = props
  const [current, setCurrent] = useState(initialThreadId || null)
  const [view, setView] = useState(initialThreadId ? 'thread' : 'home') // home | thread | new (narrow)
  const [panel, setPanel] = useState(null) // 'new' or null (wide)
  const [showSettled, setShowSettled] = useState(false)
  const [narrow, setNarrow] = useState(false)
  const root = useRef(null)
  const newRef = useRef(null)
  const prefetched = useRef(new Map()) // threadId -> timer

  // The shown thread is held by onShow; a prefetch hold on it is let go after.
  const handover = useRef(null)
  useEffect(() => {
    onShow(current)
    if (handover.current && handover.current === current) release(current)
    handover.current = null
  }, [current])

  useLayoutEffect(() => {
    const el = root.current
    const measure = () => setNarrow(el.clientWidth < NARROW_PX)
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  // Pointer-down on a row: subscribe now, so the first frame after the click has content (4.12).
  const onPrefetch = (id) => {
    if (id === current || prefetched.current.has(id)) return
    hold(id)
    prefetched.current.set(
      id,
      setTimeout(() => {
        prefetched.current.delete(id)
        release(id)
      }, PREFETCH_HOLD_MS),
    )
  }
  useEffect(
    () => () => {
      for (const [id, t] of prefetched.current) {
        clearTimeout(t)
        release(id)
      }
      prefetched.current.clear()
    },
    [],
  )

  const open = (id) => {
    setCurrent(id)
    setPanel(null)
    setView('thread')
    // A prefetch hold is handed over to the shown thread (onShow holds it too).
    const t = prefetched.current.get(id)
    if (t) {
      clearTimeout(t)
      prefetched.current.delete(id)
      if (id === current) release(id)
      else handover.current = id
    }
  }

  const openNew = () => {
    setPanel('new')
    setView('new')
  }
  const closeNew = () => {
    setPanel(null)
    setView(current ? 'thread' : 'home')
    // Focus returns to what opened it, or to the composer if that is gone (12 Part 5).
    requestAnimationFrame(() => {
      const back = newRef.current?.isConnected && newRef.current.offsetParent !== null ? newRef.current : root.current?.querySelector('[data-composer]')
      back?.focus({ preventScroll: true })
    })
  }

  // Seen: the shown thread, while the window is visible and focused.
  useEffect(() => {
    const mark = () => {
      if (!current || document.visibilityState !== 'visible' || !document.hasFocus()) return
      if (narrow && view !== 'thread') return
      const host = root.current?.closest('.chat-host')
      if (host && host.dataset.active === 'false') return
      const fromShell = store.selectShell().threads.find((t) => t.id === current)?.lastSeq
      const seq = Math.max(fromShell ?? 0, store.selectThreadState(current)?.seq ?? 0)
      unread.markSeen(current, seq)
    }
    mark()
    const offShell = store.subscribeShell(mark)
    const offThread = current ? store.subscribe(current, mark) : () => {}
    window.addEventListener('focus', mark)
    document.addEventListener('visibilitychange', mark)
    return () => {
      offShell()
      offThread()
      window.removeEventListener('focus', mark)
      document.removeEventListener('visibilitychange', mark)
    }
  }, [current, narrow, view])

  // The page's own sidebar navigates (chat/live.js, PageSidebar): this shell
  // shows the one chat, with a way back to the list on a phone.
  if (props.navOutside) {
    return (
      <div class="chat-shell" ref={root} data-nav="outside">
        {current ? (
          <div class="chat-main">
            <ChatThread
              key={current}
              store={store}
              threadId={current}
              loadItem={props.loadItem}
              loadHistory={props.loadHistory}
              socket={props.socket}
              outbox={props.outbox}
              drafts={props.drafts}
              requestsUi={props.requestsUi}
              connection={props.connection}
              session={props.session}
              onBack={narrow && props.onHome ? props.onHome : null}
              terminal={props.terminal ?? null}
              menu={props.menu ?? null}
              conductorCall={props.conductorCall ?? null}
              openThread={props.openThread ?? null}
            />
          </div>
        ) : null}
      </div>
    )
  }

  const shows = narrow ? view : panel === 'new' ? 'new' : 'thread'
  return (
    <div class="chat-shell" ref={root} data-narrow={narrow ? 'true' : undefined} data-view={narrow ? view : undefined}>
      {!narrow || view === 'home' ? (
        <Sidebar
          store={store}
          unread={unread}
          current={current}
          onOpen={(id) => (props.openThread && id !== current ? props.openThread(id) : open(id))}
          onPrefetch={onPrefetch}
          onNew={openNew}
          newRef={newRef}
          showSettled={showSettled}
          onToggleSettled={() => setShowSettled((v) => !v)}
        />
      ) : null}
      {shows === 'new' ? (
        <div class="chat-main">
          <NewThread
            store={store}
            socket={props.socket}
            onClose={closeNew}
            onCreated={(t) => {
              open(t.id)
              requestAnimationFrame(() => root.current?.querySelector('[data-composer]')?.focus({ preventScroll: true }))
            }}
          />
        </div>
      ) : shows === 'thread' && current ? (
        <div class="chat-main">
          <ChatThread
            key={current}
            store={store}
            threadId={current}
            loadItem={props.loadItem}
            loadHistory={props.loadHistory}
            socket={props.socket}
            outbox={props.outbox}
            drafts={props.drafts}
            requestsUi={props.requestsUi}
            connection={props.connection}
            session={props.session}
            terminal={props.terminal}
            conductorCall={props.conductorCall ?? null}
            openThread={(id) => (props.openThread && id !== current ? props.openThread(id) : open(id))}
            onBack={narrow ? () => setView('home') : null}
          />
        </div>
      ) : !narrow ? (
        <div class="chat-main chat-main-empty">
          <p class="chat-empty">Choose a thread, or start a new one.</p>
        </div>
      ) : null}
    </div>
  )
}
