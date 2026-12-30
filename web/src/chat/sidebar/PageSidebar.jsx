// The page's sidebar with chat on: the only navigation (the owner's ruling),
// laid out as T3's (docs/chat/17-layout.md 17.2-17.3). Top to bottom:
//   - the header (52 px, shared with the main header's height): the toggle
//     and the app's name;
//   - the places (appNav.js; Alex, 2026-12-11): Home, Conductor, Chats,
//     Terminals, Machines, Accounts, Team, Settings, one row each;
//   - the search row: a 32 px search field and a 28 px New chat button;
//   - the list, the only part that scrolls: card rows of three lines
//     (navModel.js); at the bottom, shelves: Working and Settled (collapsed).
//     Terminals have their own page now;
//   - the footer: the Conductor's call and "Hey Jarvis".
// Choosing a row shows it in the main area. On a phone the sidebar is the
// home screen; a chat or terminal opens full screen with a way back.

import { useEffect, useReducer, useRef, useState } from 'preact/hooks'
import { buildNav, elapsed } from './navModel.js'
import { RowActions } from './RowActions.jsx'
import { PresenceIcon } from '../conductor/CallBar.jsx'
import { NotifyBanner } from '../devices/NotifyBanner.jsx'
import { WaitingShelf } from '../waiting/WaitingView.jsx'
import { ProjectGroup, useProjectSheets } from '../projects/ProjectsUI.jsx'
import { SharedChatLayer, SharedGroup, useShareSheet } from '../shared/SharedUI.jsx'
import { groupNav, settleProject, projectStatus } from '../projects/projects.js'

export function useShell(store) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribeShell(bump), [store])
  return store.selectShell()
}

export function useTick(ms) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => {
    if (!ms) return
    const t = setInterval(bump, ms)
    return () => clearInterval(t)
  }, [ms])
}

export function useUnread(unread) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => unread?.subscribe(bump), [unread])
}

// Shelves remember whether they are open, in this browser.
export function useShelf(key, initial) {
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

// A project's heading status (projects.js projectStatus), like a row's.
function projectSlot(rows, now) {
  const st = projectStatus(rows)
  return st ? <StatusSlot row={st} now={now} /> : null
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

const placeSvg = (children) => (
  <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    {children}
  </svg>
)
// The places' icons (appNav.js), 16 px like the rows'.
export const PLACE_ICON = {
  home: placeSvg(<path d="M2.5 7 8 2.5 13.5 7v6a.5.5 0 0 1-.5.5H9.5V10h-3v3.5H3a.5.5 0 0 1-.5-.5z" />),
  conductor: <PresenceIcon size={16} />,
  chats: placeSvg(<path d="M2.5 4a1.5 1.5 0 0 1 1.5-1.5h8A1.5 1.5 0 0 1 13.5 4v5.5A1.5 1.5 0 0 1 12 11H7l-3 2.5V11a1.5 1.5 0 0 1-1.5-1.5z" />),
  terminals: placeSvg(<><rect x="1.5" y="2.5" width="13" height="11" rx="2" /><path d="m4.5 6 2 2-2 2M8 10h3.5" /></>),
  machines: placeSvg(<><rect x="2" y="3" width="12" height="8" rx="1.5" /><path d="M6 13.5h4M8 11v2.5" /></>),
  accounts: placeSvg(<><circle cx="6" cy="8" r="2.5" /><path d="M8.5 8h6M12.5 8v2M14.5 8v1.5" /></>),
  team: placeSvg(<><circle cx="6" cy="5.5" r="2.2" /><path d="M2 13c.4-2.3 2-3.5 4-3.5s3.6 1.2 4 3.5" /><circle cx="11.2" cy="6" r="1.8" /><path d="M11 9.6c1.6.1 2.7 1.2 3 3" /></>),
  links: placeSvg(<><path d="M7 9.5a2.8 2.8 0 0 0 4 0l2-2a2.8 2.8 0 0 0-4-4l-.7.7" /><path d="M9 6.5a2.8 2.8 0 0 0-4 0l-2 2a2.8 2.8 0 0 0 4 4l.7-.7" /></>),
  settings: placeSvg(<><circle cx="8" cy="8" r="2" /><path d="M8 1.8v1.6M8 12.6v1.6M2.6 4.9l1.4.8M12 10.3l1.4.8M2.6 11.1l1.4-.8M12 5.7l1.4-.8" /><circle cx="8" cy="8" r="4.4" /></>),
}

/**
 * The row actions the list and the Chats page share, with the notice line
 * that says what one did (Undo for a settle) or why it could not.
 */
export function useRowActs(actions) {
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
  return { act, notice, setNotice, say, tried }
}

export function Notice({ notice }) {
  if (!notice) return null
  return (
    <p class="nav-notice" role="status">
      <span>{notice.text}</span>
      {notice.undo ? (
        <button type="button" class="nav-undo" onClick={notice.undo}>
          Undo
        </button>
      ) : null}
    </p>
  )
}

/** The places, the Conductor's marked when its chat needs the person (it has no row). */
export const withConductorDot = (list, on) => (on ? list.map((p) => (p.id === 'conductor' ? { ...p, dot: true } : p)) : list)

/** The app's places (appNav.js) at the top of the sidebar. */
export function Places({ list, current, onGo }) {
  return (
    <ul class="nav-places" aria-label="Places">
      {list.map((p) => (
        <li key={p.id}>
          <button type="button" class="nav-place" data-place={p.id} aria-current={current === p.id ? 'page' : undefined} onClick={() => onGo(p)}>
            <span class="nav-place-icon">{PLACE_ICON[p.id]}</span>
            <span>{p.label}</span>
            {p.dot ? <span class="nav-dot" aria-label="needs attention" /> : null}
          </button>
        </li>
      ))}
    </ul>
  )
}

const Icon = {
  home: (
    <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" aria-hidden="true">
      <path d="M2.5 7 8 2.5 13.5 7v6a.5.5 0 0 1-.5.5H9.5V10h-3v3.5H3a.5.5 0 0 1-.5-.5z" />
    </svg>
  ),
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
      ...(act.move ? [{ id: 'move', label: 'Move to project…', onSelect: () => act.move(row) }] : []),
      ...(act.leadItems ? act.leadItems(row).map((it) => ({ id: it.id, label: it.label, onSelect: it.run })) : []),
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

export function ChatRow({ row, selected, onOpen, now, act }) {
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
          <span class="nav-line nav-title">
            {row.title}
            {row.projectLead ? <span class="nav-project-lead">Lead</span> : null}
          </span>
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

export function SlimRow({ row, selected, onOpen, act }) {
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

export function TerminalRow({ term, selected, onOpen, onClose, onRename, onMoveToChat }) {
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

export function Shelf({ id, label, count, open, onToggle, children }) {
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
 *   machineName: (thread: object) => string, onToggle?: () => void, actions?: object,
 *   places?: {list: object[], current: string, page: string, go: (place: object) => void}}} props
 *   actions: rename, settle, unsettle, markUnread, del, terminal (open a chat's terminal); each async,
 *   rejecting with words. places: the app's places (appNav.js), the one shown, and the page in
 *   front of the main area ('' when a chat or a terminal is).
 */
export function PageSidebar({ store, unread = null, getSelected, onOpen, onNew, machineName, onToggle, connection = null, approval = () => 'here', actions = {}, conductor = null, home = null, places = null }) {
  const shell = useShell(store)
  useUnread(unread)
  const phase = useConnectionPhase(connection)
  // The first shell ever seen marks everything read (unread.js).
  useEffect(() => {
    if (shell.seq !== null) unread?.adopt(shell.threads)
  }, [shell])
  useTick(1000) // the terminals' states and the ages
  // On Home or another page no chat is shown, so none looks selected.
  const selected = home?.active || places?.page ? null : getSelected()
  // The chat shown has its attention seen.
  useEffect(() => {
    const t = shell.threads.find((x) => x.id === selected)
    if (t?.attention) unread?.seeAttention(t)
  }, [shell, selected])
  const [query, setQuery] = useState('')
  const [workingOpen, toggleWorking] = useShelf('working', true)
  const [settledOpen, toggleSettled] = useShelf('settled', false)
  // One line above the foot: what an action did (with Undo for a settle), or why it could not.
  const { act, notice, say } = useRowActs(actions)
  // Projects (projects/): the chats of each under its heading.
  const ps = useProjectSheets(actions)
  const share = useShareSheet()
  act.move = ps.moveChat
  act.hasProjects = () => ps.projects.length > 0
  act.leadItems = (row) => ps.leadItems(row, say)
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
  // The Conductor's chat is a row like any other; its call and "Hey
  // Jarvis" live in the footer (Alex: the card on top "doesn't look great").
  const grouped = groupNav(shown, ps.projects, { query, all: nav })
  const renderProject = (g) => (
    <ProjectGroup
      key={g.project.id}
      project={g.project}
      settled={g.settled}
      onSettle={g.members.length ? () => settleProject(g, actions, say) : null}
      count={g.rows.length}
      status={projectSlot(g.rows, now)}
      onChangeLead={!g.settled && ps.changeLead ? () => ps.changeLead(g.project, g.rows) : null}
      onNew={() => actions.newChat?.(g.project.id)}
      onEdit={() => ps.editProject(g.project)}
      onDelete={() => ps.deleteProject(g.project, say)}
      onShare={() => share.shareProject(g.project)}
    >
      {g.rows.map((r) => (
        <ChatRow key={r.id} row={r} selected={r.id === selected} onOpen={onOpen} now={now} act={act} />
      ))}
    </ProjectGroup>
  )
  const regularRows = grouped.rows
  const workingRows = grouped.working
  const empty = shell.seq !== null && !shown.rows.length && !shown.working.length && !shown.settled.length && !grouped.groups.length
  return (
    <nav class="nav" aria-label="Chats">
      <div class="nav-head">
        {onToggle ? (
          <button type="button" class="nav-icon nav-toggle" aria-label="Hide the sidebar" title="Hide the sidebar (Ctrl+B)" onClick={onToggle}>
            {Icon.toggle}
          </button>
        ) : null}
        <span class="nav-app">{places ? 'Chats' : 'Papaya'}</span>
      </div>
      <div class="nav-search-row">
        <label class="nav-search">
          {Icon.search}
          <input type="search" placeholder="Search chats" aria-label="Search chats" value={query} onInput={(e) => setQuery(e.currentTarget.value)} onKeyDown={(e) => e.key === 'Escape' && setQuery('')} />
        </label>
        <button type="button" class="nav-icon nav-new" aria-label="New chat" title="New chat" onClick={onNew}>
          {Icon.pen}
        </button>
      </div>
      <div class="nav-scroll">
        {shell.seq === null && !regularRows.length ? <p class="nav-empty">Loading…</p> : null}
        {empty ? <p class="nav-empty">{query ? 'Nothing matches.' : 'No chats yet. Start one with the pen above.'}</p> : null}
        {!query ? (
          <button type="button" class="nav-new-project" onClick={ps.newProject}>
            <span aria-hidden="true">+</span>
            <span>New project</span>
          </button>
        ) : null}
        {grouped.groups.map(renderProject)}
        {!query ? <SharedGroup /> : null}
        <ul class="nav-list">
          {regularRows.map((r) => (
            <ChatRow key={r.id} row={r} selected={r.id === selected} onOpen={onOpen} now={now} act={act} />
          ))}
        </ul>
        <div class="nav-shelves">
          <WaitingShelf onOpen={onOpen} variant="nav" onShowAll={home ? home.onOpen : null} />
          <NotifyBanner />
          {workingRows.length ? (
            <Shelf id="working" label="Working" count={workingRows.length} open={workingOpen} onToggle={toggleWorking}>
              {workingRows.map((r) => (
                <ChatRow key={r.id} row={r} selected={r.id === selected} onOpen={onOpen} now={now} act={act} />
              ))}
            </Shelf>
          ) : null}
          {shown.settled.length ? (
            <Shelf id="settled" label="Settled" count={shown.settled.length} open={settledOpen} onToggle={toggleSettled}>
              {grouped.settledGroups.map((g) => <li key={g.project.id}>{renderProject(g)}</li>)}
              {grouped.settled.map((r) => (
                <SlimRow key={r.id} row={r} selected={r.id === selected} onOpen={onOpen} act={act} />
              ))}
            </Shelf>
          ) : null}
        </div>
      </div>
      <Notice notice={notice} />
      {ps.sheets}
      {share.sheet}
      <SharedChatLayer />
      <div class="nav-foot">
        {conductor && !places ? (
          <div class="nav-voice">
            <button
              type="button"
              class="nav-foot-btn nav-call"
              data-active={conductor.active ? 'true' : undefined}
              title={conductor.active ? 'End the call with the Conductor' : 'Talk to the Conductor'}
              aria-label={conductor.active ? 'End voice session' : 'Talk to Conductor'}
              onClick={() => (conductor.active ? conductor.onHangUp?.() : conductor.onCall?.())}
            >
              <PresenceIcon size={14} />
              <span>{conductor.active ? 'End call' : 'Talk'}</span>
            </button>
            {conductor.wake ? (
              <button
                type="button"
                class="nav-foot-btn nav-wake"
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
                <span class="nav-wake-dot" aria-hidden="true" />
                <span>{conductor.wake.state === 'loading' ? 'Starting…' : 'Hey Jarvis'}</span>
              </button>
            ) : null}
          </div>
        ) : null}
      </div>
    </nav>
  )
}

/** The sidebar's hide button icon, for the other lists (TerminalsList). */
export const SIDE_TOGGLE = Icon.toggle
