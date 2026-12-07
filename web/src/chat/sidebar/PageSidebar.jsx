// The page's sidebar with chat on: the only navigation (the owner's ruling),
// laid out as T3's (docs/chat/17-layout.md 17.2-17.3). Top to bottom:
//   - the header (52 px, shared with the main header's height): the toggle
//     and the app's name;
//   - the search row: a 32 px search field and a 28 px New chat button;
//   - the list, the only part that scrolls: card rows of three lines
//     (navModel.js); at the bottom, shelves: Terminals (the page's terminal
//     sessions, open), Working and Settled (collapsed);
//   - the footer: 32 px buttons for the page's controls (the old top bar's).
// Choosing a row shows it in the main area. On a phone the sidebar is the
// home screen; a chat or terminal opens full screen with a way back.

import { useEffect, useReducer, useRef, useState } from 'preact/hooks'
import { buildNav, elapsed } from './navModel.js'
import { RowActions } from './RowActions.jsx'
import { findConductor, voiceStateLabel } from '../conductor/conductor.js'
import { PresenceIcon } from '../conductor/CallBar.jsx'

export function useShell(store) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribeShell(bump), [store])
  return store.selectShell()
}

export function useTick(ms) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => {
    const t = setInterval(bump, ms)
    return () => clearInterval(t)
  }, [ms])
}

export function useUnread(unread) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => unread?.subscribe(bump), [unread])
}

// Shelves remember whether they are open, in this browser.
function useShelf(key, initial) {
  const [open, setOpen] = useState(() => {
    try {
      const v = globalThis.localStorage?.getItem(`papaya.nav.${key}`)
      return v === null || v === undefined ? initial : v === '1'
    } catch {
      return initial
    }
  })
  const toggle = () =>
    setOpen((o) => {
      try {
        globalThis.localStorage?.setItem(`papaya.nav.${key}`, o ? '0' : '1')
      } catch {
        // kept for this page only
      }
      return !o
    })
  return [open, toggle]
}

export const KIND = { claude: '✳', codex: '◎' }

// The status icons (16 px, 17.3): one shape per status, coloured by it.
const svg = (children) => (
  <svg class="nav-status-icon" viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    {children}
  </svg>
)
export const STATUS_ICON = {
  connecting: svg(<path d="M6 2v3M10 2v3M4.5 5h7v2.5a3.5 3.5 0 0 1-7 0zM8 11v3" />),
  reconnecting: svg(<path d="M6 2v3M10 2v3M4.5 5h7v2.5a3.5 3.5 0 0 1-7 0zM8 11v3" />),
  offline: svg(<path d="M6 2v3M10 2v3M4.5 5h7v2.5a3.5 3.5 0 0 1-7 0zM8 11v3M2 2l12 12" />),
  approval: svg(<path d="M8 1.8 13 4v4c0 3-2.2 5.3-5 6.2C5.2 13.3 3 11 3 8V4zM6.5 6.3a1.5 1.5 0 1 1 1.5 1.5v1M8 11h0" />),
  answer: svg(<path d="M2.5 13.5 3.6 10.6A5.5 5.5 0 1 1 5.4 12.4zM6.5 6.3a1.5 1.5 0 1 1 1.5 1.5v.7M8 10.5h0" />),
  setup: svg(<circle cx="8" cy="8" r="5.5" stroke-dasharray="2.2 2.2" />),
  working: svg(<circle cx="8" cy="8" r="5.5" stroke-dasharray="2.2 2.2" />),
  limited: svg(<path d="M8 2.5a5.5 5.5 0 1 0 0 11 5.5 5.5 0 0 0 0-11M8 5.5v3M8 10.5h0" />),
  failed: svg(<path d="M8 2.5a5.5 5.5 0 1 0 0 11 5.5 5.5 0 0 0 0-11M8 5.5v3M8 10.5h0" />),
  unread: svg(<path d="M8 2.5a5.5 5.5 0 1 0 0 11 5.5 5.5 0 0 0 0-11M5.5 8l1.8 1.8 3.2-3.6" />),
  deleting: svg(<path d="M3 4.5h10M6.5 4.5V3h3v1.5M4.5 4.5l.7 8.5h5.6l.7-8.5" />),
}

function StatusSlot({ row, now }) {
  if (!row.word) return <span class="nav-time">{row.age}</span>
  return (
    <span class="nav-status" data-status={row.status} title={row.tip || undefined}>
      {STATUS_ICON[row.status] ?? null}
      <span class="nav-status-word">{row.word}</span>
      {row.note ? <span class="nav-status-note" data-pending={row.pending || undefined}>· {row.note}</span> : null}
      {row.since ? <span class="nav-elapsed">{elapsed(now - row.since)}</span> : null}
    </span>
  )
}

export const BASE_TITLE = typeof document !== 'undefined' ? document.title || 'Papaya' : 'Papaya'

export function useConnectionPhase(connection) {
  const [phase, setPhase] = useState(connection?.phase ?? 'open')
  useEffect(() => {
    if (!connection) return
    setPhase(connection.phase)
    return connection.subscribe(setPhase)
  }, [connection])
  return phase
}

const Icon = {
  toggle: (
    <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <rect x="2" y="2.5" width="12" height="11" rx="2" />
      <path d="M6 2.5v11" />
    </svg>
  ),
  search: (
    <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <circle cx="7" cy="7" r="4.5" />
      <path d="m10.5 10.5 3 3" />
    </svg>
  ),
  pen: (
    <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <path d="M8 2.5H3.5a1 1 0 0 0-1 1v9a1 1 0 0 0 1 1h9a1 1 0 0 0 1-1V8" />
      <path d="m12 2 2 2-6 6H6V8z" />
    </svg>
  ),
  machine: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <rect x="2" y="3" width="12" height="8" rx="1.5" />
      <path d="M6 13.5h4M8 11v2.5" />
    </svg>
  ),
  terminal: (
    <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <rect x="1.5" y="2.5" width="13" height="11" rx="2" />
      <path d="m4.5 6 2 2-2 2M8 10h3.5" />
    </svg>
  ),
}

const DELETE_TEXT = 'Delete this chat? Its history is removed. Files the agent wrote stay.'

// The actions of a chat row (as T3's menu, 17.3): Terminal, Rename, Settle or
// Unsettle, Mark unread, Delete; swipe: Settle and Delete.
// Delete only when the hub has deleting on (act.del is null otherwise): no
// menu item, no swipe button, no Delete key.
function chatActions(row, act) {
  const settle = row.settled ? { id: 'unsettle', label: 'Unsettle', onSelect: () => act.unsettle(row) } : { id: 'settle', label: 'Settle', onSelect: () => act.settle(row) }
  const del = act.del ? { id: 'delete', label: 'Delete', danger: true, onSelect: () => act.del(row) } : null
  return {
    items: [
      ...(act.terminal ? [{ id: 'terminal', label: 'Terminal', onSelect: () => act.terminal(row) }] : []),
      { id: 'rename', label: 'Rename', onSelect: () => {} },
      settle,
      { id: 'unread', label: 'Mark unread', onSelect: () => act.markUnread(row) },
      ...(del ? [del] : []),
    ],
    swipe: del ? [settle, del] : [settle],
    rename: { value: row.name || '', onSave: (name) => act.rename(row, name) },
    confirm: del ? { text: DELETE_TEXT, action: 'Delete', onConfirm: () => act.del(row) } : null,
  }
}

// A chat being deleted (the hub answered 202): muted, not openable, no actions.
function DeletingRow({ row, slim = false }) {
  return (
    <li class="nav-li">
      <div class={slim ? 'nav-slim' : 'nav-card'} data-status="deleting" data-recede="true" aria-disabled="true" title={row.tip}>
        {slim ? (
          <>
            <span class="nav-slim-title">{row.title}</span>
            <StatusSlot row={row} now={0} />
          </>
        ) : (
          <>
            <span class="nav-line nav-line-1">
              <span class="nav-project">
                <span class="nav-project-name">{row.project}</span>
              </span>
            </span>
            <span class="nav-line nav-title">{row.title}</span>
            <span class="nav-line nav-line-3">
              <StatusSlot row={row} now={0} />
            </span>
          </>
        )}
      </div>
    </li>
  )
}

// Loading on intent (T3 useThreadIntentPrefetch): a hover that rests 150 ms,
// or a press, starts the thread's load before it opens.
const HOVER_PREFETCH_MS = 150
function intent(row, act, rowProps) {
  let timer = 0
  return {
    ...rowProps,
    onPointerEnter: (e) => {
      if (e.pointerType !== 'mouse') return
      clearTimeout(timer)
      timer = setTimeout(() => act.prefetch?.(row), HOVER_PREFETCH_MS)
    },
    onPointerLeave: () => clearTimeout(timer),
    onPointerDown: (e) => {
      clearTimeout(timer)
      act.prefetch?.(row)
      rowProps.onPointerDown?.(e)
    },
  }
}

function ChatRow({ row, selected, onOpen, now, act }) {
  if (row.deleting) return <DeletingRow row={row} />
  const a = chatActions(row, act)
  return (
    <RowActions label={row.title} {...a}>
      {(rowProps) => (
        <button
          type="button"
          class="nav-card"
          data-status={row.status}
          title={row.tip || undefined}
          aria-label={row.spoken || undefined}
          data-recede={row.recede && !selected ? 'true' : undefined}
          data-dim={row.dim && !selected ? 'true' : undefined}
          aria-current={selected ? 'page' : undefined}
          onClick={() => onOpen(row.id)}
          {...intent(row, act, rowProps)}
        >
          <span class="nav-line nav-line-1">
            <span class="nav-project">
              {row.badge ? (
                <span class="nav-badge" aria-hidden="true">
                  {row.badge}
                </span>
              ) : null}
              <span class="nav-project-name">{row.project}</span>
            </span>
            <StatusSlot row={row} now={now} />
          </span>
          <span class="nav-line nav-title">{row.title}</span>
          <span class="nav-line nav-line-3">
            <span class="nav-machine">
              {row.machine ? Icon.machine : null}
              {row.machine}
            </span>
            <span class="nav-kind" title={row.kind}>
              {KIND[row.kind] ?? '•'}
            </span>
          </span>
        </button>
      )}
    </RowActions>
  )
}

function SlimRow({ row, selected, onOpen, act }) {
  if (row.deleting) return <DeletingRow row={row} slim />
  const a = chatActions(row, act)
  return (
    <RowActions label={row.title} {...a}>
      {(rowProps) => (
        <button type="button" class="nav-slim" aria-current={selected ? 'page' : undefined} onClick={() => onOpen(row.id)} {...rowProps}>
          {row.badge ? (
            <span class="nav-badge nav-badge-slim" aria-hidden="true">
              {row.badge}
            </span>
          ) : (
            <span class="nav-badge-slim nav-badge-none" aria-hidden="true" />
          )}
          <span class="nav-slim-title">{row.title}</span>
          <StatusSlot row={row} now={Date.now()} />
        </button>
      )}
    </RowActions>
  )
}

function TerminalRow({ term, selected, onOpen, onClose, onRename, onMoveToChat }) {
  const label = term.name || term.host
  const close = { id: 'close', label: 'Close', danger: true, onSelect: () => onClose(term.id) }
  const items = [
    ...(onMoveToChat ? [{ id: 'move-to-chat', label: 'Move to chat', onSelect: () => onMoveToChat(term) }] : []),
    { id: 'rename', label: 'Rename', onSelect: () => {} },
    close,
  ]
  return (
    <RowActions
      label={label}
      items={items}
      swipe={[close]}
      rename={onRename ? { value: term.name || '', onSave: (name) => onRename(term.id, name) } : null}
      onDeleteKey={() => onClose(term.id)}
    >
      {(rowProps) => (
        <button type="button" class="nav-slim" data-state={term.state} aria-current={selected ? 'page' : undefined} onClick={() => onOpen(term.id)} {...rowProps}>
          <span class="nav-term-icon" aria-hidden="true">
            {Icon.terminal}
          </span>
          <span class="nav-slim-title">{label}</span>
          {term.attention ? <span class="nav-attention" aria-label="needs you" /> : <span class="nav-time">{term.host}</span>}
        </button>
      )}
    </RowActions>
  )
}

function Shelf({ id, label, count, open, onToggle, children }) {
  return (
    <section class="nav-shelf" data-shelf={id}>
      <button type="button" class="nav-shelf-head" aria-expanded={open ? 'true' : 'false'} onClick={onToggle}>
        <span>{label}</span>
        <span class="nav-shelf-count">{count}</span>
        <span class="nav-chevron" aria-hidden="true">
          {open ? '⌄' : '›'}
        </span>
      </button>
      {open ? <ul class="nav-list">{children}</ul> : null}
    </section>
  )
}

/**
 * @param {{store: object, unread?: object, getSelected: () => string, onOpen: (threadId: string) => void, onNew: () => void,
 *   terminals: () => Array<{id: string, name: string, host: string, state: string, attention: boolean}>,
 *   onOpenTerminal: (id: string) => void, onCloseTerminal: (id: string) => void,
 *   machineName: (thread: object) => string, menu: () => Array<{id: string, label: string, onSelect: () => void, hidden?: boolean, dot?: boolean}>,
 *   onToggle?: () => void, actions?: object}} props  actions: rename, settle, unsettle, markUnread, del,
 *   terminal (open a chat's terminal), renameTerminal, newTerminal; each async, rejecting with words
 */
export function PageSidebar({ store, unread = null, getSelected, onOpen, onNew, terminals, onOpenTerminal, onCloseTerminal, machineName, menu, onToggle, connection = null, approval = () => 'here', actions = {}, conductor = null }) {
  const shell = useShell(store)
  useUnread(unread)
  const phase = useConnectionPhase(connection)
  // The first shell ever seen marks everything read (unread.js).
  useEffect(() => {
    if (shell.seq !== null) unread?.adopt(shell.threads)
  }, [shell])
  useTick(1000) // the terminals' states and the ages
  const selected = getSelected()
  // The chat shown has its attention seen.
  useEffect(() => {
    const t = shell.threads.find((x) => x.id === selected)
    if (t?.attention) unread?.seeAttention(t)
  }, [shell, selected])
  const [query, setQuery] = useState('')
  const [termsOpen, toggleTerms] = useShelf('terminals', true)
  const [workingOpen, toggleWorking] = useShelf('working', true)
  const [settledOpen, toggleSettled] = useShelf('settled', false)
  // One line above the foot: what an action did (with Undo for a settle), or why it could not.
  const [notice, setNotice] = useState(null) // {text, undo?}
  const noticeTimer = useRef(null)
  const say = (text, undo = null) => {
    clearTimeout(noticeTimer.current)
    setNotice({ text, undo })
    noticeTimer.current = setTimeout(() => setNotice(null), undo ? 5000 : 8000)
  }
  useEffect(() => () => clearTimeout(noticeTimer.current), [])
  const tried = (p, ok) => Promise.resolve(p).then(ok, (err) => say(String(err?.words || err?.message || err || 'That did not work.')))
  const act = {
    rename: (row, name) => tried(actions.rename?.(row.id, name)),
    settle: (row) => tried(actions.settle?.(row.id), () => say(`Settled “${row.title}”.`, () => tried(actions.unsettle?.(row.id), () => setNotice(null)))),
    unsettle: (row) => tried(actions.unsettle?.(row.id)),
    markUnread: (row) => actions.markUnread?.(row.id),
    del: actions.canDelete?.() === true ? (row) => tried(actions.del?.(row.id), (r) => say(r?.pending ? `Deleting “${row.title}”${r.machine ? ` · waiting for ${r.machine}` : ''}.` : `Deleted “${row.title}”.`)) : null,
    terminal: actions.terminal ? (row) => actions.terminal(row.id) : null,
    prefetch: (row) => actions.prefetch?.(row.id),
  }
  const now = Date.now()
  const deleting = (t) => !!actions.isDeleting?.(t.id)
  const nav = buildNav(shell, {
    deleting,
    isUnread: (t) => unread?.isUnread(t) ?? false,
    hasNew: (t) => unread?.hasNew(t) ?? false,
    attentionSeen: (t) => unread?.attentionSeen(t) ?? false,
    machineName,
    query: '',
    selected,
    connection: phase,
    approval: approval() || 'here',
    now,
  })
  // How many chats need the person, in the page's title: "(2) Papaya".
  useEffect(() => {
    document.title = nav.needsYou ? `(${nav.needsYou}) ${BASE_TITLE}` : BASE_TITLE
  }, [nav.needsYou])
  const shown = query ? buildNav(shell, { deleting, isUnread: (t) => unread?.isUnread(t) ?? false, hasNew: (t) => unread?.hasNew(t) ?? false, attentionSeen: (t) => unread?.attentionSeen(t) ?? false, machineName, query, selected, connection: phase, approval: approval() || 'here', now }) : nav
  const conductorThread = findConductor(shell.threads)
  const regularRows = conductorThread ? shown.rows.filter((r) => r.id !== conductorThread.id) : shown.rows
  const workingRows = conductorThread ? shown.working.filter((r) => r.id !== conductorThread.id) : shown.working
  const showConductor = Boolean(conductor) && (!query || (conductorThread?.name || 'Conductor').toLowerCase().includes(query.trim().toLowerCase()))
  const terms = terminals().filter((t) => !query || `${t.name} ${t.host}`.toLowerCase().includes(query.trim().toLowerCase()))
  const items = menu().filter((m) => !m.hidden)
  const empty = shell.seq !== null && !regularRows.length && !shown.working.length && !shown.settled.length && !terms.length
  return (
    <nav class="nav" aria-label="Chats">
      <div class="nav-head">
        {onToggle ? (
          <button type="button" class="nav-icon nav-toggle" aria-label="Hide the sidebar" title="Hide the sidebar (Ctrl+B)" onClick={onToggle}>
            {Icon.toggle}
          </button>
        ) : null}
        <span class="nav-app">Papaya</span>
      </div>
      <div class="nav-search-row">
        <label class="nav-search">
          {Icon.search}
          <input type="search" placeholder="Search" aria-label="Search chats" value={query} onInput={(e) => setQuery(e.currentTarget.value)} onKeyDown={(e) => e.key === 'Escape' && setQuery('')} />
        </label>
        <button type="button" class="nav-icon nav-new" aria-label="New chat" title="New chat" onClick={onNew}>
          {Icon.pen}
        </button>
      </div>
      <div class="nav-scroll">
        {showConductor ? (
          <div
            class="cond-pin"
            data-conductor="true"
            data-selected={conductorThread && conductorThread.id === selected ? 'true' : undefined}
            data-active={conductor.active ? 'true' : undefined}
            data-listening={!conductor.active && conductor.wake?.on && conductor.wake.state === 'listening' ? 'true' : undefined}
          >
            <button
              type="button"
              class="cond-pin-open"
              onClick={() => (conductorThread ? onOpen(conductorThread.id) : conductor.onOpen?.())}
            >
              <span
                class="presence-dot"
                data-state={
                  conductor.active
                    ? conductor.muted
                      ? 'muted'
                      : conductor.voiceState || 'listening'
                    : conductor.wake?.on && conductor.wake.state === 'listening'
                      ? 'standby'
                      : 'idle'
                }
                aria-hidden="true"
              />
              <span class="cond-pin-meta">
                <span class="cond-pin-title">{conductorThread?.name || 'Conductor'}</span>
                <span class="cond-pin-sub">
                  {conductor.active
                    ? voiceStateLabel(conductor.voiceState || 'listening', conductor.muted, conductor.woken)
                    : conductor.wake?.on && conductor.wake.state === 'listening'
                      ? 'Listening for “Hey Jarvis”'
                      : conductor.wake?.on && conductor.wake.state === 'loading'
                        ? 'Starting “Hey Jarvis”…'
                        : conductorThread
                          ? machineName(conductorThread) || 'All sessions'
                          : 'Runs all sessions'}
                </span>
              </span>
            </button>
            <div class="cond-pin-actions">
              <button
                type="button"
                class="cond-call-pill"
                data-active={conductor.active ? 'true' : undefined}
                aria-label={conductor.active ? 'End voice session' : 'Talk to Conductor'}
                onClick={() => (conductor.active ? conductor.onHangUp?.() : conductor.onCall?.())}
              >
                <PresenceIcon size={13} />
                <span>{conductor.active ? 'Done' : 'Talk'}</span>
              </button>
              {conductor.wake ? (
                <button
                  type="button"
                  class="cond-wake-pill"
                  aria-pressed={conductor.wake.on ? 'true' : 'false'}
                  data-state={conductor.wake.state}
                  title={
                    conductor.wake.on
                      ? 'Listening for "Hey Jarvis" on this device (nothing leaves it until you say it). Click to stop.'
                      : 'Say "Hey Jarvis" to wake the Conductor: this device listens for the phrase locally.'
                  }
                  aria-label={conductor.wake.on ? 'Stop listening for Hey Jarvis' : 'Listen for Hey Jarvis'}
                  onClick={() => conductor.wake.toggle()}
                >
                  <span class="cond-wake-dot" aria-hidden="true" />
                  <span>{conductor.wake.state === 'loading' ? 'Starting…' : 'Hey Jarvis'}</span>
                </button>
              ) : null}
            </div>
          </div>
        ) : null}
        {shell.seq === null && !regularRows.length ? <p class="nav-empty">Loading…</p> : null}
        {empty ? <p class="nav-empty">{query ? 'Nothing matches.' : 'No chats yet. Start one with the pen above.'}</p> : null}
        <ul class="nav-list">
          {regularRows.map((r) => (
            <ChatRow key={r.id} row={r} selected={r.id === selected} onOpen={onOpen} now={now} act={act} />
          ))}
        </ul>
        <div class="nav-shelves">
          {workingRows.length ? (
            <Shelf id="working" label="Working" count={workingRows.length} open={workingOpen} onToggle={toggleWorking}>
              {workingRows.map((r) => (
                <ChatRow key={r.id} row={r} selected={r.id === selected} onOpen={onOpen} now={now} act={act} />
              ))}
            </Shelf>
          ) : null}
          {terms.length || actions.newTerminal ? (
            <Shelf id="terminals" label="Terminals" count={terms.length} open={termsOpen} onToggle={toggleTerms}>
              {terms.map((t) => (
                <TerminalRow key={t.id} term={t} selected={t.id === selected} onOpen={onOpenTerminal} onClose={onCloseTerminal} onRename={actions.renameTerminal ? (id, name) => tried(actions.renameTerminal(id, name)) : null} onMoveToChat={actions.moveTerminalToChat ?? null} />
              ))}
              {actions.newTerminal ? (
                <li class="nav-li">
                  <button type="button" class="nav-slim nav-new-term" onClick={() => actions.newTerminal()}>
                    <span class="nav-term-icon" aria-hidden="true">
                      +
                    </span>
                    <span class="nav-slim-title">New terminal</span>
                  </button>
                </li>
              ) : null}
            </Shelf>
          ) : null}
          {shown.settled.length ? (
            <Shelf id="settled" label="Settled" count={shown.settled.length} open={settledOpen} onToggle={toggleSettled}>
              {shown.settled.map((r) => (
                <SlimRow key={r.id} row={r} selected={r.id === selected} onOpen={onOpen} act={act} />
              ))}
            </Shelf>
          ) : null}
        </div>
      </div>
      {notice ? (
        <p class="nav-notice" role="status">
          <span>{notice.text}</span>
          {notice.undo ? (
            <button type="button" class="nav-undo" onClick={notice.undo}>
              Undo
            </button>
          ) : null}
        </p>
      ) : null}
      <div class="nav-foot">
        {items.map((m) => (
          <button key={m.id} type="button" class="nav-foot-btn" data-menu={m.id} title={m.label} onClick={m.onSelect}>
            {m.label}
            {m.dot ? <span class="nav-dot" aria-label="needs attention" /> : null}
          </button>
        ))}
      </div>
    </nav>
  )
}
