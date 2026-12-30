// The phone's home with chat on (18-mobile 18.1, 18.2; audit B1–B10): T3's
// phone app, in our code and look. A full-screen page under a header whose
// title is the connection's state when it is not open; a short floating
// glass bar at the bottom (Alex, 2026-12-11): Home, Chats, the Conductor and
// Menu, which opens every place (appNav.js) in a drawer; the round Compose
// button beside it on Chats.
//
// - Chats: two-line rows (20 px badge, the title wrapping to two lines, the
//   time or status at the right; the machine on line 2), working rows recede,
//   a Working shelf for the chats at work, a Settled shelf. Swipe left for Settle (a full swipe commits,
//   then a 5 s Undo toast); long-press for the row's menu.
// - Terminals: the open terminal sessions, New terminal, and the workspaces
//   that outlived the page (Resume, Resume all).
// - Settings: the page's settings, one row each.
//
// Desktop keeps PageSidebar; this is chosen below 768 px (live.js).

import './phoneHome.css'
import { Component } from 'preact'
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { buildNav, elapsed } from './navModel.js'
import { useShell, useTick, useUnread, useConnectionPhase, STATUS_ICON, KIND, BASE_TITLE } from './PageSidebar.jsx'
import { dragState, release, ACTION_W } from './swipeModel.js'
import { PresenceIcon } from '../conductor/CallBar.jsx'
import { NotifyBanner } from '../devices/NotifyBanner.jsx'
import { WaitingShelf } from '../waiting/WaitingView.jsx'
import { HomeView } from '../home/HomeView.jsx'
import { setHomeFront } from '../foreground.js'
import { openThemeSheetLazy } from '../lazyFallback.jsx'
import { PLACE_ICON, withConductorDot } from './PageSidebar.jsx'
import { phoneBar, settingsItems } from './appNav.js'
import { ProjectGroup, useProjectSheets } from '../projects/ProjectsUI.jsx'
import { SharedChatLayer, SharedGroup, useShareSheet } from '../shared/SharedUI.jsx'
import { groupNav, settleProject, projectStatus } from '../projects/projects.js'

const LONG_PRESS_MS = 500

const svg = (size, children, extra = {}) => (
  <svg viewBox="0 0 24 24" width={size} height={size} fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" {...extra}>
    {children}
  </svg>
)
const Icon = {
  home: (on) => svg(24, <path d="M4 10.5 12 4l8 6.5V19a1 1 0 0 1-1 1h-4.5v-5.5h-5V20H5a1 1 0 0 1-1-1z" fill={on ? 'currentColor' : 'none'} />),
  chats: (on) => svg(24, <path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H10l-4.5 4v-4h0A1.5 1.5 0 0 1 4 14.5z" fill={on ? 'currentColor' : 'none'} />),
  terminals: (on) => svg(24, <><rect x="3" y="4" width="18" height="16" rx="3" fill={on ? 'currentColor' : 'none'} /><path d="m7.5 9.5 3 2.5-3 2.5M12.5 15h4" stroke={on ? 'var(--ph-bg)' : 'currentColor'} /></>),
  settings: (on) => svg(24, <><circle cx="12" cy="12" r="3.2" /><path d="M12 2.8v2.4M12 18.8v2.4M4.2 7.5l2.1 1.2M17.7 15.3l2.1 1.2M4.2 16.5l2.1-1.2M17.7 8.7l2.1-1.2" /><circle cx="12" cy="12" r="6.6" fill={on ? 'currentColor' : 'none'} fill-opacity={on ? 0.18 : 0} /></>),
  compose: svg(22, <><path d="M11 4H6.5A2.5 2.5 0 0 0 4 6.5v11A2.5 2.5 0 0 0 6.5 20h11a2.5 2.5 0 0 0 2.5-2.5V13" /><path d="m17.5 3.5 3 3L12 15H9v-3z" /></>),
  search: svg(20, <><circle cx="10.5" cy="10.5" r="6" /><path d="m15 15 5 5" /></>),
  close: svg(18, <path d="M6 6l12 12M18 6 6 18" />),
  conductor: () => <PresenceIcon size={22} />,
  menu: (on) => svg(24, <path d="M4 7h16M4 12h16M4 17h16" stroke-width={on ? 2.4 : 1.8} />),
  mic: svg(22, <><rect x="9" y="3" width="6" height="11" rx="3" /><path d="M5.5 11a6.5 6.5 0 0 0 13 0M12 17.5V21" /></>),
  machine: svg(13, <><rect x="3" y="4" width="18" height="12" rx="2" /><path d="M8 20h8M12 16v4" /></>),
  offline: svg(15, <><path d="M2 8.5a15 15 0 0 1 4.2-2.6M9.6 5.2A15 15 0 0 1 22 8.5M5 12a10 10 0 0 1 3.4-2M12.6 9.4A10 10 0 0 1 19 12M8.5 15.5a5 5 0 0 1 7 0M12 19h0M3 3l18 18" /></>),
  settle: svg(15, <path d="m5 12.5 4.5 4.5L19 7.5" />),
  chevron: svg(14, <path d="m9 6 6 6-6 6" />),
  term: svg(18, <><rect x="3" y="4" width="18" height="16" rx="3" /><path d="m7.5 9.5 3 2.5-3 2.5M12.5 15h4" /></>),
}

// The phone lands on Home, its own screen in the tab bar (Alex, 2026-12-10:
// "a separate screen, so I'm not scrolling in the same place as my chats").
// Test hook: a test that is about the other screens may open on one of
// them (window.__papayaPhoneTab, set by the browser tests' harness).
function readTab() {
  const t = globalThis.__papayaPhoneTab
  return t === 'chats' || t === 'terminals' || t === 'settings' ? t : 'home'
}

/** The phone row's status slot: T3's 13 px icon and label, or the time (Working: no label, a timer). */
function Slot({ row, now }) {
  if (!row.word) return <span class="ph-time">{row.age}</span>
  const working = row.status === 'working' || row.status === 'setup'
  return (
    <span class="ph-status" data-status={row.status} title={row.tip || undefined}>
      {STATUS_ICON[row.status] ?? null}
      {working ? null : <span>{row.word}</span>}
      {row.note ? <span class="ph-note" data-pending={row.pending || undefined}>· {row.note}</span> : null}
      {row.since ? <span class="ph-timer">{elapsed(now - row.since)}</span> : null}
    </span>
  )
}

/**
 * A chat row with T3's trailing swipe and a long-press menu.
 * @param {{row: object, now: number, onOpen: (id: string) => void, act: object, openRow: string|null, setOpenRow: Function, onMenu: Function, renaming: boolean, onRenamed: Function}} p
 */
function PhoneRow({ row, now, onOpen, act, openRow, setOpenRow, onMenu, renaming, onRenamed, slim = false }) {
  const li = useRef(null)
  const body = useRef(null)
  const drag = useRef(null)
  const swallow = useRef(false) // the click that ends a swipe or a long press
  const [leaving, setLeaving] = useState(false)
  const isOpen = openRow === row.id
  const primary = row.settled ? { id: 'unsettle', label: 'Unsettle', run: () => act.unsettle(row) } : { id: 'settle', label: 'Settle', run: () => act.settle(row) }
  const receding = row.status === 'working' || row.status === 'setup' || row.status === 'waiting'

  // Only one row open at a time; another row's swipe closes this one.
  useLayoutEffect(() => {
    if (!isOpen && body.current) {
      body.current.style.transform = ''
      li.current?.removeAttribute('data-armed')
    }
  }, [isOpen])

  const width = () => li.current?.getBoundingClientRect().width || 390
  const set = (x, animate) => {
    const b = body.current
    if (!b) return
    b.style.transition = animate ? 'transform 220ms cubic-bezier(0.22, 1, 0.36, 1)' : 'none'
    b.style.transform = x ? `translateX(${x}px)` : ''
    li.current?.toggleAttribute('data-swiping', !!x)
  }
  const commit = () => {
    try {
      navigator.vibrate?.(12)
    } catch {
      // no haptics here (iOS)
    }
    setLeaving(true)
    set(-width(), true)
    setTimeout(() => {
      primary.run()
      setOpenRow(null)
    }, 400) // slide out 220 ms, collapse 180 ms (T3)
  }

  const onPointerDown = (e) => {
    if (e.pointerType === 'mouse' && e.button !== 0) return
    swallow.current = false
    // A finger down can be the start of a scroll, swipe or long press.
    if (e.pointerType === 'mouse') act.prefetch?.(row)
    const start = isOpen ? -ACTION_W : 0
    drag.current = { x0: e.clientX, y0: e.clientY, start, dx: start, moved: false, horizontal: null, id: e.pointerId }
    drag.current.timer = setTimeout(() => {
      if (drag.current && !drag.current.moved) {
        drag.current = null
        swallow.current = true
        onMenu(row, li.current)
      }
    }, LONG_PRESS_MS)
  }
  const onPointerMove = (e) => {
    const d = drag.current
    if (!d) return
    const mx = e.clientX - d.x0
    const my = e.clientY - d.y0
    if (Math.abs(mx) > 8 || Math.abs(my) > 8) {
      d.moved = true
      clearTimeout(d.timer)
    }
    if (d.horizontal === null && (Math.abs(mx) > 8 || Math.abs(my) > 8)) d.horizontal = Math.abs(mx) > Math.abs(my)
    if (!d.horizontal) return
    if (!isOpen && openRow && openRow !== row.id) setOpenRow(null)
    try {
      e.currentTarget.setPointerCapture?.(d.id)
    } catch {
      // not a live pointer (a synthetic one): follow it without capture
    }
    d.dx = d.start + mx
    const s = dragState(d.dx, width())
    set(s.offset, false)
    li.current?.toggleAttribute('data-armed', s.armed)
  }
  const onPointerUp = (e) => {
    const d = drag.current
    drag.current = null
    if (!d) return
    clearTimeout(d.timer)
    if (!d.horizontal) {
      if (!d.moved && !isOpen && e.pointerType !== 'mouse') act.prefetch?.(row)
      return
    }
    swallow.current = true
    const r = release(d.dx, width(), 1, isOpen)
    li.current?.removeAttribute('data-armed')
    if (r === 'commit') commit()
    else if (r === 'open') {
      set(-ACTION_W, true)
      setOpenRow(row.id)
    } else {
      set(0, true)
      if (isOpen) setOpenRow(null)
    }
  }
  const onPointerCancel = () => {
    const d = drag.current
    drag.current = null
    if (d) clearTimeout(d.timer)
    set(isOpen ? -ACTION_W : 0, true)
  }

  if (renaming) return <RenameRow row={row} onDone={onRenamed} />

  return (
    <li class={slim ? 'ph-li ph-li-slim' : 'ph-li'} ref={li} data-leaving={leaving ? 'true' : undefined} data-open={isOpen ? 'true' : undefined}>
      <div class="ph-actions" aria-hidden={isOpen ? undefined : 'true'}>
        <button type="button" class="ph-action" tabIndex={isOpen ? 0 : -1} onClick={() => (set(0, true), setOpenRow(null), primary.run())}>
          <span class="ph-action-circle">{Icon.settle}</span>
          <span class="ph-action-label">{primary.label}</span>
        </button>
      </div>
      <button
        type="button"
        class={slim ? 'ph-row ph-row-slim' : 'ph-row'}
        ref={body}
        data-status={row.status}
        data-recede={receding ? 'true' : undefined}
        aria-label={row.spoken || `${row.title}${row.word ? `, ${row.word}` : ''}`}
        aria-haspopup="menu"
        onPointerDown={onPointerDown}
        onPointerMove={onPointerMove}
        onPointerUp={onPointerUp}
        onPointerCancel={onPointerCancel}
        onClick={() => {
          if (swallow.current) {
            swallow.current = false
            return
          }
          if (isOpen) setOpenRow(null)
          else onOpen(row.id)
        }}
        onContextMenu={(e) => {
          e.preventDefault()
          onMenu(row, li.current)
        }}
        onKeyDown={(e) => {
          if (e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey)) {
            e.preventDefault()
            onMenu(row, li.current)
          }
        }}
      >
        {slim ? (
          <span class="ph-line">
            <span class="ph-badge ph-badge-slim" aria-hidden="true">
              {row.badge}
            </span>
            <span class="ph-title ph-title-slim">{row.title}</span>
            <Slot row={row} now={now} />
          </span>
        ) : (
          <>
            <span class="ph-line">
              <span class="ph-badge" aria-hidden="true">
                {row.badge}
              </span>
              <span class="ph-title">
                {row.title}
                {row.projectLead ? <span class="nav-project-lead">Lead</span> : null}
              </span>
              <Slot row={row} now={now} />
            </span>
            <span class="ph-line ph-line-2">
              {row.machine ? (
                <span class="ph-machine">
                  {Icon.machine}
                  {row.machine}
                </span>
              ) : (
                <span />
              )}
              <span class="ph-kind" title={row.kind}>
                {KIND[row.kind] ?? '•'}
              </span>
            </span>
          </>
        )}
      </button>
    </li>
  )
}

function RenameRow({ row, onDone }) {
  const [text, setText] = useState(row.name || row.title || '')
  const input = useRef(null)
  const done = useRef(false)
  useLayoutEffect(() => input.current?.select(), [])
  const finish = (v) => {
    if (done.current) return
    done.current = true
    onDone(v)
  }
  return (
    <li class="ph-li">
      <div class="ph-rename">
        <input
          ref={input}
          class="ph-rename-input"
          aria-label={`New name for ${row.title}`}
          value={text}
          maxLength={64}
          enterKeyHint="done"
          onInput={(e) => setText(e.currentTarget.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              finish(text.trim())
            } else if (e.key === 'Escape') {
              e.preventDefault()
              finish(null)
            }
          }}
          onBlur={() => finish(text.trim())}
        />
      </div>
    </li>
  )
}

/** The long-press menu: the row lifted over a dimmed page, its actions under it (18.8). */
function RowMenu({ menu, onClose }) {
  const box = useRef(null)
  useLayoutEffect(() => {
    box.current?.querySelector('[role="menuitem"]')?.focus()
  }, [])
  if (!menu) return null
  const top = Math.min(menu.top, (globalThis.innerHeight || 800) - 64 - menu.items.length * 48)
  return (
    <div class="ph-menu-layer" onPointerDown={(e) => e.target === e.currentTarget && onClose()}>
      <div class="ph-menu" role="menu" aria-label={`${menu.title}: actions`} ref={box} style={{ top: `${Math.max(64, top)}px` }} onKeyDown={(e) => e.key === 'Escape' && onClose()}>
        <p class="ph-menu-title">{menu.title}</p>
        {menu.items.map((item) => (
          <button
            key={item.id}
            type="button"
            role="menuitem"
            class={item.danger ? 'ph-menu-item ph-danger' : 'ph-menu-item'}
            onClick={() => {
              onClose()
              item.run()
            }}
          >
            {item.label}
          </button>
        ))}
      </div>
    </div>
  )
}

function Shelf({ id, label, count, open, onToggle, children }) {
  return (
    <section class="ph-shelf" data-shelf={id}>
      <button type="button" class="ph-shelf-head" aria-expanded={open ? 'true' : 'false'} onClick={onToggle}>
        <span>{open ? label : `${label} (${count})`}</span>
        <span class="ph-shelf-rule" aria-hidden="true" />
        <span class="ph-chevron" data-open={open ? 'true' : undefined} aria-hidden="true">
          {Icon.chevron}
        </span>
      </button>
      {open ? <ul class="ph-list">{children}</ul> : null}
    </section>
  )
}

// Opening a chat changes selection, focus and unread state together. Keep
// the covered list mounted for scroll position without diffing every row.
// Membership changes still flow through, and Back always renders fresh.
class ChatList extends Component {
  shouldComponentUpdate(next) {
    return !next.covered || next.shell !== this.props.shell || next.projects !== this.props.projects
  }
  render({ children }) {
    return children()
  }
}

/**
 * @param {object} p  PageSidebar's props, plus resumable: {list, resume, resumeAll}|null and storage
 */
export function PhoneHome({ store, unread = null, getSelected, onOpen, onNew, terminals, onOpenTerminal, onCloseTerminal, machineName, menu, connection = null, approval = () => 'here', actions = {}, resumable = null, storage = globalThis.localStorage, conductor = null, home = null, places = null }) {
  const shell = useShell(store)
  useUnread(unread)
  const phase = useConnectionPhase(connection)
  useEffect(() => {
    if (shell.seq !== null) unread?.adopt(shell.threads)
  }, [shell])
  const covered = globalThis.document?.body?.dataset.view === 'main'
  useTick(covered ? 0 : 1000)
  const selected = getSelected()
  useEffect(() => {
    const t = shell.threads.find((x) => x.id === selected)
    if (t?.attention) unread?.seeAttention(t)
  }, [shell, selected])

  // The screen shown: the page's (live.js keeps it, with the address) when
  // it says; else this home's own.
  const [ownTab, setOwnTab] = useState(readTab)
  const tab = places?.tab ?? ownTab
  const setTab = (t) => {
    if (t !== 'home') setHomeFront(null) // leaving Home leaves its front at once
    if (places) places.go({ id: t, kind: 'page' })
    else setOwnTab(t)
  }
  // The Menu's drawer covers the screen: Home under it is out of front at
  // once (nothing on it answers) and what is under it is inert (Sol).
  const [drawer, setDrawerState] = useState(false)
  const drawerRef = useRef(null)
  const menuBtn = useRef(null)
  const setDrawer = (on) => {
    if (on) setHomeFront(null)
    setDrawerState(on)
  }
  const closeDrawer = (focusMenu = true) => {
    setDrawer(false)
    if (focusMenu) queueMicrotask(() => menuBtn.current?.focus({ preventScroll: true }))
  }
  useEffect(() => {
    if (drawer) drawerRef.current?.querySelector('.ph-drawer-item, button')?.focus({ preventScroll: true })
  }, [drawer])
  const choose = (p) => {
    setDrawer(false)
    setOpenRow(null)
    if (p.kind === 'page') setTab(p.id)
    else places?.go(p)
  }
  const [searching, setSearching] = useState(false)
  const [query, setQuery] = useState('')
  const [settledOpen, setSettledOpen] = useState(false)
  const [workingOpen, setWorkingOpen] = useState(true)
  const [settledShown, setSettledShown] = useState(10)
  const [openRow, setOpenRow] = useState(null)
  const [renaming, setRenaming] = useState(null)
  const [rowMenu, setRowMenu] = useState(null)
  const [toast, setToast] = useState(null) // {text, undo?}
  const toastTimer = useRef(null)
  const say = (text, undo = null) => {
    clearTimeout(toastTimer.current)
    setToast({ text, undo })
    toastTimer.current = setTimeout(() => setToast(null), 5000)
  }
  useEffect(() => () => clearTimeout(toastTimer.current), [])
  const tried = (p, ok) => Promise.resolve(p).then(ok, (err) => say(String(err?.words || err?.message || err || 'That did not work.')))
  const act = {
    rename: (row, name) => tried(actions.rename?.(row.id, name)),
    settle: (row) => tried(actions.settle?.(row.id), () => say('Settled', () => tried(actions.unsettle?.(row.id), () => setToast(null)))),
    unsettle: (row) => tried(actions.unsettle?.(row.id), () => say('Unsettled', () => tried(actions.settle?.(row.id), () => setToast(null)))),
    markUnread: (row) => actions.markUnread?.(row.id),
    del: actions.canDelete?.() === true ? (row) => tried(actions.del?.(row.id), (r) => say(r?.pending ? `Deleting${r.machine ? ` · waiting for ${r.machine}` : ''}` : 'Deleted')) : null,
    terminal: actions.terminal ? (row) => actions.terminal(row.id) : null,
    prefetch: (row) => actions.prefetch?.(row.id),
  }
  // Projects (projects/): the chats of each under its heading.
  const ps = useProjectSheets(actions)
  const share = useShareSheet()
  const now = Date.now()
  const deleting = (t) => !!actions.isDeleting?.(t.id, t)
  const model = (q) =>
    buildNav(shell, {
      deleting,
      isUnread: (t) => unread?.isUnread(t) ?? false,
      hasNew: (t) => unread?.hasNew(t) ?? false,
      attentionSeen: (t) => unread?.attentionSeen(t) ?? false,
      machineName,
      query: q,
      selected,
      connection: phase,
      approval: approval() || 'here',
      now,
    })
  const nav = model('')
  useEffect(() => {
    document.title = nav.needsYou ? `(${nav.needsYou}) ${BASE_TITLE}` : BASE_TITLE
  }, [nav.needsYou])
  const shown = query ? model(query) : nav
  // The Conductor's chat is a row like any other; its call lives in the
  // dock (Alex: a card on top of the list "looks bad").
  const grouped = groupNav(shown, ps.projects, { query, all: nav })
  const renderProject = (g) => (
    <ProjectGroup
      key={g.project.id}
      phone
      project={g.project}
      settled={g.settled}
      onSettle={g.members.length ? () => settleProject(g, actions, say) : null}
      count={g.rows.length}
      status={projectStatus(g.rows) ? <Slot row={projectStatus(g.rows)} now={now} /> : null}
      onChangeLead={!g.settled && ps.changeLead ? () => ps.changeLead(g.project, g.rows) : null}
      onNew={() => actions.newChat?.(g.project.id)}
      onEdit={() => ps.editProject(g.project)}
      onDelete={() => ps.deleteProject(g.project, say)}
      onShare={() => share.shareProject(g.project)}
    >
      {g.rows.map((r) => (
        <PhoneRow {...rowProps(r)} />
      ))}
    </ProjectGroup>
  )
  const regularRows = grouped.rows
  const workingRows = grouped.working
  const terms = terminals()
  // Machines, Accounts and Team are places of their own (the Menu); Settings holds the rest.
  const settings = places ? settingsItems(menu()) : menu().filter((m) => !m.hidden)
  const [detached, setDetached] = useState([])
  const loadDetached = () =>
    resumable
      ?.list()
      .then((l) => setDetached(Array.isArray(l) ? l : []))
      .catch(() => setDetached([]))
  useEffect(() => {
    if (tab === 'terminals') loadDetached()
  }, [tab, terms.length])

  // Scrolling the list closes an open row (T3).
  const onScroll = () => openRow && setOpenRow(null)
  const openMenu = (row, el) => {
    const r = el?.getBoundingClientRect()
    const items = [
      ...(act.terminal ? [{ id: 'terminal', label: 'Terminal', run: () => act.terminal(row) }] : []),
      row.settled ? { id: 'unsettle', label: 'Unsettle', run: () => act.unsettle(row) } : { id: 'settle', label: 'Settle', run: () => act.settle(row) },
      { id: 'rename', label: 'Rename', run: () => setRenaming(row.id) },
      { id: 'unread', label: 'Mark unread', run: () => act.markUnread(row) },
      ...(ps.moveChat ? [{ id: 'move', label: 'Move to project…', run: () => ps.moveChat(row) }] : []),
      ...ps.leadItems(row, say),
      ...(act.del ? [{ id: 'delete', label: 'Delete', danger: true, run: () => act.del(row) }] : []),
    ]
    setOpenRow(null)
    setRowMenu({ title: row.title, items, top: (r?.bottom ?? 120) + 8 })
  }
  // A project's heading opens its lead chat (projects/ProjectsUI.jsx).
  const rowOpen = (id) => {
    setQuery('')
    setSearching(false)
    onOpen(id)
  }
  const rowProps = (r, slim = false) => ({
    key: r.id,
    row: r,
    now,
    onOpen: (id) => {
      setQuery('')
      setSearching(false)
      onOpen(id)
    },
    act,
    openRow,
    setOpenRow,
    onMenu: openMenu,
    renaming: renaming === r.id,
    onRenamed: (name) => {
      setRenaming(null)
      if (name && name !== r.name) act.rename(r, name)
    },
    slim,
  })

  // The header: the title is the connection's state when it is not open (18.2).
  const conn = phase === 'unreachable' ? 'offline' : phase === 'connecting' || phase === 'reconnecting' ? 'connecting' : null
  const title = tab === 'terminals' ? 'Terminals' : tab === 'settings' ? 'Settings' : tab === 'home' ? 'Home' : BASE_TITLE
  const empty = shell.seq !== null && !shown.rows.length && !shown.working.length && !shown.settled.length
  const loading = shell.seq === null

  return (
    <div class="ph" data-tab={tab}>
      <header class="ph-head" inert={drawer}>
        {searching && tab === 'chats' ? (
          <div class="ph-search">
            {Icon.search}
            <input
              type="search"
              class="ph-search-input"
              placeholder="Search chats"
              aria-label="Search chats"
              value={query}
              ref={(el) => el && !el.dataset.focused && ((el.dataset.focused = '1'), el.focus())}
              onInput={(e) => setQuery(e.currentTarget.value)}
              onKeyDown={(e) => e.key === 'Escape' && (setQuery(''), setSearching(false))}
            />
            <button type="button" class="ph-head-btn" aria-label="Close search" onClick={() => (setQuery(''), setSearching(false))}>
              {Icon.close}
            </button>
          </div>
        ) : (
          <>
            <h1 class="ph-title-bar" data-conn={conn || undefined}>
              {conn === 'offline' ? (
                <span class="ph-conn" role="status">
                  {Icon.offline}
                  Offline
                </span>
              ) : conn === 'connecting' ? (
                <span class="ph-conn" role="status">
                  <span class="ph-spinner" aria-hidden="true" />
                  Connecting…
                </span>
              ) : (
                title
              )}
            </h1>
            {tab === 'chats' ? (
              <button type="button" class="ph-head-btn" aria-label="Search chats" onClick={() => setSearching(true)}>
                {Icon.search}
              </button>
            ) : null}
          </>
        )}
      </header>

      {home ? (
        <div class="ph-pane" data-pane="home" hidden={tab !== 'home'} inert={drawer}>
          <HomeView
            kit={home.kit}
            openThread={home.openThread}
            shown={tab === 'home' && !drawer && globalThis.document?.body?.dataset.view === 'home' && globalThis.document?.visibilityState !== 'hidden'}
            variant="phone"
          />
        </div>
      ) : null}
      <div class="ph-pane" data-pane="chats" hidden={tab !== 'chats'} inert={drawer} onScroll={onScroll}>
        {loading ? (
          <div class="ph-empty" role="status">
            <span class="ph-spinner" aria-hidden="true" />
            <p>Loading chats</p>
          </div>
        ) : null}
        {empty ? (
          <div class="ph-empty">
            <p class="ph-empty-title">{query ? 'No results' : 'No chats yet'}</p>
            <p class="ph-empty-sub">{query ? `No chats matching “${query}”.` : 'Start one with the compose button.'}</p>
          </div>
        ) : null}
        {!query && !loading ? (
          <button type="button" class="nav-new-project ph-new-project" onClick={ps.newProject}>
            <span aria-hidden="true">+</span>
            <span>New project</span>
          </button>
        ) : null}
        <ChatList covered={covered} shell={shell} projects={ps.projects}>
          {() => <>
            {grouped.groups.map(renderProject)}
            {!query ? <SharedGroup phone /> : null}
            <ul class="ph-list">
              {regularRows.map((r) => (
                <PhoneRow {...rowProps(r)} />
              ))}
            </ul>
            <WaitingShelf onOpen={onOpen} variant="phone" onShowAll={home ? () => setTab('home') : null} />
            <NotifyBanner />
            {workingRows.length ? (
              <Shelf id="working" label="Working" count={workingRows.length} open={workingOpen} onToggle={() => setWorkingOpen((o) => !o)}>
                {workingRows.map((r) => (
                  <PhoneRow {...rowProps(r)} />
                ))}
              </Shelf>
            ) : null}
            {shown.settled.length ? (
              <Shelf id="settled" label="Settled" count={shown.settled.length} open={settledOpen} onToggle={() => setSettledOpen((o) => !o)}>
                {grouped.settledGroups.map((g) => <li key={g.project.id}>{renderProject(g)}</li>)}
                {grouped.settled.slice(0, settledShown).map((r) => (
                  <PhoneRow {...rowProps(r, true)} />
                ))}
                {grouped.settled.length > settledShown ? (
                  <li class="ph-li">
                    <button type="button" class="ph-more" onClick={() => setSettledShown((n) => n + 25)}>
                      Show more ({grouped.settled.length - settledShown} settled hidden)
                    </button>
                  </li>
                ) : null}
              </Shelf>
            ) : null}
          </>}
        </ChatList>
      </div>

      <div class="ph-pane" data-pane="terminals" hidden={tab !== 'terminals'} inert={drawer}>
        <ul class="ph-list">
          {terms.map((t) => (
            <li key={t.id} class="ph-li">
              <div class="ph-term">
                <button type="button" class="ph-row ph-term-row" data-state={t.state} onClick={() => onOpenTerminal(t.id)}>
                  <span class="ph-line">
                    <span class="ph-term-icon">{Icon.term}</span>
                    <span class="ph-title ph-title-slim">{t.name || t.host}</span>
                    {t.attention ? <span class="ph-attention" aria-label="needs you" /> : <span class="ph-time">{t.host}</span>}
                  </span>
                </button>
                {actions.moveTerminalToChat ? (
                  <button type="button" class="ph-term-move chat-btn" aria-label={`Move ${t.name || t.host} to chat`} onClick={() => actions.moveTerminalToChat(t)}>
                    Move to chat
                  </button>
                ) : null}
                <button type="button" class="ph-term-close" aria-label={`Close ${t.name || t.host}`} onClick={() => onCloseTerminal(t.id)}>
                  {Icon.close}
                </button>
              </div>
            </li>
          ))}
          {actions.newTerminal ? (
            <li class="ph-li">
              <button type="button" class="ph-row ph-new-term" onClick={() => actions.newTerminal()}>
                <span class="ph-line">
                  <span class="ph-term-icon">+</span>
                  <span class="ph-title ph-title-slim">New terminal</span>
                </span>
              </button>
            </li>
          ) : null}
        </ul>
        {detached.length ? (
          <section class="ph-shelf" data-shelf="detached">
            <div class="ph-shelf-head ph-shelf-static">
              <span>Still running</span>
              <span class="ph-shelf-rule" aria-hidden="true" />
              <button type="button" class="ph-link" onClick={() => Promise.resolve(resumable?.resumeAll()).then(loadDetached)}>
                Resume all
              </button>
            </div>
            <ul class="ph-list">
              {detached.map((w) => (
                <li key={w.name} class="ph-li">
                  <button type="button" class="ph-row ph-detached" onClick={() => Promise.resolve(resumable?.resume(w)).then((s) => (s?.id ? onOpenTerminal(s.id) : null, loadDetached()))}>
                    <span class="ph-line">
                      <span class="ph-title ph-title-slim ph-mono">{w.label}</span>
                      <span class="ph-time">
                        {w.host} · {w.windows} window{w.windows === 1 ? '' : 's'}
                      </span>
                    </span>
                  </button>
                </li>
              ))}
            </ul>
          </section>
        ) : null}
      </div>

      <div class="ph-pane" data-pane="settings" hidden={tab !== 'settings'} inert={drawer}>
        {conductor?.wake ? (
          <ul class="ph-group">
            <li>
              <button
                type="button"
                class="ph-setting ph-wake-setting"
                role="switch"
                aria-checked={conductor.wake.on ? 'true' : 'false'}
                data-state={conductor.wake.state}
                onClick={() => conductor.wake.toggle()}
              >
                <span>
                  “Hey Jarvis”
                  <span class="ph-setting-sub">
                    {conductor.wake.state === 'loading' ? 'Starting…' : conductor.wake.on ? 'Listening on this device' : 'Say it to call the Conductor'}
                  </span>
                </span>
                <span class="ph-switch" aria-hidden="true" />
              </button>
            </li>
          </ul>
        ) : null}
        <ul class="ph-group">
          {settings.map((m) => (
            <li key={m.id}>
              <button
                type="button"
                class="ph-setting"
                data-menu={m.id}
                onClick={
                  m.id === 'themes'
                    ? () => openThemeSheetLazy((msg) => say(msg))
                    : m.id === 'clear-cache'
                      ? () => Promise.resolve(m.onSelect()).then(() => say('Saved chats cleared on this device'))
                      : m.onSelect
                }
              >
                <span>{m.id === 'themes' ? 'Appearance' : m.label}</span>
                {m.dot ? <span class="ph-attention" aria-label="needs attention" /> : null}
                <span class="ph-setting-chevron" aria-hidden="true">
                  {Icon.chevron}
                </span>
              </button>
            </li>
          ))}
        </ul>
      </div>

      {ps.sheets}
      {share.sheet}
      <SharedChatLayer />
      {toast ? (
        <div class="ph-toast" role="status">
          <span>{toast.text}</span>
          {toast.undo ? (
            <button
              type="button"
              class="ph-toast-undo"
              onClick={() => {
                setToast(null)
                toast.undo()
              }}
            >
              Undo
            </button>
          ) : null}
        </div>
      ) : null}

      {drawer && places ? (
        <div class="ph-drawer-layer" onPointerDown={(e) => e.target === e.currentTarget && closeDrawer()}>
          <nav class="ph-drawer" aria-label="Menu" ref={drawerRef} onKeyDown={(e) => e.key === 'Escape' && closeDrawer()}>
            <div class="ph-drawer-head">
              <span class="ph-drawer-app">Papaya</span>
              <button type="button" class="ph-head-btn" aria-label="Close the menu" onClick={() => closeDrawer()}>
                {Icon.close}
              </button>
            </div>
            <ul class="ph-drawer-list">
              {withConductorDot(places.list, nav.conductorNeedsYou).map((p) => (
                <li key={p.id}>
                  <button type="button" class="ph-drawer-item" data-place={p.id} aria-current={tab === p.id ? 'page' : undefined} onClick={() => choose(p)}>
                    <span class="ph-drawer-icon">{PLACE_ICON[p.id]}</span>
                    <span>{p.label}</span>
                    {p.dot ? <span class="ph-attention" aria-label="needs attention" /> : null}
                  </button>
                </li>
              ))}
            </ul>
          </nav>
        </div>
      ) : null}

      <div class="ph-dock">
        <nav class="ph-tabbar" aria-label="Sections">
          {places
            ? [
                ...phoneBar(withConductorDot(places.list, nav.conductorNeedsYou)),
                { id: 'menu', label: 'Menu', kind: 'menu' },
              ].map((p) => (
                <button
                  key={p.id}
                  type="button"
                  class="ph-tab"
                  data-tab={p.id}
                  aria-label={p.label}
                  aria-current={p.kind === 'page' && tab === p.id ? 'page' : undefined}
                  aria-expanded={p.kind === 'menu' ? (drawer ? 'true' : 'false') : undefined}
                  ref={p.kind === 'menu' ? menuBtn : undefined}
                  onClick={() => (p.kind === 'menu' ? (setOpenRow(null), drawer ? closeDrawer() : setDrawer(true)) : choose(p))}
                >
                  {Icon[p.id](p.kind === 'menu' ? drawer : tab === p.id)}
                  {p.dot ? <span class="ph-tab-dot" aria-label="needs you" /> : null}
                </button>
              ))
            : [
                ...(home ? [['home', 'Home']] : []),
                ['chats', 'Chats'],
                ['terminals', 'Terminals'],
                ['settings', 'Settings'],
              ].map(([id, label]) => (
                <button key={id} type="button" class="ph-tab" aria-label={label} aria-current={tab === id ? 'page' : undefined} onClick={() => (setOpenRow(null), setTab(id))}>
                  {Icon[id](tab === id)}
                </button>
              ))}
        </nav>
        {conductor ? (
          <button
            type="button"
            class="ph-voice"
            data-active={conductor.active ? 'true' : undefined}
            data-listening={!conductor.active && conductor.wake?.on && conductor.wake.state === 'listening' ? 'true' : undefined}
            data-alone={tab !== 'chats' ? 'true' : undefined}
            aria-label={conductor.active ? 'End voice session' : 'Talk to Conductor'}
            onClick={() => (conductor.active ? conductor.onHangUp?.() : conductor.onCall?.())}
          >
            {places ? Icon.mic : <PresenceIcon size={22} />}
          </button>
        ) : null}
        {tab === 'chats' ? (
          <button type="button" class="ph-compose" aria-label="New chat" onClick={onNew}>
            {Icon.compose}
          </button>
        ) : null}
      </div>

      <RowMenu menu={rowMenu} onClose={() => setRowMenu(null)} />
    </div>
  )
}
