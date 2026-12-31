// The production entry of chat: loaded by main.js only when /api/capabilities
// says chat is on, so a hub without chat never loads any of this.
//
// - One ChatSocket to /ws/chat for the page. connection.js keeps it open on
//   the page's shared reconnect policy, and every chat tab shares it.
// - Tab kind 'chat' (ChatTab on that socket, the hub's item and history
//   loaders by default).
// - + starts a chat: the machine list in a sheet (or at once with one
//   machine). The threads are listed in every chat window's sidebar.
// - The open chat tabs, remembered in this browser and put back on a reload
//   (each only while the hub still lists its thread).

import { h, render } from 'preact'
import { createSocket } from './socket.js'
import { ChatTab } from './tab.js'
import { chatPage, prefetchThread, homeKit } from './index.js'
import { HomeView } from './home/HomeView.jsx'
import * as threadCache from './threadCache.js'
import { setForeground, setHomeFront } from './foreground.js'
import { NewThread, LazyImportSession, fetchAccounts, fetchHosts, seedAccountsHeld, startOn } from './sidebar/NewThread.jsx'
import { swapLead } from './projects/projects.js'
import { LazyErrorNotice, openThemeSheetLazy } from './lazyFallback.jsx'
import { agentChoices } from './sidebar/newThread.js'
import { lastMachine, machineChoices } from './sidebar/newThread.js'
import { tabIdFor, sessionFor, recallChatTabs, rememberChatTabs, recentThreads, recallSelected, rememberSelected, rememberThreadMachine, machineNameOf } from './liveState.js'
import { PageSidebar } from './sidebar/PageSidebar.jsx'
import { AppPage, Rail, TerminalsList } from './sidebar/AppPages.jsx'
import { pageOfPath, pathOfPage, places as placesFor } from './sidebar/appNav.js'
import { createFrame } from './frame.js'
import { isDeleting } from './sidebar/navModel.js'
import { hasMachineKey } from './machineName.js'
import { ensureConductor, findConductor, isConductor } from './conductor/conductor.js'
import { createVoiceClient } from './conductor/voiceClient.js'
import { CallBar } from './conductor/CallBar.jsx'
import { chime, createWakeListener } from './conductor/wakeListener.js'
import { createWakeMode } from './conductor/wakeMode.js'

export { tabIdFor, sessionFor, recallChatTabs, rememberChatTabs, recentThreads } from './liveState.js'

function socketUrl(loc = location) {
  return `${loc.protocol === 'https:' ? 'wss' : 'ws'}://${loc.host}/ws/chat`
}

/**
 * Starts chat on the page.
 * @param {{tabs: import('../tabs.js').TabManager, overlays: HTMLElement,
 *   adopt?: (session: object, o?: {activate?: boolean}) => void, notice?: (msg: string, kind?: string) => void,
 *   surface?: HTMLElement|null, sideMenu?: () => object[], headerMenu?: () => object[], closeTerminal?: ((id: string) => void)|null}} o
 *   surface: the page's main surface; with it, the page gets its frame (frame.js) and the
 *   sidebar is the only navigation (one chat shown at a time, no tab strip). sideMenu: the
 *   page's controls for the sidebar's foot; headerMenu: those for the chat header's overflow.
 */
// ?wake-threshold=0.6: try another wake-word sensitivity on this page
// (0.3-0.99; the default is WAKE_THRESHOLD).
function wakeThresholdParam() {
  const v = Number(new URLSearchParams(globalThis.location?.search ?? '').get('wake-threshold'))
  return v >= 0.3 && v <= 0.99 ? v : undefined
}

export function startChat({ tabs, overlays, adopt = (s, o) => tabs.add(s, o), notice = () => {}, storage = globalThis.localStorage, surface = null, sideMenu = () => [], headerMenu = () => [], closeTerminal = null, terminals = null, openSetupTerminal = null, renameTerminal = null, newTerminal = null, resumable = null, earlySocket = null, caps = null }) {
  if (caps) seedAccountsHeld(caps)
  const socket = createSocket({ url: socketUrl(), early: earlySocket })
  let page = null
  try {
  page = chatPage(socket)
  const voice = createVoiceClient({ socket })
  const frame = surface ? createFrame({ surface, storage }) : null
  const side = frame?.side ?? null
  const railHost = frame?.rail ?? null
  const nav = !!side
  const menu = headerMenu
  // Home's state (renderHome below), declared before anything can read it.
  // homeHold: the page is opening on Home; until the person opens something
  // (a chat, a terminal, New chat), a chat coming to the front by itself
  // (the one restored behind Home) does not hide it.
  let homeHold = true
  // The page in front (appNav.js): the address names it, so a reload comes
  // back to it (a phone's test may open on one of its screens:
  // window.__papayaPhoneTab, the browser tests' hook).
  const phoneAtStart = globalThis.matchMedia?.('(max-width: 767px)')?.matches === true
  // (The hook names the place a test opens on, phone or desktop.)
  const phoneStart = globalThis.__papayaPhoneTab || ''
  let current = ['chats', 'terminals', 'settings', 'home'].includes(phoneStart) ? phoneStart : pageOfPath(globalThis.location?.pathname) || 'home'
  // One state for both layouts (Sol): the page (current) and whether it is in
  // front (pageFront) or a chat or terminal is. A desktop shows the page over
  // its main area (Home: homeOn; another: deskPage), a phone as its home
  // screen (view 'home'); applySurface derives them, also when the width
  // crosses the phone breakpoint.
  let pageFront = true
  let homeOn = nav && !phoneAtStart && current === 'home'
  let homeHost = null
  // A desktop's other page over the main area ('' when none): Chats,
  // Terminals or Settings (sidebar/AppPages.jsx).
  let deskPage = nav && !phoneAtStart && current !== 'home' ? current : ''
  let pageHost = null
  const kit = homeKit(socket)
  const threadById = (id) => page.store.selectShell().threads.find((t) => t.id === id) ?? null
  // A thread chosen in a chat window's own list opens in its own tab.
  const openById = (id) => {
    const t = threadById(id)
    if (t && !deleting(t)) openThread(t)
  }

  const resolveConductorThread = async () => {
    const existing = findConductor(page.store.selectShell().threads)
    if (existing) return existing
    const hosts = await fetchHosts().catch(() => null)
    const { thread, machine } = await ensureConductor({
      threads: page.store.selectShell().threads,
      machines: page.store.selectShell().machines ?? [],
      hosts,
      storage,
    })
    if (machine) rememberThreadMachine(thread.id, machine, storage)
    return thread
  }

  const openConductor = async () => {
    try {
      const t = await resolveConductorThread()
      if (t) openThread(t)
    } catch (err) {
      notice(err?.message || 'Could not open Conductor.', 'error')
    }
  }

  // Must invoke voice.startCall synchronously inside the tap handler for iOS Safari.
  // Keep the person's current chat in front when they already have one open, so
  // waking Jarvis never yanks them away from what they are reading.
  const callConductor = (opts) => {
    voice.startCall(async () => {
      const t = await resolveConductorThread()
      if (t) openThread(t, { focus: false, activate: !tabs.active })
      return t?.id || ''
    }, opts)
  }

  // Wake mode: "Hey Jarvis" wakes the Conductor (on-device; see wakeMode.js).
  let wake = null
  const wakeListener = createWakeListener({
    threshold: wakeThresholdParam(),
    onWake: () => {},
    onState: () => {
      wake?.notify?.()
      renderSide()
    },
  })
  wake = createWakeMode({
    voice,
    call: (o) => callConductor(o),
    listener: wakeListener,
    storage,
    onChange: () => renderSide(),
    onError: (msg) => notice(msg, 'error'),
    chime: () => chime(),
  })

  const conductorCall = {
    isActive: () => voice.getState().active,
    subscribe: (fn) => voice.subscribe(fn),
    onCall: callConductor,
    onHangUp: () => voice.hangUp('you'),
  }

  // Docked CallBar above the page surface (pushes sidebar & chat down cleanly, never overlaps).
  const dockHost = document.createElement('div')
  dockHost.className = 'cond-dock-host'
  if (surface?.parentElement) surface.parentElement.insertBefore(dockHost, surface)
  else document.body.prepend(dockHost)
  render(
    h(CallBar, {
      voice,
      store: page.store,
      wake,
      machineName: (t) => machineNameOf(t, storage),
      onOpenThread: openById,
      onRetryCall: callConductor,
    }),
    dockHost,
  )
  // Chats whose deletion the hub accepted but has not finished (a 202): kept
  // here from the answer until the shell drops them, so the row is muted at
  // once; the shell's own marker covers a reload and the other devices.
  const deletingHere = new Set()
  const deleting = (t) => isDeleting(t, (x) => deletingHere.has(x.id))
  // Chat terminals the hub lists, by thread, until their chat's tab exists.
  const pendingTerminals = new Map()
  const attachPending = (tab) => {
    const pending = pendingTerminals.get(tab.session.threadId)
    if (pending) {
      pendingTerminals.delete(tab.session.threadId)
      queueMicrotask(() => tab.attachTerminal(pending))
    }
    return tab
  }

  /** A chat's own terminal session (from the session list): into its chat when that is open. */
  function adoptTerminal(session) {
    const tab = tabs.get(tabIdFor(session.thread))
    if (tab?.attachTerminal) tab.attachTerminal(session)
    else pendingTerminals.set(session.thread, session)
  }
  // Phone: the sidebar is the home screen; a chat or terminal opens over it.
  let sidePending = false
  const setView = (v) => {
    if (!nav) return
    const was = document.body.dataset.view
    document.body.dataset.view = v
    // A phone leaving its home leaves Home at once: nothing on it answers.
    if (v !== 'home' && phone?.matches) setHomeFront(null)
    document.body.dataset.main = tabs.active?.kind === 'chat' ? 'chat' : tabs.active ? 'terminal' : ''
    syncForeground()
    // The phone's Home (PhoneHome) is in front only while the home view is:
    // it hears the change (after this turn, once the page is built).
    if (was !== v && !sidePending) {
      sidePending = true
      queueMicrotask(() => { if (sidePending) renderSide() })
    }
  }
  // The chat in front (foreground.js): the active chat page, unless a phone
  // shows its home over it. Only it may answer a request (Sol).
  const phone = globalThis.matchMedia?.('(max-width: 767px)')
  function syncForeground() {
    const front = [...(tabs.tabs?.values?.() ?? [])].map((e) => e.tab).find((t) => t?.kind === 'chat' && t.active)
    // Home over the main area (desktop) also hides the chat behind it.
    const homeOver = (!!nav && !!phone?.matches && document.body.dataset.view === 'home') || deskHomeShown() || deskPageShown()
    setForeground(front && !homeOver ? front.session.threadId : null)
    // The pages under the phone's home are inert, not only hidden: focus left
    // in one (some browsers keep it on a hidden element) goes, and none can
    // come back while the home is in front.
    const stack = document.getElementById('stack')
    if (stack) {
      // The pages under Home are inert; Home itself (inside the stack on a
      // desktop) is not.
      const phoneHome = !!nav && !!phone?.matches && document.body.dataset.view === 'home'
      for (const el of stack.children) {
        const under = el !== homeHost && el !== pageHost && homeOver
        if (under && el.contains(document.activeElement)) document.activeElement.blur()
        // A page not in front stays inert as it set itself (tab.js).
        el.inert = under || el.dataset.active === 'false'
      }
      stack.inert = phoneHome
    }
  }
  phone?.addEventListener?.('change', syncForeground)
  // A terminal on a phone has no chat header: a way back to the list.
  if (surface) {
    const back = document.createElement('button')
    back.type = 'button'
    back.className = 'side-back'
    back.textContent = '‹ Chats'
    back.addEventListener('click', () => showPage(current))
    surface.append(back)
    // The terminal page's way to the theme (the owner): the same sheet.
    const look = document.createElement('button')
    look.type = 'button'
    look.className = 'side-theme'
    look.setAttribute('aria-label', 'Appearance')
    // A palette, drawn with DOM calls (no HTML strings in the chat code).
    const NS = 'http://www.w3.org/2000/svg'
    const icon = document.createElementNS(NS, 'svg')
    for (const [k, v] of Object.entries({ viewBox: '0 0 24 24', width: '18', height: '18', fill: 'none', stroke: 'currentColor', 'stroke-width': '1.8', 'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true' })) icon.setAttribute(k, v)
    const shape = (tag, attrs) => {
      const el = document.createElementNS(NS, tag)
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
      icon.append(el)
    }
    shape('path', { d: 'M12 3a9 9 0 1 0 0 18c1.1 0 1.6-.8 1.6-1.6 0-.5-.2-.9-.5-1.2-.3-.3-.5-.7-.5-1.2 0-.9.7-1.6 1.6-1.6H16a5 5 0 0 0 5-5c0-4-4-7.4-9-7.4z' })
    for (const [cx, cy] of [[7.5, 11.5], [10.5, 7.5], [15.5, 8.5]]) shape('circle', { cx: String(cx), cy: String(cy), r: '1' })
    look.append(icon)
    look.addEventListener('click', () => {
      openThemeSheetLazy(notice)
    })
    surface.append(look)
  }
  tabs.registerKind(
    'chat',
    (session, callbacks) =>
      attachPending(new ChatTab(session, { ...callbacks, socket, openThread: openById, navOutside: nav, onFront: () => {
        // A chat page coming to the front (opened by any path: a row, New
        // chat, a link) hides Home.
        // Not while the page is still opening on Home (homeHold): the chat
        // restored behind Home comes to the front a moment later on its own.
        // Nor when the page brought it forward itself (behind a page, or the
        // next tab after a close): only what the person opens hides a page (Sol).
        if (tabs.get(session.id)?.active && !homeHold && !quiet) hidePages()
        syncForeground()
      }, onHome: nav ? () => showPage(current) : null, menu: nav ? menu : null, terminals, conductorCall })),
  )

  /** What the main area shows: a thread id or a terminal's id. */
  const selected = () => {
    const a = tabs.active
    return a ? (a.kind === 'chat' ? a.session.threadId : a.id) : ''
  }

  const KEEP_CHAT_PAGES = 4
  let recentChats = []

  // A chat's last settled state, kept in this browser (threadCache.js): it
  // paints a chat the store has nothing for, then the hub catches it up.
  // Off for now (Sol): every load deletes what earlier builds kept.
  if (!threadCache.ENABLED) threadCache.purge()
  let lastScroll = 0
  document.addEventListener('scroll', () => (lastScroll = Date.now()), { capture: true, passive: true })
  const saving = new Map() // threadId -> timer
  const watched = new Set()
  const keep = (id) => {
    clearTimeout(saving.get(id))
    saving.set(
      id,
      setTimeout(() => {
        saving.delete(id)
        // Not while the person scrolls: try again when they stop.
        if (Date.now() - lastScroll < 800) return keep(id)
        const state = page.store.selectThreadState(id)
        if (state?.closed === 'forbidden' || state?.closed === 'not_found' || state?.thread?.attention?.kind === 'quarantined') threadCache.forget(id)
        else if (state) threadCache.save(state)
      }, 1500),
    )
  }
  // The copies belong to one person on one enrolled device: another login
  // (the hello's login when the hub sends it, else the owner the threads in
  // the shell share), or this device no longer enrolled, clears them all.
  let cacheWho = ''
  const checkWho = () => {
    const threads = page.store.selectShell().threads ?? []
    const owners = new Set(threads.map((t) => t.owner).filter(Boolean))
    const caps = socket.capabilities?.() ?? {}
    // A hub that sends login is the only word on it ("" in a paused hello: wait);
    // an older one: the owner the threads share.
    const login = 'login' in caps ? caps.login : owners.size === 1 ? [...owners][0] : ''
    if (login && login !== cacheWho) {
      cacheWho = login
      threadCache.owner(login)
    }
  }
  page.store.subscribeShell(checkWho)
  let wasEnrolled = null
  socket.watchCapabilities?.((caps) => {
    const a = caps?.approval
    if (!a) return
    const enrolled = a === 'here' || a === 'confirm' || a === 'paused'
    if (wasEnrolled === true && !enrolled) threadCache.clearAll()
    wasEnrolled = enrolled
    checkWho()
  })
  const watchForCache = (id) => {
    if (watched.has(id)) return
    watched.add(id)
    page.store.subscribe(id, () => keep(id))
  }

  // While the page itself moves its tabs (a chat restored or replaced behind
  // a page, the next tab after a close), a chat coming forward is not the
  // person opening it: it hides no page.
  let quiet = false
  const quietly = (fn) => {
    const was = quiet
    quiet = true
    try {
      return fn()
    } finally {
      quiet = was
    }
  }

  /** Opens the thread's chat (one at a time with the page's sidebar), or brings it forward. */
  // behind: brought to the front of the stack but under Home (the page's
  // restore): the visible surface (Home, the phone's home) does not change.
  function openThread(thread, { focus = true, machineName = '', activate = true, behind = false } = {}) {
    if (focus && activate && !behind) homeHold = false // the person opened it
    threadCache.paint(page.store, thread.id)
    watchForCache(thread.id)
    if (machineName) rememberThreadMachine(thread.id, machineName, storage)
    const session = sessionFor(thread, machineName || machineNameOf(thread, storage))
    const existing = tabs.get(session.id)
    const move = () => {
      if (existing) {
        if (activate) tabs.activate(session.id)
      } else adopt(session, { activate })
    }
    if (!existing && tabs.atLimit) {
      notice('maximum sessions open', 'error')
      return null
    }
    if (behind) quietly(move)
    else move()
    const tab = tabs.get(session.id)
    // The last few chat pages stay mounted, hidden and paused, so going back
    // to one is instant with its scroll and draft as left (T3 keeps one screen
    // and swaps it); older ones close (their threads stay in the store).
    if (nav && activate) {
      recentChats = [session.id, ...recentChats.filter((x) => x !== session.id && tabs.get(x))]
      for (const id of recentChats.slice(KEEP_CHAT_PAGES)) quietly(() => tabs.close(id))
      recentChats = recentChats.slice(0, KEEP_CHAT_PAGES)
    }
    if (activate && nav && !behind) {
      rememberSelected(thread.id, storage)
      // A desktop's place follows what opens: the Conductor's chat is its
      // own place; any other chat is in Chats (its list beside it).
      if (!phone?.matches) current = isConductor(thread) ? 'conductor' : 'chats'
      hidePages()
      setView('main')
      renderSide()
    } else if (behind) {
      syncForeground() // under Home: not the chat in front
      renderSide()
    }
    if (focus && activate && !behind) requestAnimationFrame(() => tab?.focus())
    return tab
  }

  function openTerminal(id) {
    homeHold = false
    tabs.activate(id)
    if (!phone?.matches) current = 'terminals'
    hidePages()
    setView('main')
    renderSide()
  }

  // Home (home/HomeView.jsx; Alex, 2026-12-10): on a desktop with the page's
  // sidebar, a page over the main area, shown when the page opens and from
  // the sidebar's Home row; opening a chat or a terminal hides it. A phone
  // shows Home as the first tab of its home screen (PhoneHome) instead.
  function deskHomeShown() {
    return homeOn && !!homeHost && !phone?.matches && document.visibilityState !== 'hidden'
  }
  function renderHome() {
    if (!nav) return
    if (!homeHost) {
      // Inside the stack, over its pages: it sits beside the sidebar as they do.
      const stack = document.getElementById('stack')
      if (!stack) return
      homeHost = document.createElement('div')
      homeHost.className = 'home-host'
      stack.appendChild(homeHost)
    }
    homeHost.hidden = !homeOn
    document.body.dataset.home = homeOn ? 'on' : ''
    render(h(HomeView, { kit, openThread: openById, shown: deskHomeShown(), variant: 'page' }), homeHost)
  }
  function showHome(on) {
    if (!nav || homeOn === on) return
    // Hidden: out of front now, not after its next render.
    if (!on) setHomeFront(null)
    homeOn = on
    renderHome()
    syncForeground()
  }
  // The other pages (Chats, Terminals, Settings) over a desktop's main area,
  // as Home is: inside the stack, beside the sidebar.
  function deskPageShown() {
    return !!deskPage && !!pageHost && !phone?.matches
  }
  function renderPage() {
    if (!nav) return
    if (!pageHost) {
      if (!deskPage) return
      const stack = document.getElementById('stack')
      if (!stack) return
      pageHost = document.createElement('div')
      pageHost.className = 'app-page-host'
      stack.appendChild(pageHost)
    }
    pageHost.hidden = !deskPage
    document.body.dataset.page = deskPage
    render(deskPage ? h(AppPage, { ...sideProps(), id: deskPage }) : null, pageHost)
  }
  // The address names the page in front; a chat or a terminal is '/' (a
  // reload lands on Home with that chat behind it, as before).
  function setPath(id) {
    const want = pathOfPage(id)
    const loc = globalThis.location
    if (!loc || loc.pathname === want) return
    try {
      history.replaceState(history.state, '', want + loc.search + loc.hash)
    } catch {
      // a page that cannot change its address keeps working without it
    }
  }
  /**
   * The layouts from the one state: a desktop's Home or page over the main
   * area, a phone's home screen; view: also the phone's view (a page in
   * front is its home screen).
   */
  function applySurface({ view = false } = {}) {
    if (!nav) return
    const onPhone = !!phone?.matches
    const desk = !onPhone && pageFront ? current : ''
    const next = desk && desk !== 'home' ? desk : ''
    if (next !== deskPage) {
      deskPage = next
      renderPage()
    }
    showHome(desk === 'home')
    if (onPhone && view) setView(pageFront ? 'home' : 'main')
    syncForeground()
  }
  /** A page to the front: a desktop's main area, a phone's home screen. */
  function showPage(id) {
    if (!nav) return
    // A desktop's Chats or Terminals shows what is open in it (the list
    // beside it), else an empty page.
    if (!phone?.matches && (id === 'chats' || id === 'terminals')) {
      const open = lastOpen(id)
      if (open) {
        homeHold = false // the person chose it
        if (id === 'chats') openThread(open, { focus: false })
        else openTerminal(open)
        return
      }
    }
    current = id
    pageFront = true
    setPath(id)
    if (id !== 'home') setHomeFront(null)
    applySurface({ view: true })
    if (!phone?.matches) setView('main')
    renderSide()
  }
  /** What is open in Chats (a thread) or Terminals (a terminal's id), the latest first; null when nothing. */
  function lastOpen(id) {
    const a = tabs.active
    if (id === 'terminals') {
      if (a && !a.kind) return a.id
      return tabs.all().find((t) => !t.kind)?.id ?? null
    }
    const chatIds = [a?.kind === 'chat' ? a.session.threadId : '', ...recentChats.map((x) => tabs.get(x)?.session?.threadId)].filter(Boolean)
    for (const tid of chatIds) {
      const t = threadById(tid)
      if (t && !isConductor(t) && !deleting(t)) return t
    }
    return null
  }
  /** A chat or a terminal to the front: no page over it. */
  function hidePages() {
    pageFront = false
    applySurface()
    // A desktop's address is the place (/chats, /terminals; the Conductor
    // '/'); a phone's is its home screen's root.
    setPath(!phone?.matches && (current === 'chats' || current === 'terminals') ? current : '')
  }
  /** A place chosen (appNav.js): a page, the Conductor's chat, or a panel. */
  function go(place) {
    if (place.kind === 'chat') return openConductor()
    if (place.kind === 'panel') return place.onSelect?.()
    showPage(place.id)
  }
  /** The place shown now, for the sidebar's mark. */
  function placeShown() {
    if (phone?.matches) return document.body.dataset.view === 'home' ? current : ''
    return current
  }

  // The page hidden, or switched between phone and desktop: Home is out of
  // front at once, then re-rendered for what is shown now.
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') setHomeFront(null)
    if (homeOn) renderHome()
    renderSide()
  })
  phone?.addEventListener?.('change', () => {
    setHomeFront(null)
    // The other layout shows the same page (or the same chat), before the
    // front is worked out again.
    applySurface({ view: true })
    if (homeOn) renderHome()
  })

  // A command's refusal in words, for the sidebar's notice line.
  const refused = (what) => (err) => {
    throw { words: `Could not ${what}: ${err?.ack?.error || err?.message || err?.code || 'no answer'}` }
  }
  // The row actions (17.3): rename, settle, unsettle, mark unread, delete,
  // the chat's terminal, and the page's terminals.
  const actions = {
    rename: (id, name) => socket.send({ type: 'thread.set', threadId: id, name }).catch(refused('rename it')),
    // Projects (projects/): a chat into a project ('' takes it out), and a new chat in one.
    moveToProject: (id, projectId) => socket.send({ type: 'thread.set', threadId: id, projectId }).catch(refused('move it')),
    newChat: (projectId = '') => newThread({ projectId }),
    // A project with its lead chat (NewThread newProject), and opening a chat by id.
    newProject: () => {
      homeHold = false
      return sheet(null, '', true)
    },
    // A project's lead (one a project): set or unset, a switch, a new lead chat.
    setLead: (id, lead) => socket.send({ type: 'thread.set', threadId: id, projectLead: lead }).catch(refused(lead ? 'make it the lead' : 'stop it being the lead')),
    makeLead: (id) => {
      const t = threadById(id)
      if (!t?.projectId) return Promise.resolve()
      return swapLead(id, t.projectId, page.store.selectShell().threads, actions.setLead)
    },
    newLeadChat: (projectId) => {
      homeHold = false
      return sheet(null, projectId, false, true)
    },
    open: (id) => openById(id),
    settle: (id) => socket.send({ type: 'thread.settle', threadId: id }).catch(refused('settle it')),
    unsettle: (id) => socket.send({ type: 'thread.unsettle', threadId: id }).catch(refused('unsettle it')),
    markUnread: (id) => {
      const t = threadById(id)
      if (t) page.unread.markUnread(t)
    },
    del: async (id) => {
      let res
      try {
        res = await fetch(`/api/threads/${encodeURIComponent(id)}`, { method: 'DELETE', credentials: 'same-origin' })
      } catch {
        throw { words: 'Could not delete it: Papaya could not be reached.' }
      }
      if (res.status === 202) {
        // Accepted, not finished: the row stays, muted, until the hub
        // finishes; the chat's view closes (it cannot be opened now).
        let body = null
        try {
          body = await res.json()
        } catch {
          body = null
        }
        deletingHere.add(id)
        const t = threadById(id)
        // The thread's machine name; the answer's own field only when it is a name, never a key.
        const machine = (t ? machineNameOf(t, storage) : '') || [body?.machineName, body?.machine].find((m) => typeof m === 'string' && m && !hasMachineKey(m)) || ''
        leave(id)
        renderSide()
        return { pending: true, machine }
      }
      if (!res.ok) {
        let body = null
        try {
          body = await res.json()
        } catch {
          body = null
        }
        // Deleting is switched off on this hub: its own words.
        if (body?.code === 'delete_off') throw { words: body.error || 'Deleting chats is switched off on this Papaya.' }
        throw { words: `Could not delete it: ${body?.error || `refused (${res.status})`}` }
      }
      leave(id)
      page.store.dropThread(id) // gone now: the row does not wait for the shell
      renderSide()
    },
    isDeleting: (id, thread = threadById(id)) => deleting(thread),
    // Loading on intent: a press or a hover on a row starts the thread's load.
    prefetch: (id) => {
      if (tabs.get(tabIdFor(id))) return
      threadCache.paint(page.store, id)
      prefetchThread(socket, id)
    },
    // Delete is offered only when the hub's hello says deleting is on
    // (capabilities.deleteThread; absent is off).
    canDelete: () => socket.capabilities?.()?.deleteThread === true,
    terminal: terminals
      ? (id) => {
          const t = threadById(id)
          const tab = t && openThread(t)
          tab?.openTerminal?.()
        }
      : null,
    renameTerminal,
    newTerminal: newTerminal
      ? async () => {
          const session = await newTerminal()
          if (session?.id) openTerminal(session.id)
        }
      : null,
    moveTerminalToChat: (term) => openImportSheet(term),
  }

  // A chat that is gone (deleted here or elsewhere): its view closes and the
  // next chat in the list is shown.
  function leave(id) {
    const tab = tabs.get(tabIdFor(id))
    if (!tab) return
    const wasActive = tabs.active === tab
    quietly(() => tabs.close(tab.id))
    if (!wasActive) return
    const next = [...page.store.selectShell().threads].filter((t) => t.id !== id && !t.archivedAt && !t.settledAt && !deleting(t)).sort((a, b) => (b.updatedAt ?? 0) - (a.updatedAt ?? 0))[0]
    // Behind a page (Home, Settings, a phone's home screen) it was not shown:
    // its replacement goes behind the page too, which stays (Sol).
    if (pageFront) {
      if (next) openThread(next, { focus: false, behind: true })
      syncForeground()
      renderSide()
      return
    }
    if (next) openThread(next, { focus: false })
    else showPage(current)
    renderSide()
  }
  // Only a chat the shell listed and then dropped is gone (a new one is open
  // before the shell lists it).
  const listed = new Set()
  let known = null // the shell's thread ids last time, for dropping deleted chats' copies
  page.store.subscribeShell(() => {
    if (page.store.selectShell().seq === null) return
    const now = new Set(page.store.selectShell().threads.map((t) => t.id))
    if (known) for (const id of known) if (!now.has(id)) threadCache.forget(id)
    known = now
    for (const t of page.store.selectShell().threads) listed.add(t.id)
    for (const id of deletingHere) if (!threadById(id)) deletingHere.delete(id)
    for (const t of tabs.all()) {
      const id = t.kind === 'chat' ? t.session.threadId : null
      if (id && listed.has(id) && !threadById(id)) {
        listed.delete(id)
        threadCache.forget(id) // deleted: its copy goes too
        leave(id)
      } else if (id && deleting(threadById(id))) leave(id) // deleting elsewhere: not openable
    }
  })

  // The page's sidebar; on a phone, the home screen (T3's phone app).
  // PhoneHome (~43 KB JS+CSS) is loaded lazily only when the viewport is narrow,
  // keeping it completely off the desktop chat boot path. If the chunk fails to
  // load (e.g. mid-rollout), render PageSidebar as a usable fallback with a
  // visible Retry / Reload banner so mobile navigation is never blank.
  const phoneQuery = globalThis.matchMedia?.('(max-width: 767px)') ?? null
  let phoneHomeComp = null
  let phoneHomeLoading = false
  let phoneHomeFailed = false
  const loadPhoneHome = () => {
    if (phoneHomeLoading) return
    phoneHomeLoading = true
    // A suspended connection can leave import() pending indefinitely. Keep
    // navigation usable even then, and adopt the phone view if it arrives.
    const slow = setTimeout(() => {
      phoneHomeFailed = true
      renderSide()
    }, 8000)
    import('./sidebar/PhoneHome.jsx')
      .then((m) => {
        clearTimeout(slow)
        if (!m?.PhoneHome) throw new Error('missing PhoneHome export')
        phoneHomeComp = m.PhoneHome
        phoneHomeLoading = false
        phoneHomeFailed = false
        renderSide()
      })
      .catch(() => {
        clearTimeout(slow)
        phoneHomeLoading = false
        phoneHomeFailed = true
        renderSide()
      })
  }
  if (phoneQuery?.matches) loadPhoneHome()
  phoneQuery?.addEventListener?.('change', () => renderSide())
  function renderSide() {
    sidePending = false
    if (!side) return
    const phone = phoneQuery?.matches === true
    if (phone && !phoneHomeComp && !phoneHomeFailed && !phoneHomeLoading) {
      loadPhoneHome()
    }
    // Do not mount the desktop sidebar (and its subscriptions) for one
    // frame while the phone chunk loads. Keep it as the error fallback.
    if (phone && !phoneHomeComp && !phoneHomeFailed) {
      render(h('div', { class: 'chat-phone-start', role: 'status' }, 'Papaya'), side)
      return
    }
    const props = sideProps()
    if (phone && !phoneHomeComp) {
      render(
        h(
          'div',
          { class: 'chat-phone-fallback' },
          phoneHomeFailed
            ? h(LazyErrorNotice, { message: "Couldn't load the phone view." })
            : null,
          h(PageSidebar, props),
        ),
        side,
      )
      return
    }
    // A desktop: the rail always; beside it the list of the place (Chats,
    // Terminals), else none.
    const list = !phone && (current === 'chats' || current === 'terminals') ? current : ''
    if (document.body.dataset.list !== (list ? 'on' : 'off')) {
      document.body.dataset.list = list ? 'on' : 'off'
      globalThis.dispatchEvent?.(new Event('resize')) // the terminals refit to the new main width
    }
    if (railHost) render(phone ? null : h(Rail, props), railHost)
    render(h(phone ? phoneHomeComp : list === 'terminals' ? TerminalsList : PageSidebar, props), side)
    if (deskPage) renderPage()
  }
  function sideProps() {
    const list = placesFor({ menu: sideMenu(), conductor: true, home: true })
    return {
      resumable,
      storage,
      onOpenTerminal: (id) => {
        openTerminal(id)
      },
      store: page.store,
      unread: page.unread,
      getSelected: selected,
      onOpen: openById,
      onNew: () => newThread(),
      terminals: () =>
        tabs
          .all()
          .filter((t) => !t.kind)
          .map((t) => ({ id: t.id, name: t.session.name || '', host: t.session.host || '', state: t.state || '', attention: !!t.attention })),
      onCloseTerminal: (id) => closeTerminal?.(id),
      machineName: (t) => machineNameOf(t, storage),
      // Settings: the page's, then clearing this device's saved chats.
      // On a phone, Appearance is the owner's theme, the same sheet as in a chat
      // or a terminal (the owner: Settings only changed the chat in front).
      menu: () =>
        sideMenu().map((m) =>
          m.id === 'themes'
            ? {
                ...m,
                onSelect: () => (phoneQuery?.matches ? openThemeSheetLazy(notice) : m.onSelect()),
              }
            : m,
        ),
      onToggle: frame ? () => frame.toggle() : null,
      connection: page.connection,
      actions,
      approval: () => socket.capabilities?.()?.approval ?? 'here',
      home: { active: homeOn, onOpen: () => showPage('home'), kit, openThread: openById },
      places: { list, current: placeShown(), page: homeOn ? 'home' : deskPage, tab: current, go },
      conductor: {
        active: voice.getState().active,
        voiceState: voice.getState().state,
        muted: voice.getState().muted,
        woken: voice.getState().woken,
        onOpen: openConductor,
        onCall: () => callConductor(),
        wake: { on: wake.isOn(), state: wake.state(), toggle: () => wake.toggle() },
        onHangUp: () => voice.hangUp('you'),
      },
    }
  }
  if (nav) {
    socket.watchCapabilities?.(() => renderSide())
    voice.subscribe(() => renderSide())
    document.body.dataset.nav = 'side'
    setView('home')
    renderSide()
    renderHome()
    renderPage()
    syncForeground()
  }

  // After a reload: with the page's sidebar, the chat that was shown; else
  // the chat tabs that were open. Once the hub's shell says which threads
  // still exist; remembering starts only after that.
  const remembered = recallChatTabs(storage)
  const wasSelected = recallSelected(storage)
  // A cold launch: the chat that was shown paints from its copy while the hub's list arrives.
  if (wasSelected) threadCache.paint(page.store, wasSelected)
  let restored = false
  const restore = () => {
    if (restored || page.store.selectShell().seq === null) return
    restored = true
    offShell()
    if (nav) {
      // The chat that was shown is loaded behind Home, the surface left as
      // it is (the page lands on Home; on a phone, its home). Not once the
      // person has opened something themselves: that stays in front.
      const t = wasSelected && threadById(wasSelected)
      // A desktop opening on Chats shows that chat (its list beside it).
      if (homeHold && t && !deleting(t)) openThread(t, { focus: false, behind: !!phone?.matches || current !== 'chats' || isConductor(t) })
      return
    }
    for (const e of remembered) {
      const t = threadById(e.threadId)
      if (t && !tabs.atLimit) openThread(t, { machineName: e.host === 'chat' ? '' : e.host, activate: !tabs.active, focus: false })
    }
    setInterval(() => rememberChatTabs(tabs.all(), storage), 1000)
  }
  const offShell = page.store.subscribeShell(restore)
  restore()

  // The shell's machines once the hub has sent them (at most a few seconds).
  const shellReady = () =>
    new Promise((resolve) => {
      if (page.store.selectShell().seq !== null) return resolve()
      const t = setTimeout(done, 3000)
      const off = page.store.subscribeShell(() => page.store.selectShell().seq !== null && done())
      function done() {
        clearTimeout(t)
        off()
        resolve()
      }
    })

  /**
   * Starts a chat: with one machine a chat can start on and one agent, at
   * once; otherwise the machines (and agents) in a sheet over the page.
   * Resolves with the thread, or null.
   */
  async function newThread({ projectId = '' } = {}) {
    homeHold = false
    const [hosts, accounts] = await Promise.all([fetchHosts().catch(() => null), fetchAccounts(), shellReady()])
    const choices = machineChoices(page.store.selectShell().machines ?? [], hosts, lastMachine(storage))
    const usable = choices.filter((c) => !c.reason)
    if (usable.length === 1 && agentChoices(accounts).length === 1) {
      try {
        const { thread, body } = await startOn(usable[0].name, { storage, projectId })
        openThread(thread, { machineName: body.machine })
        return thread
      } catch (err) {
        return sheet({ words: err?.words || 'The chat could not be started.', machine: usable[0].name, notReady: err?.code === 'machine_not_ready' }, projectId)
      }
    }
    return sheet(null, projectId)
  }

  /** The machine list in a sheet (a bottom sheet with a grabber on a phone). */
  function sheet(refusal, projectId = '', newProject = false, projectLead = false) {
    return new Promise((resolve) => {
      const root = document.createElement('div')
      root.className = 'chat-new-overlay'
      root.dataset.modal = 'new-chat'
      const sheetEl = document.createElement('div')
      sheetEl.className = 'chat-new-sheet'
      sheetEl.setAttribute('role', 'dialog')
      sheetEl.setAttribute('aria-modal', 'true')
      sheetEl.setAttribute('aria-labelledby', 'chat-new-title')
      const grabber = document.createElement('div')
      grabber.className = 'chat-new-grabber'
      grabber.setAttribute('aria-hidden', 'true')
      const body = document.createElement('div')
      sheetEl.append(grabber, body)
      root.appendChild(sheetEl)
      const opener = document.activeElement
      let done = false
      const finish = (thread) => {
        if (done) return
        done = true
        render(null, body)
        root.remove()
        document.removeEventListener('keydown', stopKeys, true)
        if (!thread && opener?.isConnected) opener.focus?.()
        resolve(thread)
      }
      // Keys stay in the sheet: the terminal or chat underneath never sees them.
      const stopKeys = (e) => {
        if (!root.contains(e.target)) return
        e.stopPropagation()
        if (e.key === 'Escape' && !e.repeat && !e.defaultPrevented && !root.querySelector('.chat-mp-popover')) {
          e.preventDefault()
          finish(null)
        }
      }
      document.addEventListener('keydown', stopKeys, true)
      root.addEventListener('click', (e) => {
        if (e.target === root) finish(null)
      })
      overlays.appendChild(root)
      render(
        h(NewThread, {
          store: page.store,
          socket,
          storage,
          refusal,
          projectId,
          newProject,
          projectLead,
          setLead: actions.setLead,
          openSetupTerminal: openSetupTerminal
            ? (host) => {
                finish(null)
                openSetupTerminal(host)
              }
            : null,
          onClose: () => finish(null),
          onOpenExisting: (tid) => {
            finish(null)
            openById(tid)
          },
          onCreated: (thread, created) => {
            finish(thread)
            openThread(thread, { machineName: created?.machine ?? '' })
          },
        }),
        body,
      )
    })
  }

  /** Opens the "Move to chat" sheet for an existing terminal tab. */
  async function openImportSheet(term) {
    const accounts = await fetchAccounts().catch(() => [])
    return new Promise((resolve) => {
      const root = document.createElement('div')
      root.className = 'chat-new-overlay'
      root.dataset.modal = 'import-session'
      const sheetEl = document.createElement('div')
      sheetEl.className = 'chat-new-sheet'
      sheetEl.setAttribute('role', 'dialog')
      sheetEl.setAttribute('aria-modal', 'true')
      sheetEl.setAttribute('aria-label', 'Move terminal session to chat')
      const grabber = document.createElement('div')
      grabber.className = 'chat-new-grabber'
      grabber.setAttribute('aria-hidden', 'true')
      const body = document.createElement('div')
      sheetEl.append(grabber, body)
      root.appendChild(sheetEl)
      let done = false
      const finish = (thread) => {
        if (done) return
        done = true
        render(null, body)
        root.remove()
        document.removeEventListener('keydown', stopKeys, true)
        resolve(thread)
      }
      const stopKeys = (e) => {
        if (!root.contains(e.target)) return
        e.stopPropagation()
        if (e.key === 'Escape' && !e.repeat) {
          e.preventDefault()
          finish(null)
        }
      }
      document.addEventListener('keydown', stopKeys, true)
      root.addEventListener('click', (e) => {
        if (e.target === root) finish(null)
      })
      overlays.appendChild(root)
      render(
        h(LazyImportSession, {
          machines: (page.store.selectShell().machines ?? []).map((m) => ({ name: m.name })),
          initialMachine: term?.host || '',
          accounts,
          tab: term,
          onImported: (res) => {
            const thread = res?.thread ?? null
            finish(thread)
            if (thread) {
              openThread(thread, { machineName: thread.machineName || term?.host || '' })
              notice('Session imported. Close the old terminal tab after the first chat turn succeeds.', 'info')
            }
          },
          onOpenExisting: (tid) => {
            finish(null)
            openById(tid)
          },
          onBack: () => finish(null),
        }),
        body,
      )
    })
  }

  /** The threads to offer under + now. */
  const threads = () => recentThreads(page.store.selectShell().threads)

  // A chat named by address (?thread=<id>: a tapped notification), opened
  // once the hub's list has arrived, after the restore above. One that is
  // not in the list (deleted, or not this person's) opens nothing.
  const openThreadId = (id) => {
    if (!id) return
    const go = () => {
      const t = threadById(id)
      if (t && !deleting(t)) openThread(t)
    }
    if (page.store.selectShell().seq !== null) return go()
    const off = page.store.subscribeShell(() => {
      if (page.store.selectShell().seq === null) return
      off()
      go()
    })
  }
  return { socket, store: page.store, connection: page.connection, voice, openThread, openThreadId, newThread, threads, adoptTerminal, clearCache: () => threadCache.clearAll() }
  } catch (err) {
    page?.connection?.dispose?.()
    socket.close()
    throw err
  }
}
