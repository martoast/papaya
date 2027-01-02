import './style.css'
import { chooseMicrophone } from './microphone.js'

import { api } from './api.js'
import { TabManager, MAX_TABS } from './tabs.js'
import { writeClipboard } from './clipboard.js'
import { LazyTerminalTab, preloadTerminal } from './lazyTerminal.js'
import { preopenChatSocket } from './chat/earlySocket.js'
import { wireUploads } from './upload.js'
import { newSessionModal, confirmModal, searchOverlay } from './modal.js'
import { VoiceRecorder, transcribe, micAvailable, micUnavailableReason } from './voice.js'
import { WaveformMeter } from './waveform.js'
import { GridView } from './grid.js'
import { wireKeyPad, wireViewport } from './keypad.js'
import { saveLayout, loadLayout, rehydrate } from './layout.js'
import { reachability } from './connectivity.js'
import { rememberTabs, recallTabs } from './remember.js'
import { runSetup, watchNewMachines } from './setup.js'
import { initThemes } from './themes.js'
import { initInstall } from './install.js'
import { showVoiceSetup } from './voicesetup.js'
import { showThemePicker } from './themepicker.js'
import { openTeam } from './team.js'
import { watchUpdates, updateStatus, showUpdate } from './update.js'

const el = (id) => document.getElementById(id)

const statusLeft = el('status-left')
const statusText = el('status-text')

let noticeTimer = null
function notice(msg, kind = 'info') {
  clearTimeout(noticeTimer)
  statusText.textContent = msg
  // Toggle only the error colour: the element is a glass toast (glass.css),
  // and replacing its classes left the text bare over the terminal.
  statusText.classList.toggle('text-state-err', kind === 'error')
  noticeTimer = setTimeout(() => {
    statusText.textContent = ''
  }, 5000)
}

// The banner outlives any single notice: losing the tailnet is a condition, not
// an event, and it stays true until the user does something about it.
const offlineBanner = el('offline-banner')
initThemes()

reachability.subscribe((up) => {
  offlineBanner.classList.toggle('hidden', up)
  offlineBanner.classList.toggle('flex', !up)
})

// --- clipboard held for a gesture ---
//
// A copy on the remote host reaches us as OSC 52, which arrives from the
// network with no user gesture behind it. Safari refuses a clipboard write in
// that state, so on a Mac — in Safari or, more to the point, in the installed
// app — copying in tmux copy-mode looked like it worked and pasted nothing.
//
// The text is kept and a button offered; pressing it is the gesture that lets
// the write through. It expires, because a Copy button still sitting there ten
// minutes later would hand over something long forgotten.
const clipboardBtn = el('clipboard-pending')
const PENDING_TTL_MS = 60_000
let pending = null
let pendingTimer = null

function showPending(text) {
  clearTimeout(pendingTimer)
  pending = text
  clipboardBtn.classList.remove('hidden')
  clipboardBtn.classList.add('inline-flex')
  notice(`copied on the far side — press Copy to put it on this clipboard`)
  pendingTimer = setTimeout(clearPending, PENDING_TTL_MS)
}

function clearPending() {
  clearTimeout(pendingTimer)
  pending = null
  clipboardBtn.classList.add('hidden')
  clipboardBtn.classList.remove('inline-flex')
}

clipboardBtn.addEventListener('click', async () => {
  const text = pending
  if (!text) return clearPending()
  const ok = await writeClipboard(text)
  clearPending()
  notice(
    ok
      ? `copied ${text.length} character${text.length === 1 ? '' : 's'}`
      : 'the browser refused the clipboard write',
    ok ? 'info' : 'error',
  )
})

const tabs = new TabManager({
  tabsEl: el('tabs'),
  stackEl: el('stack'),
  newTabBtn: el('new-tab'),
  emptyStateEl: el('empty-state'),
  onNotice: notice,
  onActiveChange: updateStatusLeft,
  onSessionUpdate: (id, patch) => gridView.updateSession(id, patch),
  onClipboardPending: showPending,
})

// The grid is arranged by session id, but ids die with the papaya process that
// issued them. Pinning each panel to its workspace as well is what lets an
// arrangement survive a restart instead of collapsing to a default tiling.
const workspaceFor = (id) => tabs.get(id)?.session?.workspace || ''

function updateStatusLeft() {
  const tab = tabs.active
  // The keypad sends terminal keys; under a chat tab it would do nothing, so it
  // is not shown there (the mic stays: it says what it can do).
  // A chat's own terminal in front takes the keypad, as a terminal tab does.
  el('keypad').dataset.chat = tab?.kind === 'chat' && !tab.showsTerminal ? 'true' : 'false'
  if (!tab) {
    statusLeft.textContent = `0/${MAX_TABS} sessions`
    return
  }
  const { host, user } = tab.session
  const where = view === 'grid' ? ' · grid' : ''
  statusLeft.textContent =
    `${user}@${host} · ${tab.state} · ${tabs.size}/${MAX_TABS} sessions${where}`
}

// --- session lifecycle ---

async function newSession() {
  if (tabs.atLimit) {
    notice(`maximum ${MAX_TABS} sessions`, 'error')
    return
  }

  // With chat on, + is a new chat (the owner's ruling): pick the machine and go.
  const chat = await chatReady
  if (chat) {
    await chat.live.newThread()
    return
  }
  await newTerminal()
}

// A plain terminal, through the terminal dialog: + with chat off, and the
// sidebar's "New terminal" with chat on.
async function newTerminal() {
  if (tabs.atLimit) {
    notice(`maximum ${MAX_TABS} sessions`, 'error')
    return
  }

  const choice = await newSessionModal(el('overlays'))
  if (!choice) return

  // Size the PTY correctly from the start rather than opening at 80x24 and
  // immediately resizing.
  const active = tabs.active
  const cols = active?.term?.cols ?? 80
  const rows = active?.term?.rows ?? 24

  try {
    const session = await api.createSession({ ...choice, cols, rows })
    adoptSession(session)
    return session
  } catch (err) {
    notice(err.status === 429 ? `maximum ${MAX_TABS} sessions` : err.message, 'error')
  }
}

// adoptSession puts a session the server just returned on screen, wherever the
// user is currently looking.
function adoptSession(session, { activate = true } = {}) {
  tabs.add(session, { activate: activate && view !== 'grid' })
  if (view === 'grid') {
    gridView.addSession(session.id)
    gridView.focus(session.id)
    saveLayout(gridView.layout, workspaceFor)
  }
  updateStatusLeft()
}

// --- resuming work that outlived papaya ---

// Remote shells keep running when papaya stops, but nothing here remembers
// them: without this the only way back in is to recreate a tab with exactly the
// original name, which nobody memorises — least of all the "-2" a second
// unnamed tab was silently given.
async function refreshResumable(prefetched = null) {
  const panel = el('resumable')
  const list = el('resumable-list')
  if (!panel || !list) return

  let items = Array.isArray(prefetched) ? prefetched : []
  if (!Array.isArray(prefetched)) {
    try {
      items = await api.listResumable()
    } catch {
      // A host being unreachable is not worth an error here; there is simply
      // nothing to offer.
    }
  }

  panel.classList.toggle('hidden', items.length === 0)
  list.replaceChildren()

  for (const w of items) {
    const row = document.createElement('button')
    row.className = 'lg-row flex items-center justify-between gap-4 text-sm'
    row.dataset.workspace = w.name

    const left = document.createElement('span')
    left.className = 'font-mono text-text-hi'
    left.textContent = w.label

    const right = document.createElement('span')
    right.className = 'opacity-60'
    right.textContent = `${w.host} · ${w.windows} window${w.windows === 1 ? '' : 's'}`

    row.append(left, right)
    row.addEventListener('click', () => resume(w))
    list.append(row)
  }
}

async function resume(w) {
  const active = tabs.active
  const cols = active?.term?.cols ?? 80
  const rows = active?.term?.rows ?? 24

  try {
    const session = await api.resumeSession({
      host: w.host,
      user: w.user,
      name: w.label,
      workspace: w.name,
      cols,
      rows,
    })
    adoptSession(session)
    await refreshResumable()
    return session
  } catch (err) {
    notice(err.status === 429 ? `maximum ${MAX_TABS} sessions` : err.message, 'error')
  }
}

// adoptLiveSessions shows any session this device is not yet displaying that the
// server already has, so every device converges on the one shared session list.
//
// The list at /api/sessions is keyed by tailnet identity, not by browser, so a
// session opened on the laptop is already in the phone's list — it simply had no
// tab for it. This makes the two match. activate:false so catching up on
// background work never yanks the user off the tab they are on, and tabs.add is
// a no-op for a session already shown, so this is safe to run on every resync.
function adoptLiveSessions(sessions) {
  const shown = new Set(tabs.all().map((t) => t.id))
  for (const s of sessions) {
    if (shown.has(s.id)) continue
    if (s.thread) {
      adoptChatTerminal(s)
      continue
    }
    tabs.add(s, { activate: false })
    if (view === 'grid') {
      gridView.addSession(s.id)
      saveLayout(gridView.layout, workspaceFor)
    }
  }
}

async function closeSession(id) {
  await tabs.close(id)
  gridView.removeSession(id)
  saveLayout(gridView.layout, workspaceFor)
  updateStatusLeft()

  // Closing the last tab brings the empty state back, and with it whatever is
  // still running elsewhere.
  if (tabs.size === 0) refreshResumable()
}

async function closeActive() {
  const tab = tabs.active
  if (!tab) return

  if (tabs.size === 1) {
    const ok = await confirmModal(el('overlays'), 'Close the last session?')
    if (!ok) return
  }

  await closeSession(tab.id)
}

// --- keyboard shortcuts ---

function isEditable(target) {
  if (!target) return false
  if (target.dataset?.renameInput === 'true') return true
  const tag = target.tagName
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable
}

document.addEventListener('keydown', (e) => {
  // A rename input or modal field owns its keystrokes.
  if (isEditable(e.target) && e.target.dataset?.renameInput === 'true') return

  if (e.key === 'F2') {
    e.preventDefault()
    tabs.renameActive()
    return
  }

  const mod = e.metaKey || e.ctrlKey
  if (!mod) return

  // xterm's textarea is where terminal keystrokes land; a modal input is not.
  if (isEditable(e.target) && !e.target.classList.contains('xterm-helper-textarea')) return

  if (e.shiftKey && (e.key === '[' || e.key === ']')) {
    e.preventDefault()
    tabs.cycle(e.key === '[' ? -1 : 1)
    return
  }

  switch (e.key.toLowerCase()) {
    case 't':
      e.preventDefault()
      newSession()
      break

    case 'w':
      e.preventDefault()
      closeActive()
      break

    case 'g':
      e.preventDefault()
      setView(view === 'grid' ? 'tabs' : 'grid')
      break

    case 'f': {
      e.preventDefault()
      const tab = tabs.active
      if (tab?.term) searchOverlay(el('overlays'), tab)
      break
    }

    case '0':
      e.preventDefault()
      tabs.activateLast()
      break

    default: {
      const n = Number(e.key)
      if (Number.isInteger(n) && n >= 1 && n <= 9) {
        e.preventDefault()
        tabs.activateIndex(n - 1)
      }
    }
  }
})

el('new-tab').addEventListener('click', newSession)

// --- uploads ---

const uploads = wireUploads({
  overlayEl: el('drop-overlay'),
  progressEl: el('upload-progress'),
  barEl: el('upload-bar'),
  getActiveTab: () => tabs.active,
  getTabAt: (node) => {
    const panel = node?.closest?.('[data-panel-id]')
    return panel ? tabs.get(panel.dataset.panelId) : null
  },
  onNotice: notice,
})

// The attach button opens the native file picker — on a phone that is Photo
// Library / Take Photo / Files, which is how a screenshot gets in without a
// keyboard, a clipboard round-trip, or a drag nobody can do on a touchscreen.
// Drag-and-drop stays for the desktop.
{
  const fileInput = el('file-input')
  el('attach').addEventListener('click', () => fileInput.click())
  fileInput.addEventListener('change', () => {
    const files = Array.from(fileInput.files || [])
    if (files.length) uploads.sendAll(files)
    // Clear it, or picking the same screenshot twice in a row fires nothing.
    fileInput.value = ''
  })
}

// --- views ---

// Two ways to look at the same sessions: one terminal at a time behind tabs, or
// every terminal at once as resizable panels. The grid is the control centre —
// several agent sessions streaming side by side, all live.
const viewToggle = el('view-toggle')
const viewLabel = el('view-label')
const viewIcon = el('view-icon')
const balanceBtn = el('balance')

const gridView = new GridView({
  root: el('grid'),
  getTab: (id) => tabs.get(id),
  onClose: (id) => closeSession(id),
  onFocus: (id) => {
    tabs.setActiveId(id)
    updateStatusLeft()
  },
  onNotice: notice,
})

// Persist the arrangement so a reload comes back to the same control centre.
gridView.onLayoutSettled = () => saveLayout(gridView.layout, workspaceFor)

// Renaming from a grid panel opens the input in the tab bar, which is visible
// in both views, rather than duplicating the edit-in-place machinery per panel.
gridView.onRename = (id) => tabs.beginRename(id)

const VIEW_KEY = 'papaya.view.v1'
let view = 'tabs'

function setView(next) {
  if (next === view) return
  view = next

  if (view === 'grid') {
    tabs.suspend() // stop the tab stack from hiding or re-parenting terminals
    gridView.show(tabs.ids(), rehydrate(loadLayout(), tabs.all().map((t) => t.session)))
    if (tabs.activeId) gridView.focus(tabs.activeId)
  } else {
    saveLayout(gridView.layout, workspaceFor)
    gridView.hide()
    tabs.resume() // reclaim the terminals into the stack
  }

  el('stack').classList.toggle('hidden', view === 'grid')
  balanceBtn.classList.toggle('hidden', view !== 'grid')
  // The Grid toggle button was removed from the bar; grid still exists behind
  // ⌘G for anyone who wants it, so these keep the button in sync only if present.
  if (viewToggle) {
    viewToggle.dataset.view = view
    viewLabel.textContent = view === 'grid' ? 'Tabs' : 'Grid'
    viewIcon.textContent = view === 'grid' ? '▤' : '▦'
    viewToggle.title =
      view === 'grid' ? 'Switch to tab view (⌘G)' : 'Switch to grid view (⌘G)'
  }

  try {
    localStorage.setItem(VIEW_KEY, view)
  } catch {
    // Not persisting the view choice is harmless.
  }

  updateStatusLeft()
}

viewToggle?.addEventListener('click', () => setView(view === 'grid' ? 'tabs' : 'grid'))
balanceBtn.addEventListener('click', () => {
  gridView.balance()
  saveLayout(gridView.layout, workspaceFor)
})

// --- voice input ---

const micBtn = el('mic')
const micDot = el('mic-dot')
const micLabel = el('mic-label')

const pill = el('recording-pill')
const pillTime = el('recording-time')
const pillHint = el('recording-hint')
const pillDot = el('recording-dot')

let voiceEnabled = false
const TOUCH = window.matchMedia('(pointer: coarse)').matches
let elapsedTimer = null
let silenceWarned = false

const meter = new WaveformMeter(el('recording-wave'), {
  onLevel: (_level, peak) => {
    // Say something once it is clear the microphone is producing nothing, while
    // the user can still fix it, rather than after an empty transcript.
    if (silenceWarned || peak > 0.012) return
    if (Date.now() - recordingStartedAt > 2000) {
      silenceWarned = true
      pillHint.textContent = 'no audio detected — check your microphone'
      pillHint.classList.add('text-state-err')
    }
  },
})

let recordingStartedAt = 0

const voice = new VoiceRecorder({
  onNotice: notice,
  onStateChange: (state) => setMicState(state),
  onStream: (stream) => meter.attach(stream),
})

function formatElapsed(ms) {
  const s = Math.floor(ms / 1000)
  return `${String(Math.floor(s / 60)).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}`
}

function setMicState(state) {
  micBtn.dataset.state = state
  micDot.dataset.on = String(state === 'recording')
  pill.dataset.state = state

  clearInterval(elapsedTimer)

  if (state === 'recording') {
    recordingStartedAt = Date.now()
    silenceWarned = false

    pillHint.textContent = TOUCH ? 'tap the mic to send' : 'release to send · Esc cancels'
    pillHint.classList.remove('text-state-err')
    pillDot.classList.add('animate-pulse')
    // The canvas has no size until the pill is displayed.
    requestAnimationFrame(() => meter.resize())

    const tick = () => {
      const text = formatElapsed(Date.now() - recordingStartedAt)
      pillTime.textContent = text
      micLabel.textContent = text
    }
    tick()
    elapsedTimer = setInterval(tick, 250)
    return
  }

  meter.detach()

  if (state === 'transcribing') {
    micLabel.textContent = '…'
    pillTime.textContent = formatElapsed(Date.now() - recordingStartedAt)
    pillHint.textContent = 'transcribing…'
    pillHint.classList.remove('text-state-err')
    pillDot.classList.remove('animate-pulse')
    return
  }

  micLabel.textContent = 'Voice'
}

async function startVoice() {
  if (!voiceEnabled || voice.isRecording) return
  // Transcription types into a terminal session on the server; a chat
  // composer needs the hub to return the text instead (not there yet).
  if (tabs.active?.kind === 'chat') {
    notice('Voice input in chat is not available yet', 'error')
    return
  }
  if (!tabs.active) {
    notice('open a session before recording', 'error')
    return
  }
  await voice.start()
}

// The transcription in flight, so it can be cancelled before it is typed.
let transcribing = null

// cancelVoice throws a recording away, or stops a transcription before its
// text is typed: changing your mind is always one tap.
function cancelVoice() {
  if (transcribing) {
    transcribing.abort()
    transcribing = null
    pttHeld = false
    setMicState('idle')
    notice('cancelled: nothing was typed')
    return
  }
  if (voice.isBusy) {
    pttHeld = false
    voice.cancel()
    notice('recording discarded')
  }
}

async function stopVoiceAndTranscribe() {
  if (!voice.isBusy) return

  const tab = tabs.active
  const audio = await voice.stop()
  if (!audio || !tab) {
    setMicState('idle')
    return
  }

  setMicState('transcribing')
  const ctl = new AbortController()
  transcribing = ctl
  try {
    const res = await transcribe(tab.id, audio.blob, audio.filename, ctl.signal)
    if (!res.text) {
      notice('nothing was heard')
    } else if (res.injected === false) {
      notice(`transcribed but not inserted: ${res.text}`, 'error')
    } else {
      // The words are already in the terminal: no bubble repeating them. On a
      // phone, don't raise the keyboard: you were talking, not typing.
      tab.focusIfDesktop()
    }
  } catch (err) {
    if (ctl.signal.aborted) return // cancelled: cancelVoice said so already
    notice(err.message || 'transcription failed', 'error')
  } finally {
    if (transcribing === ctl) transcribing = null
    if (!ctl.signal.aborted) setMicState('idle')
  }
}

el('recording-cancel').addEventListener('click', (e) => {
  e.stopPropagation()
  cancelVoice()
})

// Click toggles; holding the hotkey is push-to-talk.
micBtn.addEventListener('click', () => {
  if (!voiceEnabled) {
    if (micBtn.dataset.setup === 'true') showVoiceSetup({ onEnabled: () => initVoice({ fresh: true }) })
    return
  }
  // isBusy, not isRecording: a press during the acquire window must stop rather
  // than queue a second recording.
  if (voice.isBusy) stopVoiceAndTranscribe()
  else startVoice()
})

// Ctrl+Space is push-to-talk: held down records, releasing transcribes. It is
// not a terminal binding, and xterm is told to ignore it in terminal.js.
let pttHeld = false
document.addEventListener('keydown', (e) => {
  if (e.code !== 'Space' || !e.ctrlKey || e.metaKey || e.altKey) return
  if (isEditable(e.target) && !e.target.classList.contains('xterm-helper-textarea')) return

  e.preventDefault()
  if (!pttHeld) {
    pttHeld = true
    startVoice()
  }
})

document.addEventListener('keyup', (e) => {
  if (!pttHeld) return
  // Releasing either Control or Space ends the utterance.
  if (e.code === 'Space' || e.key === 'Control') {
    pttHeld = false
    stopVoiceAndTranscribe()
  }
})

// Escape abandons a recording, or a transcription, without typing anything.
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && (voice.isBusy || transcribing)) cancelVoice()
})

// fresh: ask the server again rather than reuse the boot answer, for after the
// key was just set (the boot answer still says voice is off).
async function initVoice({ fresh = false } = {}) {
  let caps
  try {
    caps = await bootCapabilities(fresh)
  } catch {
    return // older server, or not reachable; leave the button hidden
  }

  if (!caps.transcription) {
    // Not on yet, but it can be turned on from here: the mic stays, and
    // tapping it asks for the key.
    if (caps.voiceSettable) {
      micBtn.dataset.setup = 'true'
      micBtn.classList.remove('hidden')
      micBtn.classList.add('flex')
      micBtn.title = 'Turn on voice input'
      setMicState('idle')
    }
    return
  }
  delete micBtn.dataset.setup

  if (!micAvailable()) {
    // The server supports it but this page cannot use it. Show why rather than
    // silently omitting the feature.
    micBtn.classList.remove('hidden')
    micBtn.classList.add('flex')
    micBtn.disabled = true
    micBtn.title = micUnavailableReason()
    micLabel.textContent = 'Voice'
    return
  }

  voiceEnabled = true
  micBtn.classList.remove('hidden')
  micBtn.classList.add('flex')
  setMicState('idle')
}

// --- waking up ---

// Closing the lid suspends everything. On wake the sockets are dead, and if
// papaya restarted in the meantime its session list is empty — so the ids these
// tabs hold refer to nothing, and no amount of reconnecting can revive them.
// That is what "the tabs go stale and there is no way to refresh" is: an
// installed app has no address bar, so there was no reload to fall back on.
//
// The Reconnect button runs exactly this, deliberately: the manual path and the
// automatic one must not be able to drift apart.
let resyncing = false

async function resync() {
  if (resyncing) return
  resyncing = true

  try {
    if (!(await reachability.check())) return // banner is up; polling recovers

    let sessions
    try {
      sessions = await api.listSessions()
    } catch {
      return
    }
    const live = new Set(sessions.map((s) => s.id))

    // Captured before anything is closed: closing a tab drops it from the
    // remembered set on the next sweep, and that set is how its workspace is
    // found again.
    const remembered = recallTabs()

    // Sessions the server still has only need their socket back — and need it
    // now, not at the end of a backoff interval that may be most of a minute.
    for (const tab of tabs.all()) {
      // A chat tab is not a server session: its socket reconnects regardless.
      if (live.has(tab.id) || tab.kind === 'chat') tab.reconnectNow()
    }

    // Sessions it has forgotten cannot be reconnected at all; the id is gone.
    // Dropped locally, never closed: close() sends a delete, and a delete kills
    // the remote workspace. If this list were ever wrong about a session being
    // gone — a truncated response, a proxy hiccup — closing would destroy the
    // very work this is trying to recover. Forgetting costs a reattach.
    // A chat tab (tab.kind set) is not a server session: never forgotten here.
    for (const tab of tabs.all()) {
      if (!live.has(tab.id) && !tab.kind) tabs.forget(tab.id)
    }

    // Sessions opened on another device show up in the shared list; show any
    // this device is not yet displaying, so refocusing the phone catches up with
    // work started on the laptop.
    adoptLiveSessions(sessions)

    const resumed = await reattachRemembered(sessions, remembered)
    updateStatusLeft()
    refreshResumable(resumed?.remaining ?? null)
  } finally {
    resyncing = false
  }
}

// A lid opening surfaces as one of these, depending on the browser and on
// whether the page was frozen or merely put in the background.
//
// Every tab is woken first, before resync asks the server anything. resync
// starts with a reachability check and a session list, two round trips that on
// a phone reopening over a relayed tailnet path cost real time, and sockets
// used to wait for both before reconnecting. A tab whose session is still on
// the server (the normal case) needs neither: it reconnects, or proves its
// socket alive, in parallel with resync's checks. resync still handles the
// rare case of sessions the server has forgotten.
function wake() {
  const open = tabs.all()
  // Home owns the shell connection even before anyone opens a chat tab.
  if (!open.some((tab) => tab.kind === 'chat')) chatReady.then((chat) => chat?.live.connection.wake())
  for (const tab of open) tab.wake()
  resync()
}

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') wake()
})
window.addEventListener('online', wake)
window.addEventListener('focus', wake)
window.addEventListener('pageshow', (e) => {
  if (e.persisted) wake()
})

// The manual escape hatch, shown only when something is actually wrong so it
// does not sit there implying the app needs nursing.
const reconnectBtn = el('reconnect')
reconnectBtn?.addEventListener('click', () => {
  notice('reconnecting…')
  wake()
})

function refreshReconnectButton() {
  if (!reconnectBtn) return
  const stuck = tabs.all().some((t) => t.state === 'detached' || t.state === 'closed')
  const show = !reachability.reachable || stuck
  reconnectBtn.classList.toggle('hidden', !show)
  reconnectBtn.classList.toggle('inline-flex', show)
}

// The banner is the biggest thing on screen when the tailnet drops, so it is
// also the biggest target for getting back.
offlineBanner?.addEventListener('click', resync)

// --- full screen ---

// A browser tab always looks like a browser tab, and the shortcut for this is
// reserved by the browser itself, so there is no way to reach it from the app
// without a button. In full screen the tab bar becomes the whole chrome, which
// is the closest this gets to being an application window.
function wireFullscreen() {
  const btn = el('fullscreen')
  if (!btn) return

  // Prefixed names for Safari, which only unprefixed these recently. iPhone
  // Safari has no Fullscreen API at all, and reports neither.
  const enabled = document.fullscreenEnabled || document.webkitFullscreenEnabled
  if (!enabled) return

  btn.classList.remove('hidden')
  btn.classList.add('flex')

  const active = () => Boolean(document.fullscreenElement || document.webkitFullscreenElement)

  const paint = () => {
    const on = active()
    btn.dataset.on = String(on)
    // The label carries the state, not the icon: there is no unicode pair for
    // enter/exit that reads clearly at this size.
    el('fullscreen-label').textContent = on ? 'Exit' : 'Full'
    btn.title = on ? 'Leave full screen (Esc)' : 'Full screen'
    btn.setAttribute('aria-label', btn.title)
  }

  btn.addEventListener('click', async () => {
    try {
      if (active()) {
        await (document.exitFullscreen?.() ?? document.webkitExitFullscreen?.())
      } else {
        const root = document.documentElement
        await (root.requestFullscreen?.() ?? root.webkitRequestFullscreen?.())
      }
    } catch {
      // Refused — a browser may require a gesture it did not see as one, or
      // the window manager may simply decline. Nothing to recover.
      notice('the browser refused full screen', 'error')
    }
  })

  // Nothing here re-measures the terminals: both views already watch their own
  // container with a ResizeObserver, and entering full screen resizes those
  // containers like any other window change.
  for (const ev of ['fullscreenchange', 'webkitfullscreenchange']) {
    document.addEventListener(ev, paint)
  }

  paint()
}

wireFullscreen()

// --- touch keys ---

wireKeyPad(el('keypad'), () => tabs.active)
wireViewport(el('app'))

// Test hook: deliver a bell the way the server does. Same-origin script already
// has full access to the page, so this exposes nothing new.
window.__papaya_test_bell = (id) => {
  const tab = tabs.get(id)
  if (tab) tab.handleEvent(JSON.stringify({ type: 'bell' }))
}

// Test hook: hand a test the tab object for a session id, so it can watch what
// the key pad writes to the socket. Same-origin access, nothing new exposed.
// It is the loaded TerminalTab that owns the socket, not its lazy wrapper
// (lazyTerminal.js): the wrapper only forwards, so a spy on it misses what the
// terminal writes or receives on its own.
window.__papaya_tab_for = (id) => {
  const tab = tabs.get(id)
  return tab?._real ?? tab
}

// --- boot ---

// reattachRemembered puts back tabs this browser had open that the server no
// longer knows about.
//
// The server's session list is held in memory, so restarting papaya empties it
// while every remote shell carries on running in tmux. Without this the tab bar
// comes back empty and the only way back in is to remember the workspace name
// and type it exactly.
//
// A remembered entry is a hint, not an instruction: nothing is reattached
// unless the workspace is confirmed to be still running out there. Resuming a
// workspace that has since died would open an empty shell wearing the name of
// work that is gone, which is worse than an empty tab bar.
async function reattachRemembered(live, remembered = recallTabs()) {
  const key = (host, user, workspace) => `${host}\u0000${user}\u0000${workspace}`

  if (!remembered.length) return null

  const alive = new Set(live.map((s) => key(s.host, s.user, s.workspace)))
  const missing = remembered.filter((e) => !alive.has(key(e.host, e.user, e.workspace)))
  if (!missing.length) return null

  let running = []
  try {
    running = await api.listResumable()
  } catch {
    // A host that cannot be reached has nothing to offer; leave the entries in
    // storage so a later load can still find them.
    return null
  }
  const runningKeys = new Set(running.map((w) => key(w.host, w.user, w.name)))

  const active = tabs.active
  const cols = active?.term?.cols ?? 80
  const rows = active?.term?.rows ?? 24

  // Respect the tab cap up front and resume every matching workspace concurrently
  // instead of paying an SSH/tmux round-trip per tab serially.
  const room = Math.max(0, MAX_TABS - tabs.all().filter((t) => !t.kind).length)
  const toResume = missing.filter((e) => runningKeys.has(key(e.host, e.user, e.workspace))).slice(0, room)
  const resumedKeys = new Set()
  const results = await Promise.allSettled(
    toResume.map(async (e) => {
      const resumed = await api.resumeSession({
        host: e.host,
        user: e.user,
        name: e.name || '',
        workspace: e.workspace,
        cols,
        rows,
      })
      return { e, resumed }
    }),
  )

  let restored = 0
  for (const r of results) {
    if (r.status !== 'fulfilled') continue
    const { e, resumed } = r.value
    resumedKeys.add(key(e.host, e.user, e.workspace))
    // Never yank the user off a tab they are already looking at.
    adoptSession(resumed, { activate: !tabs.active })
    restored += 1
  }

  if (restored) {
    notice(`reconnected ${restored} session${restored === 1 ? '' : 's'}`)
  }
  const remaining = running.filter((w) => !resumedKeys.has(key(w.host, w.user, w.name)))
  return { restored, remaining }
}

async function restore(prefetchedSessions = null) {
  let resumablePrefetch = null
  try {
    const sessions = Array.isArray(prefetchedSessions) ? prefetchedSessions : await api.listSessions()
    for (const s of sessions) {
      // A chat's own terminal goes back into its chat, not into a tab.
      if (s.thread) adoptChatTerminal(s)
      else tabs.add(s, { activate: false })
    }

    // Show what the server has straight away. Reattaching work it forgot can
    // mean scanning every host over SSH, which takes as long as the slowest
    // one (8 s when a machine is asleep), and the screen used to stay empty
    // for all of it on any launch where one remembered tab was missing —
    // typically on the phone, after a tab was closed on the laptop.
    if (tabs.size) tabs.activateIndex(0)

    // Then the work the server forgot but tmux kept. A reattached tab is
    // only brought to the front if nothing else was on screen.
    const reattached = await reattachRemembered(sessions)
    resumablePrefetch = reattached?.remaining ?? null

    let saved = null
    try {
      saved = localStorage.getItem(VIEW_KEY)
    } catch {
      // no stored preference
    }
    // tabs.size, not sessions.length: reattached work counts too, and dropping
    // into the tab view because the server's list happened to be empty would
    // undo the grid the user left set.
    if (saved === 'grid' && tabs.size) setView('grid')

    updateStatusLeft()
  } catch (err) {
    notice(`could not load sessions: ${err.message}`, 'error')
    // The usual cause is that the tailnet went away between serving this page
    // and its first request. Find out, so the banner can say so instead of
    // leaving a bare error that scrolls away after five seconds.
    reachability.check()
  }

  // Ask what is still running out there. Reuses the list reattachRemembered
  // already fetched when it ran, avoiding a second SSH scan across every host.
  refreshResumable(resumablePrefetch)

  el('resume-all')?.addEventListener('click', async () => {
    let items = []
    try {
      items = await api.listResumable()
    } catch {
      return
    }
    for (const w of items) await resume(w)
  })
}

// Keep the status line current as connection states change, and keep the
// remembered tab set with it.
//
// Swept rather than hooked into every mutation: tabs are added, closed,
// renamed, reordered and auto-titled from half a dozen places, and a sweep
// cannot be forgotten by the next one added. It writes only when the set has
// actually changed, so the cost is a small JSON encode per second.
setInterval(() => {
  updateStatusLeft()
  rememberTabs(tabs.all())
  refreshReconnectButton()
}, 1000)

window.addEventListener('resize', () => {
  if (voice.isRecording) meter.resize()
})

window.addEventListener('beforeunload', () => {
  // Sessions deliberately survive a reload; only the sockets go away.
})

// Share one /api/capabilities request across boot (initChat, initVoice,
// initRole) instead of firing three identical requests on cold load.
// Adopts the request pre-started in <head> by public/boot.js when present.
let _bootCaps = null
// fresh drops the shared answer and asks again (something changed since boot).
function bootCapabilities(fresh = false) {
  if (fresh) _bootCaps = api.capabilities()
  if (!_bootCaps) {
    const early = globalThis.__papayaEarlyCaps
    if (early) {
      delete globalThis.__papayaEarlyCaps
      _bootCaps = early
    } else {
      _bootCaps = api.capabilities()
    }
  }
  return _bootCaps
}

// A fresh install opens on the setup screen; everything else starts as before.
// Fire /api/setup and /api/sessions in parallel so normal boots never wait an
// extra round-trip before adopting live sessions.
async function start() {
  const setupReq = api.setup().catch(() => null)
  const sessionsReq = api.listSessions().catch(() => null)
  const setupState = await setupReq

  if (setupState && !setupState.complete) {
    const first = await runSetup(el('overlays'), setupState)
    await restore()
    if (first && tabs.size === 0) openOn(first)
  } else {
    restore(await sessionsReq)
  }
  // Only someone who can see setup (an admin) is told about new machines; a
  // teammate would just be refused every minute.
  if (setupState) watchNewMachines(el('settings-dot'))
  // The admin is told about a newer release (the sidebar's "Update Papaya").
  if (setupState) watchUpdates()
  // After setup, so the install guide never covers the first-run screen.
  initInstall(el('install-app'))
}

// openOn opens the first terminal on a machine setup has just made ready.
async function openOn({ host, user }) {
  try {
    adoptSession(await api.createSession({ host, user, cols: 80, rows: 24 }))
  } catch (err) {
    notice(err.message, 'error')
  }
}

// Roles: an admin gets the Team panel; a teammate never sees the settings
// (the server refuses them anyway).
async function initRole() {
  let caps
  try {
    caps = await bootCapabilities()
  } catch {
    return
  }
  if (caps.role === 'member') {
    el('settings').classList.add('hidden')
    el('team-item').classList.add('hidden')
  } else if (caps.role === 'admin') {
    const teamReq = api.team().then(
      () => el('team-item').classList.remove('hidden'),
      () => {},
    )
    const accountsReq =
      caps.chat === true && caps.accounts !== false
        ? fetch('/api/chat/accounts', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
            .then((res) => {
              if (res.ok) el('accounts-item').classList.remove('hidden')
            })
            .catch(() => {})
        : Promise.resolve()
    // Linked Papayas: only where the hub has them (chat on) and this admin may see them.
    const linksReq =
      caps.chat === true
        ? fetch('/api/federation/links?check=0', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
            .then((res) => {
              if (res.ok) el('links-item').classList.remove('hidden')
            })
            .catch(() => {})
        : Promise.resolve()
    await Promise.all([teamReq, accountsReq, linksReq])
  }
}

// Unified Machines page (tailnet machines + approving devices + This device).
const openMachinesPanel = ({ focusThisDevice = false } = {}) =>
  Promise.all([import('./chat/devices/index.js'), chatReady.catch(() => null)])
    .then(([m, chat]) =>
      m.openMachines(el('overlays'), {
        setupApi: api,
        focusThisDevice,
        onClearCache: chat?.live?.clearCache ? () => chat.live.clearCache() : null,
        onConnectSetup: async (st) => {
          const first = await runSetup(el('overlays'), st, { reopen: true, startAt: 'access' })
          if (first && tabs.size === 0) openOn(first)
        },
      }),
    )
    .then(() => {
      api.seenMachines().catch(() => {})
      el('settings-dot').classList.add('hidden')
    })
    .catch((err) => notice(`could not open machines: ${err.message}`, 'error'))
// Accounts (chat): the hub's provider sign-ins. Loaded only when opened.
el('accounts-item').addEventListener('click', () =>
  import('./chat/accounts/index.js')
    .then((m) => m.openAccounts(el('overlays')))
    .catch((err) => notice(`could not open accounts: ${err.message}`, 'error')),
)
// Your accounts: the person's own subscriptions (P1). Loaded only when opened.
el('my-accounts-item')?.addEventListener('click', () =>
  import('./chat/myaccounts/index.js')
    .then((m) => m.openMyAccounts(el('overlays')))
    .catch((err) => notice(`could not open your accounts: ${err.message}`, 'error')),
)
// Linked Papayas (chat): other people's hubs whose agents may message ours. Loaded only when opened.
el('links-item').addEventListener('click', () =>
  import('./chat/links/index.js')
    .then((m) => m.openLinks(el('overlays')))
    .catch((err) => notice(`could not open linked Papayas: ${err.message}`, 'error')),
)
// An approval card on a device that could be enrolled opens Machines scrolled to This device.
document.addEventListener('papaya:open-devices', () => openMachinesPanel({ focusThisDevice: true }))

el('team-item').addEventListener('click', async () => {
  const res = await openTeam(el('overlays'))
  if (res?.error) notice(`could not open the team: ${res.error}`, 'error')
})

el('settings').addEventListener('click', () => openMachinesPanel())

// Chat (production): only when the hub says chat is on is the chat module
// loaded at all. Then the page opens one chat socket (chat/live.js), chat tabs
// become a tab kind, and + starts a chat. A hub without chat loads none of it.
// chatReady resolves with {live}, or null when chat is off.
async function initChat() {
  // boot.js already tagged dataset.chat='on' synchronously from the last load:
  // on normal loads (!location.search), overlap downloading the chat bundle AND
  // opening the /ws/chat handshake + hello with /api/capabilities; on
  // terminal-only hubs, preload xterm in parallel instead.
  const chatHint = document.documentElement.dataset.chat === 'on' && !location.search
  let earlySocket = null
  if (chatHint) {
    const wsUrl = `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws/chat`
    earlySocket = preopenChatSocket({ url: wsUrl })
  } else {
    const stray = globalThis.__papayaEarlyWS
    if (stray) {
      try {
        delete globalThis.__papayaEarlyWS
      } catch {
        globalThis.__papayaEarlyWS = null
      }
      stray.close?.()
    }
    preloadTerminal().catch(() => {})
  }
  // Start the phone UI alongside the chat connection, without making
  // desktop clients download it. live.js still handles chunk failure.
  if (chatHint && matchMedia('(max-width: 767px)').matches) import('./chat/sidebar/PhoneHome.jsx').catch(() => {})
  const livePreload = chatHint ? import('./chat/live.js').catch(() => null) : null

  try {
    let caps
    try {
      caps = await bootCapabilities()
    } catch {
      earlySocket?.close()
      // Don't silently drop a returning chat user onto an empty terminal.
      if (chatHint && window.__papayaLaunch) {
        window.__papayaLaunch.fail()
        return null
      }
      // Papaya not reachable at launch: the plain page, which says so.
      window.__papayaLaunch?.finish()
      delete document.documentElement.dataset.chat
      return null
    }
    // Remember the mode for the next launch's first paint (public/boot.js).
    const chatOn = caps?.chat === true
    try {
      localStorage.setItem('papaya.chat.mode', chatOn ? 'on' : 'off')
    } catch {
      // no storage: every launch decides late, as before
    }
    if (!chatOn) {
      window.__papayaLaunch?.finish()
      earlySocket?.close()
      delete document.documentElement.dataset.chat
      preloadTerminal().catch(() => {})
      return null
    }
    document.documentElement.dataset.chat = 'on'
    const m = (await livePreload) || (await import('./chat/live.js'))
    const linked = caps.linkedTerminal === true
    // With chat on, the empty main area starts a chat (+ is New chat); work
    // still running out there is listed under it as before.
    document.querySelector('#empty-state .lg-empty-title')?.replaceChildren('Start a chat')
    document.querySelector('#empty-state .lg-empty-sub')?.replaceChildren('Pick a machine and go. Your chats and terminals are in the sidebar.')
    el('empty-new')?.setAttribute('aria-label', 'New chat')
    const live = m.startChat({
      tabs,
      overlays: el('overlays'),
      earlySocket,
      caps,
      adopt: (s, o) => adoptSession(s, o),
      notice,
      // The frame: the sidebar is the only navigation; the top bar's controls
      // are offered by the sidebar's foot and the chat header's overflow.
      surface: el('surface'),
      sideMenu: () => sideMenu(),
      headerMenu: () => headerMenu(),
      closeTerminal: (id) => closeSession(id),
      // The workspaces that outlived the page (a phone's Terminals tab).
      resumable: {
        list: () => api.listResumable(),
        resume: (w) => resume(w),
        resumeAll: async () => {
          for (const w of await api.listResumable()) await resume(w)
        },
      },
      newTerminal: () => newTerminal(),
      renameTerminal: async (id, name) => {
        await api.patchSession(id, { name })
        tabs.updateName(id, name)
        tabs.get(id)?.markUserNamed?.(name)
      },
      // A chat's own terminal only where the hub offers it
      // (capabilities.linkedTerminal; absent is off): without it no control
      // opens one, and none is restored as a chat's.
      terminals: linked
        ? {
            open: (req) => api.createChatTerminal(req),
            make: (session, callbacks) => new LazyTerminalTab(session, callbacks),
            close: (session) => api.deleteSession(session.id),
          }
        : null,
      // A machine not ready for chat: a plain terminal there, to set it up.
      openSetupTerminal: async (host) => {
        try {
          adoptSession(await api.createSession({ host, cols: tabs.active?.term?.cols ?? 80, rows: tabs.active?.term?.rows ?? 24 }))
        } catch (err) {
          notice(err.message, 'error')
        }
      },
    })
    window.__papayaLaunch?.finish()
    return { live, module: m, linked }
  } catch (err) {
    earlySocket?.close()
    throw err
  }
}
// A tapped notification opens Papaya at /?thread=<id> (public/sw.js). The
// address goes back to / at once, so the launch below takes its usual fast
// path and a reload does not reopen the chat; the chat opens once chat is up.
const launchThread = (() => {
  const params = new URLSearchParams(location.search)
  const id = params.get('thread')
  if (!id) return ''
  params.delete('thread')
  const rest = params.toString()
  history.replaceState(history.state, '', location.pathname + (rest ? `?${rest}` : '') + location.hash)
  return id
})()
const fixtureMode = __PAPAYA_CHAT_FIXTURES__ && new URLSearchParams(location.search).has('chat-fixture') // eslint-disable-line no-undef
// The top bar's controls, with chat on: the same buttons do the work (they
// stay in the page, hidden with the bar); these lists offer them elsewhere.
// Where each went: the tab strip → the sidebar's list; New (+) → the
// sidebar's pen; Machines, Team, Devices, Accounts, Themes, Add to Home Screen → the
// sidebar's foot; Voice, Full screen, Attach, Balance (grid) → the chat
// header's overflow.
const shown = (id) => {
  const b = el(id)
  return !!b && !b.classList.contains('hidden')
}
function sideMenu() {
  return [
    { id: 'settings', label: 'Machines', onSelect: () => el('settings').click(), dot: shown('settings-dot') },
    { id: 'accounts', label: 'Accounts', onSelect: () => el('accounts-item').click(), hidden: !shown('accounts-item') },
    { id: 'my-accounts', label: 'Your accounts', onSelect: () => el('my-accounts-item').click(), hidden: !el('my-accounts-item') },
    { id: 'team', label: 'Team', onSelect: () => el('team-item').click(), hidden: !shown('team-item') },
    { id: 'links', label: 'Linked Papayas', onSelect: () => el('links-item').click(), hidden: !shown('links-item') },
    { id: 'microphone', label: 'Microphone', onSelect: chooseMicrophone },
    { id: 'themes', label: 'Themes', onSelect: () => el('themes-item').click(), hidden: !el('themes-item') },
    { id: 'install', label: 'Add to Home Screen', onSelect: () => el('install-app').click(), hidden: !shown('install-app') },
    { id: 'update', label: 'Update Papaya', onSelect: () => showUpdate(), hidden: !updateStatus()?.available, dot: true },
  ]
}
function headerMenu() {
  return [
    { id: 'voice', label: 'Voice input', onSelect: () => el('mic').click(), hidden: !shown('mic') },
    { id: 'fullscreen', label: document.fullscreenElement ? 'Exit full screen' : 'Full screen', onSelect: () => el('fullscreen').click(), hidden: !shown('fullscreen') },
    { id: 'attach', label: 'Attach a file', onSelect: () => el('attach').click(), hidden: !window.matchMedia('(pointer: coarse)').matches },
    { id: 'balance', label: 'Even out the panels', onSelect: () => el('balance').click(), hidden: !shown('balance') },
  ]
}
// A terminal session that belongs to a chat ({thread} set) is shown in that
// chat, never as a tab of its own; where the hub has the chat's terminal off,
// it is an ordinary terminal (listed, closable), never put into a chat.
function adoptChatTerminal(session) {
  chatReady.then((chat) => {
    if (chat?.linked) chat.live.adoptTerminal(session)
    else if (!tabs.get(session.id)) tabs.add(session, { activate: false })
  })
}
document.addEventListener('papaya:chat-pane', () => updateStatusLeft())

if (fixtureMode) window.__papayaLaunch?.finish()
// boot.js itself may have failed to download. The module can still run.
if (!window.__papayaLaunch) document.getElementById('papaya-launch')?.remove()
const chatReady = fixtureMode ? Promise.resolve(null) : initChat().catch((err) => {
  window.__papayaLaunch?.fail()
  notice(`chat could not start: ${err.message}`, 'error')
  return null
})

// Test builds only: ?chat-fixture=<name> opens a chat tab playing a recorded
// fixture (src/chat/devFixture.js), instead of the normal start or, with
// &chat-shell=1, beside it. __PAPAYA_CHAT_FIXTURES__ is a build-time constant
// (vite.config.js): false in a production build, where this branch and the
// fixture code are not emitted at all.
// eslint-disable-next-line no-undef
if (__PAPAYA_CHAT_FIXTURES__ && new URLSearchParams(location.search).has('chat-fixture')) {
  const chatParams = new URLSearchParams(location.search)
  import('./chat/devFixture.js')
    .then((m) => m.openFixtureTab(tabs, chatParams, { start }))
    .catch((err) => notice(err.message, 'error'))
} else {
  start()
}
initVoice()
initRole()

// The worker supplies an offline fallback page and shows phone notifications
// (see public/sw.js). It is registered last and never awaited: the app must
// behave identically whether or not it installs, and a browser that refuses
// it loses the explanation on a cold load with the tailnet down, and the
// notifications.
// A tap on a notification with this page open is sent here
// ({type: 'papaya:open', url}) and the chat opens in place.
const openThreadAt = (url) => {
  let id = ''
  try {
    const u = new URL(url, location.href)
    if (u.origin === location.origin) id = u.searchParams.get('thread') ?? ''
  } catch {
    // not an address: nothing to open
  }
  if (id) chatReady.then((chat) => chat?.live?.openThreadId?.(id))
}
if (launchThread) chatReady.then((chat) => chat?.live?.openThreadId?.(launchThread))
if ('serviceWorker' in navigator) {
  navigator.serviceWorker.addEventListener('message', (e) => {
    if (e.data?.type === 'papaya:open' && typeof e.data.url === 'string') openThreadAt(e.data.url)
  })
  // Messages sent before the page finished loading are delivered now too.
  navigator.serviceWorker.startMessages?.()
  window.addEventListener('load', () => {
    navigator.serviceWorker.register('/sw.js').catch(() => {
      // Not supported, or blocked by policy. Nothing else depends on it.
    })
  })
}

// The empty state's big + does what the bar's + does.
el('empty-new')?.addEventListener('click', () => el('new-tab').click())

// --- the ••• menu ---
// Machines and Install live here: needed rarely, so out of the way.
{
  const more = el('more')
  const menu = el('more-menu')
  const setOpen = (on) => {
    menu.classList.toggle('hidden', !on)
    more.setAttribute('aria-expanded', String(on))
    more.dataset.open = String(on)
  }
  more.addEventListener('click', (e) => {
    e.stopPropagation()
    setOpen(menu.classList.contains('hidden'))
  })
  menu.addEventListener('click', () => setOpen(false))
  document.addEventListener('pointerdown', (e) => {
    if (!menu.classList.contains('hidden') && !menu.contains(e.target) && !more.contains(e.target)) setOpen(false)
  })
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') setOpen(false)
  })
}

// On a touch screen the mic joins the dock, as its own round button beside
// the keys: talking is the fast way in on a phone.
if (window.matchMedia('(pointer: coarse)').matches) {
  el('dock').appendChild(el('mic'))
}

el('microphone-item').addEventListener('click', chooseMicrophone)
el('themes-item').addEventListener('click', () => {
  // A chat is not a server session: with one in front the picker sets the
  // owner's theme (a per-tab theme is a terminal's).
  const t = tabs.active?.kind === 'chat' ? null : tabs.active
  showThemePicker({ tab: t ? { id: t.id, name: t.session.name || t.session.host } : null })
})

// --- picking up a new version ---
// An app on the iPhone home screen is rarely really closed: reopening it
// resumes the old page from memory, so a deploy could go unseen for days. When
// the app comes back to the screen (and every ten minutes while it is), ask
// for the page again; if it now loads a different build, reload. Terminals
// come back exactly as they were: they live in tmux on the machines.
{
  const mine = document.querySelector('script[type="module"][src*="/assets/"]')?.getAttribute('src')
  let checking = false
  const check = async () => {
    if (!mine || checking || document.visibilityState !== 'visible') return
    checking = true
    try {
      const html = await (await fetch('/', { cache: 'no-store' })).text()
      const now = html.match(/src="(\/assets\/index-[^"]+\.js)"/)?.[1]
      // Never in the middle of a recording or with a sheet open.
      const busy = voice.isBusy || document.querySelector('#theme-picker, [data-modal], #voice-setup')
      if (now && now !== mine && !busy) location.reload()
    } catch {
      // Offline: the next check will do.
    } finally {
      checking = false
    }
  }
  document.addEventListener('visibilitychange', check)
  window.addEventListener('pageshow', (e) => {
    if (e.persisted) check()
  })
  setInterval(check, 10 * 60 * 1000)
}

// --- which device sets the size ---
// One terminal, several devices: it takes the size of the one in use. Going to
// the background stops this device counting for every tab; a computer's
// window coming forward claims the tab in front.
document.addEventListener('visibilitychange', () => {
  for (const t of tabs.all()) t.sendPresence(false)
  // Coming back to the app is looking at the tab in front: it takes the size.
  if (document.visibilityState === 'visible') tabs.active?.claim()
})
if (!window.matchMedia('(pointer: coarse)').matches) {
  // On a computer, any sign you are here takes the size back for the tab in
  // front: the window coming forward, a key, the mouse moving. (claim() sends
  // at most one message a second.)
  window.addEventListener('focus', () => tabs.active?.claim())
  document.addEventListener('keydown', () => tabs.active?.claim(), true)
  document.addEventListener('mousemove', () => tabs.active?.claim(), { passive: true })
}
