// One chat thread: the header, the timeline (timeline/Timeline.jsx) and the
// composer (composer/Composer.jsx).
//
// Components take ids and read from the store. A row subscribes to its own
// entry and re-renders only when that entry's object changes; no handler kept
// in a long-lived place closes over a thread's item list. Every piece of
// thread content is rendered as a text node.

import { useEffect, useRef, useState } from 'preact/hooks'
import { threadTitle, statusLabel } from './rowText.js'
import { markVisibleAnimation } from './helpers/visibleAnimation.js'
import { Timeline, useThreadValue } from './timeline/Timeline.jsx'
import { Composer } from './composer/Composer.jsx'
import { installTooltips } from './helpers/tooltip.js'

const selectThread = (store, threadId) => store.selectThread(threadId)

/** The connection's phase: open, connecting, reconnecting or unreachable. */
export function useConnectionPhase(connection) {
  const [phase, setPhase] = useState(connection?.phase ?? 'open')
  useEffect(() => {
    if (!connection) return
    setPhase(connection.phase)
    return connection.subscribe(setPhase)
  }, [connection])
  return phase
}

function Header({ store, threadId, onBack, stale }) {
  const thread = useThreadValue(store, threadId, selectThread)
  const dot = useRef(null)
  useEffect(() => markVisibleAnimation(dot.current), [])
  return (
    <header class="chat-header">
      {onBack ? (
        <button type="button" class="chat-btn chat-back" onClick={onBack} aria-label="Back to chats">
          ‹ Chats
        </button>
      ) : null}
      <h2 class="chat-title">{threadTitle(thread)}</h2>
      {thread?.machine ? <span class="chat-machine">{thread.machine}</span> : null}
      <span class="chat-status" data-status={thread?.status ?? 'loading'} data-offline={thread?.offline ? 'true' : undefined}>
        <span class="chat-status-dot" ref={dot} aria-hidden="true" />
        <span class="chat-status-text">{statusLabel(thread)}</span>
        {stale ? <span class="chat-stale-mark">· not live</span> : null}
      </span>
    </header>
  )
}

/**
 * One chat thread: header and timeline, read from the store by id.
 * @param {{store: ReturnType<import('./store.js').createStore>, threadId: string}} props
 */
export function ChatThread({ store, threadId, loadItem, loadHistory, socket, outbox, drafts, requestsUi, connection = null, onBack = null }) {
  const phase = useConnectionPhase(connection)
  const stale = phase !== 'open'
  const root = useRef(null)
  useEffect(() => installTooltips(root.current), [])
  return (
    <section class="chat" data-thread-id={threadId} ref={root} data-stale={stale ? 'true' : undefined}>
      <Header store={store} threadId={threadId} onBack={onBack} stale={stale} />
      <Timeline key={threadId} store={store} threadId={threadId} loadItem={loadItem} loadHistory={loadHistory} outbox={outbox} requestsUi={requestsUi} drafts={drafts} phase={phase} />
      {socket ? <Composer key={`c:${threadId}`} store={store} threadId={threadId} socket={socket} outbox={outbox} drafts={drafts} requestsUi={requestsUi} /> : null}
    </section>
  )
}
