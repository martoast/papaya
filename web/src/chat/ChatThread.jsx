// One chat thread: the header, the timeline (timeline/Timeline.jsx) and the
// composer (composer/Composer.jsx).
//
// Components take ids and read from the store. A row subscribes to its own
// entry and re-renders only when that entry's object changes; no handler kept
// in a long-lived place closes over a thread's item list. Every piece of
// thread content is rendered as a text node.

import { useEffect, useRef, useState } from 'preact/hooks'
import { Timeline, useThreadValue } from './timeline/Timeline.jsx'
import { Composer } from './composer/Composer.jsx'
import { ChatHeader } from './header/ChatHeader.jsx'
import { BackgroundWork } from './background/BackgroundWork.jsx'
import { installTooltips } from './helpers/tooltip.js'
import { createAnnouncer } from './helpers/announce.js'
import { isConductor } from './conductor/conductor.js'
import { ActivityView } from './conductor/ActivityView.jsx'
import { GoalBar } from './goal/GoalBar.jsx'
import { goalMenuLabel, goalOf } from './goal/goal.js'
import { MoveToProject, useProjects } from './projects/ProjectsUI.jsx'
import { useShareSheet } from './shared/SharedUI.jsx'
import { leadItems, projectsStore, swapLead } from './projects/projects.js'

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
      attachments: socket?.can?.('attachments') === true,
      // Where this device stands on approving; null until a hello says.
      approval,
      approveHere: approval === 'here',
      models: socket?.models?.() ?? [],
      // Discovered per-machine providers and their models (hello + providers frames).
      providers: Array.isArray(raw.providers) ? raw.providers : null,
      // Every account's usage limits (hello + usage frames; admins only).
      usage: raw.usage && typeof raw.usage === 'object' ? raw.usage : null,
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

/**
 * One chat thread: header, timeline and composer, read from the store by id.
 * @param {{store: ReturnType<import('./store.js').createStore>, threadId: string}} props
 */
export function ChatThread({
  store,
  threadId,
  loadItem,
  loadHistory,
  socket,
  outbox,
  drafts,
  requestsUi,
  connection = null,
  session = null,
  onBack = null,
  terminal = null,
  menu = [],
  onVoice = null,
  conductorCall = null,
  openThread = null,
}) {
  // The Conductor's chat can show its activity in place of the conversation.
  const [showActivity, setShowActivity] = useState(false)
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

  // The chat's goal: the bar above the composer, and the header menu's entry
  // that opens its editor (goal/GoalBar.jsx).
  const [goalEditing, setGoalEditing] = useState(false)
  useEffect(() => setGoalEditing(false), [threadId])
  const goal = goalOf(thread)
  const canGoal = Boolean(socket && thread && !isConductor(thread))
  const goalMenu = canGoal ? [{ id: 'goal', label: goalMenuLabel(goal), onSelect: () => setGoalEditing(true) }] : []
  // Its project, from the same header menu (Alex: on the phone the chat's
  // menu is where he looks for it).
  const projects = useProjects()
  const [moving, setMoving] = useState(false)
  useEffect(() => setMoving(false), [threadId])
  const projectMenu = canGoal ? [{ id: 'project', label: thread?.projectId ? 'Move to another project…' : 'Move to project…', onSelect: () => setMoving(true) }] : []
  // The project's lead, from here too: make this chat the lead (the one
  // before stops first), or stop being it. A refusal shows by the composer.
  const [leadError, setLeadError] = useState('')
  useEffect(() => setLeadError(''), [threadId])
  const setLead = (id, lead) =>
    socket.send({ type: 'thread.set', threadId: id, projectLead: lead }).catch((err) => {
      throw { words: `Could not ${lead ? 'make it the lead' : 'stop it being the lead'}: ${err?.ack?.error || err?.message || err?.code || 'no answer'}` }
    })
  const leadMenu = canGoal
    ? leadItems(thread).map((it) => ({
        id: it.id,
        label: it.label,
        onSelect: () => {
          setLeadError('')
          const before = projects.find((p) => p.id === thread.projectId)?.leadId || ''
          const chats = before && before !== thread.id ? [{ id: before, projectId: thread.projectId, projectLead: true }] : []
          const run = it.id === 'lead' ? swapLead(thread.id, thread.projectId, chats, setLead) : setLead(thread.id, false)
          Promise.resolve(run)
            .then(() => projectsStore().reload())
            .catch((err) => setLeadError(String(err?.words || 'That did not work.')))
        },
      }))
    : []
  // Share it with a person on a linked Papaya (shared/; Alex: "like Google Drive").
  const share = useShareSheet()
  const shareMenu = canGoal ? [{ id: 'share', label: 'Share…', onSelect: () => share.shareChat(thread.id, thread.name || thread.title) }] : []
  const headerMenu = [...goalMenu, ...projectMenu, ...leadMenu, ...shareMenu, ...(Array.isArray(menu) ? menu : [])]
  const moveSheet =
    moving && thread ? (
      <MoveToProject
        row={{ id: thread.id, title: thread.name || thread.title || 'this chat', projectId: thread.projectId || '' }}
        projects={projects}
        onMove={(projectId) => socket.send({ type: 'thread.set', threadId: thread.id, projectId })}
        onCreate={(p) => projectsStore().save(p)}
        onLead={() => setLead(thread.id, true)}
        onClose={() => setMoving(false)}
      />
    ) : null

  return (
    <section class="chat" data-thread-id={threadId} ref={root} data-stale={stale ? 'true' : undefined}>
      {moveSheet}
      {share.sheet}
      <div class="chat-sr" aria-live="polite" ref={regionA} />
      <div class="chat-sr" aria-live="polite" ref={regionB} />
      <ChatHeader
        store={store}
        threadId={threadId}
        onBack={onBack}
        stale={stale}
        phase={phase}
        approval={caps.approval}
        session={session}
        socket={socket}
        terminal={terminal}
        menu={headerMenu}
        conductorCall={conductorCall}
        activity={isConductor(thread) ? { open: showActivity, onToggle: () => setShowActivity((v) => !v) } : null}
      />
      {showActivity && isConductor(thread) ? (
        <ActivityView openThread={openThread} />
      ) : (
        <>
          <Timeline key={threadId} store={store} threadId={threadId} loadItem={loadItem} loadHistory={loadHistory} outbox={outbox} requestsUi={requestsUi} drafts={drafts} phase={phase} caps={caps} session={session} />
          {leadError ? (
            <p class="chat-lead-error project-error" role="alert">
              {leadError}
            </p>
          ) : null}
          {canGoal || goal ? (
            <GoalBar key={`goal:${threadId}`} thread={thread} socket={canGoal ? socket : null} editing={goalEditing} onEditing={setGoalEditing} phone={Boolean(onBack)} />
          ) : null}
          {thread ? <BackgroundWork key={`bg:${threadId}`} thread={thread} socket={socket} /> : null}
          {socket ? <Composer key={`c:${threadId}`} store={store} threadId={threadId} socket={socket} outbox={outbox} drafts={drafts} requestsUi={requestsUi} announce={announce} caps={caps} session={session} onVoice={onVoice} /> : null}
        </>
      )}
    </section>
  )
}
