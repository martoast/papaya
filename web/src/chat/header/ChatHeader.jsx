// Chat header (T3 layout):
// - Desktop: breadcrumb "machine / thread title" (editable in place) with folder,
//   status indicator, and right-side action icons (Terminal + Overflow menu).
// - Phone (onBack / narrow): back chevron, stacked title + "machine · folder",
//   and right-side compact action pill (Terminal + Overflow menu).

import './header.css'
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { statusLabel } from '../rowText.js'
import { chatTitle } from '../sidebar/navModel.js'
import { markVisibleAnimation } from '../helpers/visibleAnimation.js'
import { useThreadValue } from '../timeline/Timeline.jsx'
import { displayMachine, machineMonogram, phoneSubtitle } from './header.js'
import { threadMachineName } from '../machineName.js'
import { connectionState } from './connectionState.js'
import { useDelayed } from '../timeline/bits.jsx'
import { PresenceIcon } from '../conductor/CallBar.jsx'
import { isConductor } from '../conductor/conductor.js'
import { ProjectChip } from '../projects/ProjectsUI.jsx'

const selectThread = (store, threadId) => store.selectThread(threadId)
const selectLoaded = (store, id) => store.selectThreadState(id) !== null
const selectSynced = (store, id) => !!(store.selectThreadState(id)?.synced || store.selectThreadState(id)?.closed)

function BackIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M15 18l-6-6 6-6" />
    </svg>
  )
}

function ActivityIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M3 12h4l3-7 4 14 3-7h4" />
    </svg>
  )
}

function TerminalIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <rect x="3" y="4" width="18" height="16" rx="3" />
      <path d="M7.5 10l3 2.5-3 2.5" />
      <path d="M12.5 15h4" />
    </svg>
  )
}

function MoreIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <circle cx="5.5" cy="12" r="1.6" />
      <circle cx="12" cy="12" r="1.6" />
      <circle cx="18.5" cy="12" r="1.6" />
    </svg>
  )
}

// The thread title, editable in place (thread.set name). Enter saves, Esc cancels.
function EditableTitle({ thread, threadId, socket }) {
  const [editing, setEditing] = useState(false)
  const [value, setValue] = useState('')
  const [error, setError] = useState('')
  const input = useRef(null)
  const done = useRef(false)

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

  const title = thread ? chatTitle(thread) : 'New chat'
  return (
    <>
      <h2 class="chat-title">
        <button type="button" class="chat-title-btn" onClick={socket ? start : undefined} aria-label={socket ? `Rename ${title}` : undefined} title={socket ? 'Rename' : undefined}>
          {title}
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

function OverflowMenu({ items }) {
  const [open, setOpen] = useState(false)
  const wrap = useRef(null)
  const trigger = useRef(null)
  const visible = items.filter((item) => item && !item.hidden)
  const hasDot = visible.some((item) => item.dot)

  // Attached before the paint: an Escape (or a tap outside) right after the
  // menu opens must reach it (neon-layout spec, flaky in CI: the menu stayed).
  useLayoutEffect(() => {
    if (!open) return
    const onPointerDown = (e) => {
      if (wrap.current && !wrap.current.contains(e.target)) setOpen(false)
    }
    const onKeyDown = (e) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        setOpen(false)
        trigger.current?.focus({ preventScroll: true })
      }
    }
    document.addEventListener('pointerdown', onPointerDown)
    document.addEventListener('keydown', onKeyDown, true)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown)
      document.removeEventListener('keydown', onKeyDown, true)
    }
  }, [open])

  if (!visible.length) return null

  const select = (item) => {
    setOpen(false)
    trigger.current?.focus({ preventScroll: true })
    item.onSelect?.()
  }

  return (
    <div class="chat-head-menu-wrap" ref={wrap}>
      <button
        ref={trigger}
        type="button"
        class="chat-head-icon-btn"
        aria-label="More options"
        aria-haspopup="menu"
        aria-expanded={open ? 'true' : 'false'}
        data-tip="More"
        onClick={() => setOpen((v) => !v)}
      >
        <MoreIcon />
        {hasDot ? <span class="chat-head-dot" aria-hidden="true" /> : null}
      </button>
      {open ? (
        <div class="chat-head-menu" role="menu" aria-label="Chat options">
          {visible.map((item) => (
            <button
              key={item.id}
              type="button"
              role="menuitem"
              class="chat-head-menu-item"
              disabled={item.disabled === true}
              onClick={() => select(item)}
            >
              <span class="chat-head-menu-label">
                {item.label}
                {item.dot ? <span class="chat-head-menu-dot" aria-hidden="true" /> : null}
              </span>
              {item.shortcut ? <kbd class="chat-head-menu-kbd">{item.shortcut}</kbd> : null}
            </button>
          ))}
        </div>
      ) : null}
    </div>
  )
}

export function ChatHeader({
  store,
  threadId,
  onBack = null,
  stale = false,
  phase = 'open',
  approval = null,
  session = null,
  socket = null,
  terminal = null,
  menu = [],
  conductorCall = null,
  activity = null,
}) {
  const thread = useThreadValue(store, threadId, selectThread)
  const loaded = useThreadValue(store, threadId, selectLoaded)
  const synced = useThreadValue(store, threadId, selectSynced)
  const [callActive, setCallActive] = useState(() => conductorCall?.isActive?.() === true)
  useEffect(() => {
    if (!conductorCall?.subscribe) return
    setCallActive(conductorCall.isActive?.() === true)
    return conductorCall.subscribe((st) => setCallActive(st?.active === true))
  }, [conductorCall])
  // The connection in one place: the subtitle on a phone, beside the status on desktop.
  const state = useDelayed(connectionState(phase, loaded, synced))
  const dot = useRef(null)
  useEffect(() => markVisibleAnimation(dot.current), [])

  // The machine's name from the hub (never its key).
  const machine = displayMachine(threadMachineName(thread))
  const monogram = machineMonogram(machine)
  const folder = thread?.cwd || ''
  const subtitle = phoneSubtitle(machine, thread?.cwd)
  const visibleMenu = Array.isArray(menu) ? menu.filter((item) => item && !item.hidden) : []
  const showCall = isConductor(thread) && Boolean(conductorCall)
  // The Conductor's activity (conductor/ActivityView.jsx), in place of its chat.
  const showActivity = isConductor(thread) && Boolean(activity)
  const hasActions = showCall || showActivity || Boolean(terminal) || visibleMenu.length > 0

  return (
    <header class="chat-header" data-phone={onBack ? 'true' : undefined}>
      {onBack ? (
        <button type="button" class="chat-btn chat-back" onClick={onBack} aria-label="Back to chats">
          <BackIcon />
          <span class="chat-sr">Chats</span>
        </button>
      ) : null}

      <div class="chat-head-ident">
        <div class="chat-head-crumb">
          {machine ? (
            <span class="chat-head-machine-group">
              {monogram ? (
                <span class="chat-head-badge" aria-hidden="true">
                  {monogram}
                </span>
              ) : null}
              <span class="chat-machine">{machine}</span>
              <span class="chat-head-sep" aria-hidden="true">
                /
              </span>
            </span>
          ) : null}
          <ProjectChip projectId={thread?.projectId || ''} lead={thread?.projectLead === true} />
          <EditableTitle thread={thread} threadId={threadId} socket={socket} />
        </div>

        {folder ? (
          <span class="chat-folder" title={`Folder: ${thread.cwd}. Another folder: start another chat.`}>
            {folder}
          </span>
        ) : null}

        {state || subtitle ? (
          <span class="chat-head-sub" data-state={state ? 'true' : undefined} title={state ? undefined : thread?.cwd || machine} role={state ? 'status' : undefined}>
            {state || subtitle}
          </span>
        ) : null}
      </div>

      <span class="chat-status" data-status={thread?.status ?? 'loading'} data-offline={thread?.offline ? 'true' : undefined}>
        <span class="chat-status-dot" ref={dot} aria-hidden="true" />
        <span class="chat-status-text">{statusLabel(thread)}</span>
        {state ? <span class="chat-stale-mark">· {state}</span> : null}
      </span>

      {hasActions ? (
        <div class="chat-head-actions">
          {showCall ? (
            <button
              type="button"
              class="chat-head-call-btn"
              data-active={callActive ? 'true' : undefined}
              aria-label={callActive ? 'End voice session' : 'Talk to Conductor'}
              onClick={() => (callActive ? conductorCall.onHangUp?.() : conductorCall.onCall?.())}
            >
              <PresenceIcon size={14} />
              <span>{callActive ? 'Done' : 'Talk'}</span>
            </button>
          ) : null}
          {showActivity ? (
            <button
              type="button"
              class="chat-head-icon-btn chat-head-activity-btn"
              aria-label={activity.open ? 'Back to the chat' : 'Activity'}
              aria-pressed={activity.open ? 'true' : 'false'}
              data-active={activity.open ? 'true' : undefined}
              data-tip={activity.open ? 'Back to the chat' : 'Activity: what the Conductor noticed and did'}
              onClick={activity.onToggle}
            >
              <ActivityIcon />
            </button>
          ) : null}
          {terminal ? (
            <button
              type="button"
              class="chat-head-icon-btn chat-head-term-btn"
              aria-label={terminal.open ? 'Hide terminal' : 'Open terminal'}
              aria-pressed={terminal.open ? 'true' : 'false'}
              data-active={terminal.open ? 'true' : undefined}
              data-tip={terminal.open ? 'Hide terminal' : 'Open terminal'}
              onClick={terminal.onToggle}
            >
              <TerminalIcon />
            </button>
          ) : null}
          <OverflowMenu items={visibleMenu} />
        </div>
      ) : null}
    </header>
  )
}
