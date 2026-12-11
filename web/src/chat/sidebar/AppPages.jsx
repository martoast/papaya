// The desktop's pages over the main area (appNav.js; Alex, 2026-12-11): Chats,
// Terminals and Settings, each with its own address. Home is HomeView. A
// phone shows the same places as screens of its home (PhoneHome).
//
// - Chats: every chat, searchable, with Working and Settled, the same rows
//   (and row actions) as the sidebar's.
// - Terminals: the open terminal sessions, New terminal, and the workspaces
//   that outlived the page (Resume, Resume all).
// - Settings: "Hey Jarvis", Appearance and the page's other controls.

import { useEffect, useState } from 'preact/hooks'
import { buildNav } from './navModel.js'
import { ChatRow, Notice, SlimRow, TerminalRow, useConnectionPhase, useRowActs, useShell, useTick, useUnread } from './PageSidebar.jsx'
import { settingsItems } from './appNav.js'
import './appPages.css'

const TITLES = { chats: 'Chats', terminals: 'Terminals', settings: 'Settings' }

/** One of the pages; props: PageSidebar's, plus id, terminals, resumable and menu. */
export function AppPage(props) {
  const { id } = props
  return (
    <section class="app-page" data-page={id} aria-labelledby={`app-page-${id}`}>
      <header class="app-page-head">
        <h1 id={`app-page-${id}`} class="app-page-title">
          {TITLES[id]}
        </h1>
        {id === 'chats' && props.onNew ? (
          <button type="button" class="app-page-btn" onClick={props.onNew}>
            New chat
          </button>
        ) : null}
        {id === 'terminals' && props.actions?.newTerminal ? (
          <button type="button" class="app-page-btn" onClick={() => props.actions.newTerminal()}>
            New terminal
          </button>
        ) : null}
      </header>
      {id === 'chats' ? <ChatsPage {...props} /> : id === 'terminals' ? <TerminalsPage {...props} /> : id === 'settings' ? <SettingsPage {...props} /> : null}
    </section>
  )
}

function ChatsPage({ store, unread = null, onOpen, machineName, connection = null, approval = () => 'here', actions = {} }) {
  const shell = useShell(store)
  useUnread(unread)
  useTick(1000)
  const phase = useConnectionPhase(connection)
  const [query, setQuery] = useState('')
  const [settledOpen, setSettledOpen] = useState(false)
  const { act, notice } = useRowActs(actions)
  const now = Date.now()
  const shown = buildNav(shell, {
    deleting: (t) => !!actions.isDeleting?.(t.id),
    isUnread: (t) => unread?.isUnread(t) ?? false,
    hasNew: (t) => unread?.hasNew(t) ?? false,
    attentionSeen: (t) => unread?.attentionSeen(t) ?? false,
    machineName,
    query,
    selected: null,
    connection: phase,
    approval: approval() || 'here',
    now,
  })
  const empty = shell.seq !== null && !shown.rows.length && !shown.working.length && !shown.settled.length
  return (
    <div class="app-page-body">
      <label class="app-page-search">
        <input type="search" placeholder="Search chats" aria-label="Search all chats" value={query} onInput={(e) => setQuery(e.currentTarget.value)} onKeyDown={(e) => e.key === 'Escape' && setQuery('')} />
      </label>
      {shell.seq === null ? <p class="app-page-empty">Loading…</p> : null}
      {empty ? <p class="app-page-empty">{query ? `No chats matching “${query}”.` : 'No chats yet.'}</p> : null}
      {shown.rows.length ? (
        <ul class="nav-list app-page-list">
          {shown.rows.map((r) => (
            <ChatRow key={r.id} row={r} selected={false} onOpen={onOpen} now={now} act={act} />
          ))}
        </ul>
      ) : null}
      {shown.working.length ? (
        <section class="app-page-section" data-section="working">
          <h2 class="app-page-sub">Working</h2>
          <ul class="nav-list app-page-list">
            {shown.working.map((r) => (
              <ChatRow key={r.id} row={r} selected={false} onOpen={onOpen} now={now} act={act} />
            ))}
          </ul>
        </section>
      ) : null}
      {shown.settled.length ? (
        <section class="app-page-section" data-section="settled">
          <button type="button" class="app-page-sub app-page-toggle" aria-expanded={settledOpen || query ? 'true' : 'false'} onClick={() => setSettledOpen((o) => !o)}>
            Settled ({shown.settled.length})
          </button>
          {settledOpen || query ? (
            <ul class="nav-list app-page-list">
              {shown.settled.map((r) => (
                <SlimRow key={r.id} row={r} selected={false} onOpen={onOpen} act={act} />
              ))}
            </ul>
          ) : null}
        </section>
      ) : null}
      <Notice notice={notice} />
    </div>
  )
}

function TerminalsPage({ terminals, onOpenTerminal, onCloseTerminal, actions = {}, resumable = null, getSelected }) {
  useTick(1000) // the terminals' states
  const { tried, notice } = useRowActs(actions)
  const terms = terminals()
  const [detached, setDetached] = useState([])
  const loadDetached = () =>
    resumable
      ?.list()
      .then((l) => setDetached(Array.isArray(l) ? l : []))
      .catch(() => setDetached([]))
  useEffect(() => {
    loadDetached()
  }, [terms.length])
  const selected = getSelected?.() ?? ''
  return (
    <div class="app-page-body">
      {terms.length ? (
        <ul class="nav-list app-page-list">
          {terms.map((t) => (
            <TerminalRow key={t.id} term={t} selected={t.id === selected} onOpen={onOpenTerminal} onClose={onCloseTerminal} onRename={actions.renameTerminal ? (id, name) => tried(actions.renameTerminal(id, name)) : null} onMoveToChat={actions.moveTerminalToChat ?? null} />
          ))}
        </ul>
      ) : (
        <p class="app-page-empty">No terminals open.</p>
      )}
      {detached.length ? (
        <section class="app-page-section" data-section="detached">
          <div class="app-page-sub-row">
            <h2 class="app-page-sub">Still running</h2>
            <button type="button" class="app-page-link" onClick={() => Promise.resolve(resumable?.resumeAll()).then(loadDetached)}>
              Resume all
            </button>
          </div>
          <ul class="nav-list app-page-list">
            {detached.map((w) => (
              <li key={w.name} class="nav-li">
                <button type="button" class="nav-slim app-page-detached" onClick={() => Promise.resolve(resumable?.resume(w)).then((s) => (s?.id ? onOpenTerminal(s.id) : null, loadDetached()))}>
                  <span class="nav-slim-title">{w.label}</span>
                  <span class="nav-time">
                    {w.host} · {w.windows} window{w.windows === 1 ? '' : 's'}
                  </span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      <Notice notice={notice} />
    </div>
  )
}

function SettingsPage({ menu, conductor = null }) {
  const items = settingsItems(menu())
  return (
    <div class="app-page-body">
      <ul class="app-settings">
        {conductor?.wake ? (
          <li>
            <button type="button" class="app-setting" role="switch" aria-checked={conductor.wake.on ? 'true' : 'false'} data-state={conductor.wake.state} onClick={() => conductor.wake.toggle()}>
              <span class="app-setting-text">
                “Hey Jarvis”
                <span class="app-setting-sub">{conductor.wake.state === 'loading' ? 'Starting…' : conductor.wake.on ? 'Listening on this device' : 'Say it to call the Conductor'}</span>
              </span>
              <span class="app-switch" aria-hidden="true" />
            </button>
          </li>
        ) : null}
        {items.map((m) => (
          <li key={m.id}>
            <button type="button" class="app-setting" data-menu={m.id} onClick={m.onSelect}>
              <span class="app-setting-text">{m.id === 'themes' ? 'Appearance' : m.label}</span>
              {m.dot ? <span class="nav-dot" aria-label="needs attention" /> : null}
              <span class="app-setting-chevron" aria-hidden="true">
                ›
              </span>
            </button>
          </li>
        ))}
      </ul>
    </div>
  )
}
