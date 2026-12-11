// The desktop's places (appNav.js; Alex, 2026-12-11): a slim rail of places,
// always there (Rail); the sidebar beside it is the list of the place shown
// (the chats' PageSidebar, or TerminalsList), and the main area shows what is
// open in it. Pages over the main area: Settings, and Chats or Terminals with
// nothing open yet (an empty state). Home is HomeView. A phone shows the same
// places as screens of its home (PhoneHome).

import { useEffect, useState } from 'preact/hooks'
import { Notice, PLACE_ICON, SIDE_TOGGLE, TerminalRow, useRowActs, useShell, useTick, useUnread, withConductorDot } from './PageSidebar.jsx'
import { buildNav } from './navModel.js'
import { PresenceIcon } from '../conductor/CallBar.jsx'
import { settingsItems } from './appNav.js'
import './appPages.css'

const TITLES = { chats: 'Chats', terminals: 'Terminals', settings: 'Settings' }

/** One of the pages over the main area; props: PageSidebar's, plus id and menu. */
export function AppPage(props) {
  const { id } = props
  if (id === 'chats' || id === 'terminals') return <EmptyMain {...props} />
  return (
    <section class="app-page" data-page={id} aria-labelledby={`app-page-${id}`}>
      <header class="app-page-head">
        <h1 id={`app-page-${id}`} class="app-page-title">
          {TITLES[id]}
        </h1>
      </header>
      {id === 'settings' ? <SettingsPage {...props} /> : null}
    </section>
  )
}

/** Chats or Terminals with nothing open: what to do, in the main area. */
function EmptyMain({ id, onNew, actions = {} }) {
  const chats = id === 'chats'
  return (
    <section class="app-page app-empty" data-page={id}>
      <p class="app-empty-title">{chats ? 'No chat open' : 'No terminal open'}</p>
      <p class="app-empty-sub">{chats ? 'Pick one from the list, or start a new one.' : 'Pick one from the list, or open a new one.'}</p>
      {chats && onNew ? (
        <button type="button" class="app-page-btn" onClick={onNew}>
          New chat
        </button>
      ) : null}
      {!chats && actions.newTerminal ? (
        <button type="button" class="app-page-btn" onClick={() => actions.newTerminal()}>
          New terminal
        </button>
      ) : null}
    </section>
  )
}

/** The rail: the places, one icon and a word each; the Conductor's call and "Hey Jarvis" at the foot. */
export function Rail({ places, conductor = null, store, unread = null, machineName = () => '', approval = () => 'here', actions = {} }) {
  // The Conductor's chat has no row: its need marks its place.
  const shell = useShell(store)
  useUnread(unread)
  const nav = buildNav(shell, {
    deleting: (t) => !!actions.isDeleting?.(t.id),
    isUnread: (t) => unread?.isUnread(t) ?? false,
    hasNew: (t) => unread?.hasNew(t) ?? false,
    attentionSeen: (t) => unread?.attentionSeen(t) ?? false,
    machineName,
    approval: approval() || 'here',
  })
  return (
    <>
      <ul class="rail-places">
        {withConductorDot(places.list, nav.conductorNeedsYou).map((p) => (
          <li key={p.id}>
            <button type="button" class="rail-place nav-place" data-place={p.id} aria-current={places.current === p.id ? 'page' : undefined} title={p.label} onClick={() => places.go(p)}>
              <span class="rail-icon">{PLACE_ICON[p.id]}</span>
              <span class="rail-label">{p.label}</span>
              {p.dot ? <span class="nav-dot" aria-label="needs attention" /> : null}
            </button>
          </li>
        ))}
      </ul>
      {conductor ? (
        <div class="rail-foot">
          <button
            type="button"
            class="rail-place nav-call"
            data-active={conductor.active ? 'true' : undefined}
            title={conductor.active ? 'End the call with the Conductor' : 'Talk to the Conductor'}
            aria-label={conductor.active ? 'End voice session' : 'Talk to Conductor'}
            onClick={() => (conductor.active ? conductor.onHangUp?.() : conductor.onCall?.())}
          >
            <span class="rail-icon">
              <PresenceIcon size={16} />
            </span>
            <span class="rail-label">{conductor.active ? 'End call' : 'Talk'}</span>
          </button>
          {conductor.wake ? (
            <button
              type="button"
              class="rail-place nav-wake"
              aria-pressed={conductor.wake.on ? 'true' : 'false'}
              data-state={conductor.wake.state}
              title={conductor.wake.on ? 'Listening for "Hey Jarvis" on this device. Click to stop.' : 'Say "Hey Jarvis" to wake the Conductor: this device listens for the phrase locally.'}
              aria-label={conductor.wake.on ? 'Stop listening for Hey Jarvis' : 'Listen for Hey Jarvis'}
              onClick={() => conductor.wake.toggle()}
            >
              <span class="rail-icon">
                <span class="nav-wake-dot" aria-hidden="true" />
              </span>
              <span class="rail-label">{conductor.wake.state === 'loading' ? 'Starting…' : 'Jarvis'}</span>
            </button>
          ) : null}
        </div>
      ) : null}
    </>
  )
}

/** The Terminals place's sidebar: the open terminals, New terminal, and the workspaces that outlived the page. */
export function TerminalsList({ terminals, onOpenTerminal, onCloseTerminal, actions = {}, resumable = null, getSelected, onToggle = null }) {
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
    <nav class="nav" aria-label="Terminals" data-list="terminals">
      <div class="nav-head">
        {onToggle ? (
          <button type="button" class="nav-icon nav-toggle" aria-label="Hide the sidebar" title="Hide the sidebar (Ctrl+B)" onClick={onToggle}>
            {SIDE_TOGGLE}
          </button>
        ) : null}
        <span class="nav-app">Terminals</span>
        {actions.newTerminal ? (
          <button type="button" class="nav-icon nav-new" aria-label="New terminal" title="New terminal" onClick={() => actions.newTerminal()}>
            +
          </button>
        ) : null}
      </div>
      <div class="nav-scroll">
      {terms.length ? (
        <ul class="nav-list app-page-list">
          {terms.map((t) => (
            <TerminalRow key={t.id} term={t} selected={t.id === selected} onOpen={onOpenTerminal} onClose={onCloseTerminal} onRename={actions.renameTerminal ? (id, name) => tried(actions.renameTerminal(id, name)) : null} onMoveToChat={actions.moveTerminalToChat ?? null} />
          ))}
        </ul>
      ) : (
        <p class="nav-empty">No terminals open.</p>
      )}
      {detached.length ? (
        <section class="nav-shelf app-page-section" data-section="detached">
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
      </div>
      <Notice notice={notice} />
    </nav>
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
