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
import { createAnnouncer } from './helpers/announce.js'
import { ApprovalGate } from './requests/ApprovalGate.jsx'

const selectThread = (store, threadId) => store.selectThread(threadId)

/** This connection's capabilities from the hub's hello (all false until it arrives). */
export function useCapabilities(socket) {
  const APPROVAL = new Set(['here', 'confirm', 'enrol', 'other_device', 'paused'])
  const read = () => {
    const raw = socket?.capabilities?.() ?? {}
    const approval = APPROVAL.has(raw.approval) ? raw.approval : raw.approveHere === true ? 'here' : null
    return {
      commandStatus: socket?.can?.('commandStatus') === true,
      planMode: socket?.can?.('planMode') === true,
      // Where this device stands on approving; null until a hello says.
      approval,
      approveHere: approval === 'here',
      models: socket?.models?.() ?? [],
    }
  }
  const [caps, setCaps] = useState(read)
  useEffect(() => {
    if (!socket?.watchCapabilities) return
    setCaps(read())
    return socket.watchCapabilities(() => setCaps(read()))
  }, [socket])
  return caps
}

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

// A thread's machine is its verified identity key (node:…), which says
// nothing to a person: shown only when it is a name.
const machineName = (m) => (m && !String(m).startsWith('node:') ? m : '')

// The name, renamed in place (thread.set name). Enter saves, Esc cancels.
function Title({ thread, threadId, socket }) {
  const [editing, setEditing] = useState(false)
  const [value, setValue] = useState('')
  const [error, setError] = useState('')
  const input = useRef(null)
  const done = useRef(false) // Enter or Esc ended the edit: the blur that follows does nothing
  useEffect(() => {
    if (editing) input.current?.select()
  }, [editing])
  const start = () => {
    done.current = false
    setValue(thread?.name || '')
    setError('')
    setEditing(true)
  }
  const save = () => {
    if (done.current) return
    done.current = true
    const name = value.trim()
    setEditing(false)
    if (!socket || name === (thread?.name || '')) return
    socket.send({ type: 'thread.set', threadId, name }).catch((err) => setError(`Could not rename: ${err?.ack?.error || err?.message || err?.code}`))
  }
  if (editing) {
    return (
      <input
        ref={input}
        class="chat-title-edit"
        aria-label="Chat name"
        value={value}
        maxLength={64}
        onInput={(e) => setValue(e.currentTarget.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault()
            save()
          } else if (e.key === 'Escape') {
            e.preventDefault()
            e.stopPropagation()
            done.current = true
            setEditing(false)
          }
        }}
        onBlur={save}
      />
    )
  }
  return (
    <>
      <h2 class="chat-title">
        <button type="button" class="chat-title-btn" onClick={socket ? start : undefined} aria-label={socket ? `Rename ${threadTitle(thread)}` : undefined} title={socket ? 'Rename' : undefined}>
          {threadTitle(thread)}
        </button>
      </h2>
      {error ? (
        <span class="chat-title-error" role="alert">
          {error}
        </span>
      ) : null}
    </>
  )
}

function Header({ store, threadId, onBack, stale, approval, session, socket }) {
  const thread = useThreadValue(store, threadId, selectThread)
  const dot = useRef(null)
  useEffect(() => markVisibleAnimation(dot.current), [])
  const machine = machineName(thread?.machine)
  return (
    <header class="chat-header">
      {onBack ? (
        <button type="button" class="chat-btn chat-back" onClick={onBack} aria-label="Back to chats">
          ‹ Chats
        </button>
      ) : null}
      <Title thread={thread} threadId={threadId} socket={socket} />
      {machine ? <span class="chat-machine">{machine}</span> : null}
      {thread?.cwd ? (
        <span class="chat-folder" title={`Folder: ${thread.cwd}. Another folder: start another chat.`}>
          {thread.cwd}
        </span>
      ) : null}
      <span class="chat-status" data-status={thread?.status ?? 'loading'} data-offline={thread?.offline ? 'true' : undefined}>
        <span class="chat-status-dot" ref={dot} aria-hidden="true" />
        <span class="chat-status-text">{statusLabel(thread)}</span>
        {stale ? <span class="chat-stale-mark">· not live</span> : null}
      </span>
      {approval === 'confirm' || approval === 'enrol' ? <ApprovalGate approval={approval} session={session} compact /> : null}
    </header>
  )
}

/**
 * One chat thread: header and timeline, read from the store by id.
 * @param {{store: ReturnType<import('./store.js').createStore>, threadId: string}} props
 */
export function ChatThread({ store, threadId, loadItem, loadHistory, socket, outbox, drafts, requestsUi, connection = null, session = null, onBack = null }) {
  const phase = useConnectionPhase(connection)
  const caps = useCapabilities(socket)
  const stale = phase !== 'open'
  const root = useRef(null)
  useEffect(() => installTooltips(root.current), [])

  // Screen-reader announcements for state changes (14.11).
  const regionA = useRef(null)
  const regionB = useRef(null)
  const announcer = useRef(null)
  useEffect(() => {
    const a = createAnnouncer({ regions: [regionA.current, regionB.current] })
    announcer.current = a
    const moved = () => a.focusMoved()
    document.addEventListener('focusin', moved)
    return () => {
      document.removeEventListener('focusin', moved)
      a.dispose()
    }
  }, [])
  const announce = useRef((text, kind) => announcer.current?.announce(text, kind)).current

  // The connection, in words.
  const lastPhase = useRef(phase)
  useEffect(() => {
    const before = lastPhase.current
    lastPhase.current = phase
    if (phase === before) return
    if (phase === 'reconnecting') announce('Reconnecting', 'connection')
    else if (phase === 'unreachable') announce('Papaya is not reachable', 'connection')
    else if (phase === 'open' && before !== 'connecting') announce('Connected again', 'connection')
  }, [phase])

  // The thread's state, in words (what needs the person is an alert where it is drawn).
  const thread = useThreadValue(store, threadId, selectThread)
  const lastStatus = useRef(thread?.status)
  useEffect(() => {
    const before = lastStatus.current
    const now = thread?.status
    lastStatus.current = now
    if (!before || !now || before === now) return
    const words = {
      running: before === 'starting' ? null : 'Working',
      stopping: 'Stopping',
      idle: before === 'stopping' ? 'Stopped' : 'Finished',
      failed: 'Failed',
      limited: 'Usage limit reached',
    }[now]
    if (words) announce(words, 'status')
  }, [thread?.status])

  return (
    <section class="chat" data-thread-id={threadId} ref={root} data-stale={stale ? 'true' : undefined}>
      <div class="chat-sr" aria-live="polite" ref={regionA} />
      <div class="chat-sr" aria-live="polite" ref={regionB} />
      <Header store={store} threadId={threadId} onBack={onBack} stale={stale} approval={caps.approval} session={session} socket={socket} />
      <Timeline key={threadId} store={store} threadId={threadId} loadItem={loadItem} loadHistory={loadHistory} outbox={outbox} requestsUi={requestsUi} drafts={drafts} phase={phase} caps={caps} session={session} />
      {socket ? <Composer key={`c:${threadId}`} store={store} threadId={threadId} socket={socket} outbox={outbox} drafts={drafts} requestsUi={requestsUi} announce={announce} caps={caps} session={session} /> : null}
    </section>
  )
}
