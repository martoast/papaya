// The phone's home with chat on (18-mobile 18.1, 18.2; audit B1–B10): T3's
// phone app, in our code and look. A full-screen page under a header whose
// title is the connection's state when it is not open; three tabs in a
// floating glass bar at the bottom (Chats, Terminals, Settings) with the
// round Compose button beside it on Chats.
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
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { buildNav, elapsed } from './navModel.js'
import { useShell, useTick, useUnread, useConnectionPhase, STATUS_ICON, KIND, BASE_TITLE } from './PageSidebar.jsx'
import { dragState, release, ACTION_W } from './swipeModel.js'
import { openThemeSheet } from '../sheet/ThemeSheet.jsx'
import { findConductor, voiceStateLabel } from '../conductor/conductor.js'
import { PresenceIcon } from '../conductor/CallBar.jsx'

const LONG_PRESS_MS = 500
const TAB_KEY = 'papaya.phone.tab'

const svg = (size, children, extra = {}) => (
  <svg viewBox="0 0 24 24" width={size} height={size} fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" {...extra}>
    {children}
  </svg>
)
const Icon = {
  chats: (on) => svg(24, <path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H10l-4.5 4v-4h0A1.5 1.5 0 0 1 4 14.5z" fill={on ? 'currentColor' : 'none'} />),
  terminals: (on) => svg(24, <><rect x="3" y="4" width="18" height="16" rx="3" fill={on ? 'currentColor' : 'none'} /><path d="m7.5 9.5 3 2.5-3 2.5M12.5 15h4" stroke={on ? 'var(--ph-bg)' : 'currentColor'} /></>),
  settings: (on) => svg(24, <><circle cx="12" cy="12" r="3.2" /><path d="M12 2.8v2.4M12 18.8v2.4M4.2 7.5l2.1 1.2M17.7 15.3l2.1 1.2M4.2 16.5l2.1-1.2M17.7 8.7l2.1-1.2" /><circle cx="12" cy="12" r="6.6" fill={on ? 'currentColor' : 'none'} fill-opacity={on ? 0.18 : 0} /></>),
  compose: svg(22, <><path d="M11 4H6.5A2.5 2.5 0 0 0 4 6.5v11A2.5 2.5 0 0 0 6.5 20h11a2.5 2.5 0 0 0 2.5-2.5V13" /><path d="m17.5 3.5 3 3L12 15H9v-3z" /></>),
  search: svg(20, <><circle cx="10.5" cy="10.5" r="6" /><path d="m15 15 5 5" /></>),
  close: svg(18, <path d="M6 6l12 12M18 6 6 18" />),
  machine: svg(13, <><rect x="3" y="4" width="18" height="12" rx="2" /><path d="M8 20h8M12 16v4" /></>),
  offline: svg(15, <><path d="M2 8.5a15 15 0 0 1 4.2-2.6M9.6 5.2A15 15 0 0 1 22 8.5M5 12a10 10 0 0 1 3.4-2M12.6 9.4A10 10 0 0 1 19 12M8.5 15.5a5 5 0 0 1 7 0M12 19h0M3 3l18 18" /></>),
  settle: svg(15, <path d="m5 12.5 4.5 4.5L19 7.5" />),
  chevron: svg(14, <path d="m9 6 6 6-6 6" />),
  term: svg(18, <><rect x="3" y="4" width="18" height="16" rx="3" /><path d="m7.5 9.5 3 2.5-3 2.5M12.5 15h4" /></>),
}

function readTab(storage) {
  try {
    const t = storage?.getItem(TAB_KEY)
    return t === 'terminals' || t === 'settings' ? t : 'chats'
  } catch {
    return 'chats'
  }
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
    act.prefetch?.(row) // the load starts with the press, before the page opens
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
  const onPointerUp = () => {
    const d = drag.current
    drag.current = null
    if (!d) return
    clearTimeout(d.timer)
    if (!d.horizontal) return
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
              <span class="ph-title">{row.title}</span>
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

/**
 * @param {object} p  PageSidebar's props, plus resumable: {list, resume, resumeAll}|null and storage
 */
export function PhoneHome({ store, unread = null, getSelected, onOpen, onNew, terminals, onOpenTerminal, onCloseTerminal, machineName, menu, connection = null, approval = () => 'here', actions = {}, resumable = null, storage = globalThis.localStorage, conductor = null }) {
  const shell = useShell(store)
  useUnread(unread)
  const phase = useConnectionPhase(connection)
  useEffect(() => {
    if (shell.seq !== null) unread?.adopt(shell.threads)
  }, [shell])
  useTick(1000)
  const selected = getSelected()
  useEffect(() => {
    const t = shell.threads.find((x) => x.id === selected)
    if (t?.attention) unread?.seeAttention(t)
  }, [shell, selected])

  const [tab, setTabState] = useState(() => readTab(storage))
  const setTab = (t) => {
    setTabState(t)
    try {
      storage?.setItem(TAB_KEY, t)
    } catch {
      // per page only
    }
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
  const now = Date.now()
  const deleting = (t) => !!actions.isDeleting?.(t.id)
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
  const conductorThread = findConductor(shell.threads)
  const regularRows = conductorThread ? shown.rows.filter((r) => r.id !== conductorThread.id) : shown.rows
  const workingRows = conductorThread ? shown.working.filter((r) => r.id !== conductorThread.id) : shown.working
  const showConductor = Boolean(conductor) && (!query || (conductorThread?.name || 'Conductor').toLowerCase().includes(query.trim().toLowerCase()))
  const terms = terminals()
  const settings = menu().filter((m) => !m.hidden)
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
      ...(act.del ? [{ id: 'delete', label: 'Delete', danger: true, run: () => act.del(row) }] : []),
    ]
    setOpenRow(null)
    setRowMenu({ title: row.title, items, top: (r?.bottom ?? 120) + 8 })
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
  const title = tab === 'terminals' ? 'Terminals' : tab === 'settings' ? 'Settings' : BASE_TITLE
  const empty = shell.seq !== null && !shown.rows.length && !shown.working.length && !shown.settled.length
  const loading = shell.seq === null

  return (
    <div class="ph" data-tab={tab}>
      <header class="ph-head">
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

      <div class="ph-pane" data-pane="chats" hidden={tab !== 'chats'} onScroll={onScroll}>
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
                <PresenceIcon size={14} />
                <span>{conductor.active ? 'Done' : 'Talk'}</span>
              </button>
              {conductor.wake ? (
                <button
                  type="button"
                  class="cond-wake-pill"
                  aria-pressed={conductor.wake.on ? 'true' : 'false'}
                  data-state={conductor.wake.state}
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
        <ul class="ph-list">
          {regularRows.map((r) => (
            <PhoneRow {...rowProps(r)} />
          ))}
        </ul>
        {workingRows.length ? (
          <Shelf id="working" label="Working" count={workingRows.length} open={workingOpen} onToggle={() => setWorkingOpen((o) => !o)}>
            {workingRows.map((r) => (
              <PhoneRow {...rowProps(r)} />
            ))}
          </Shelf>
        ) : null}
        {shown.settled.length ? (
          <Shelf id="settled" label="Settled" count={shown.settled.length} open={settledOpen} onToggle={() => setSettledOpen((o) => !o)}>
            {shown.settled.slice(0, settledShown).map((r) => (
              <PhoneRow {...rowProps(r, true)} />
            ))}
            {shown.settled.length > settledShown ? (
              <li class="ph-li">
                <button type="button" class="ph-more" onClick={() => setSettledShown((n) => n + 25)}>
                  Show more ({shown.settled.length - settledShown} settled hidden)
                </button>
              </li>
            ) : null}
          </Shelf>
        ) : null}
      </div>

      <div class="ph-pane" data-pane="terminals" hidden={tab !== 'terminals'}>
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

      <div class="ph-pane" data-pane="settings" hidden={tab !== 'settings'}>
        <ul class="ph-group">
          {settings.map((m) => (
            <li key={m.id}>
              <button
                type="button"
                class="ph-setting"
                data-menu={m.id}
                onClick={
                  m.id === 'themes'
                    ? openThemeSheet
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

      <div class="ph-dock">
        <nav class="ph-tabbar" aria-label="Sections">
          {[
            ['chats', 'Chats'],
            ['terminals', 'Terminals'],
            ['settings', 'Settings'],
          ].map(([id, label]) => (
            <button key={id} type="button" class="ph-tab" aria-label={label} aria-current={tab === id ? 'page' : undefined} onClick={() => (setOpenRow(null), setTab(id))}>
              {Icon[id](tab === id)}
            </button>
          ))}
        </nav>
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
