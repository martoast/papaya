// Development entry: `?chat-fixture=<name>` opens one chat tab driven by the
// mock socket playing fixtures/<name>.json. Loaded only when that parameter is
// present (main.js imports it dynamically), so nothing changes for anyone
// else. `&chat-realtime=0` plays the fixture as fast as possible instead of at
// its recorded pace.
//
// The mock is exposed as window.papayaChatMock so a test can answer an
// `_expect` point (mock.send(...)) and read mock.mismatches; the Markdown
// render counter as window.papayaChatStats. `?chat-fixture=big-2000` opens a
// synthetic thread of about 2,000 rows (at most 5,000), `&chat-history=<turns>`
// keeps only the newest turns in its snapshot, and window.papayaChatDev has
// remount() and itemDelayMs for the lifecycle and loading tests.
// `&chat-goal=active|paused|met|over|none` gives the thread a goal and lets
// the fake hub answer the page's goal changes (goal/devGoal.js).
// `&chat-waiting=mixed|decisions|empty` shows "Waiting on you" (its entry,
// and its sheet opened) over the fixture, on an in-memory hub
// (waiting/devWaiting.js); `&chat-waiting-open=0` leaves the sheet closed.

import { createMockSocket } from './mockSocket.js'
import { ChatTab } from './tab.js'
import { markdownStats } from './markdown/Markdown.jsx'
import { bigThread } from './devBigThread.js'
import { createWakeListener } from './conductor/wakeListener.js'
import { withGoal } from './goal/devGoal.js'

const MAX_BIG_ROWS = 5000

const CAPS = ['commandStatus', 'planMode', 'steer', 'queueEdit', 'attachments']
const APPROVAL = ['here', 'confirm', 'enrol', 'other_device', 'paused']
const PILOT = { commandStatus: true, planMode: false, steer: false, queueEdit: true, attachments: false, approveHere: true, approval: 'here' }
const MODELS = ['opus', 'sonnet', 'haiku']

// &chat-caps=commandStatus,approval=confirm: those granted, the rest off
// (approval defaults to other_device; approveHere follows approval).
function helloFor(spec) {
  if (spec === 'none') return null
  if (!spec) return { ...PILOT, models: MODELS }
  const tokens = spec.split(',')
  const on = new Set(tokens)
  const asked = tokens.find((t) => t.startsWith('approval='))?.slice(9)
  const approval = APPROVAL.includes(asked) ? asked : on.has('approveHere') ? 'here' : 'other_device'
  return { ...Object.fromEntries(CAPS.map((c) => [c, on.has(c)])), approveHere: approval === 'here', approval, models: MODELS }
}

const fixtures = import.meta.glob('./fixtures/*.json', { import: 'default' })

/**
 * Opens the fixture's chat tab.
 * @param {import('../tabs.js').TabManager} tabs
 * @param {URLSearchParams} params  The page's query.
 * @returns {Promise<void>} rejects with a message when the fixture does not exist
 */
export async function openFixtureTab(tabs, params, { start } = {}) {
  // &chat-shell=1: the normal start too, so terminal tabs and the chat tab coexist.
  if (params.get('chat-shell') === '1') start?.()
  const name = params.get('chat-fixture') ?? ''
  // big-<rows>: the synthetic long thread for the scrolling test, at most 5,000 rows.
  const big = name.match(/^big-(\d{1,4})$/)
  if (big && Number(big[1]) > MAX_BIG_ROWS) throw new Error(`big-<rows> is at most ${MAX_BIG_ROWS}`)
  const history = Number(params.get('chat-history') ?? 0)
  const synthetic = big ? bigThread(Number(big[1]), { snapshotTurns: Number.isFinite(history) ? Math.min(history, MAX_BIG_ROWS) : 0 }) : null
  const load = synthetic ? async () => synthetic.fixture : /^[a-z0-9-]+$/.test(name) ? fixtures[`./fixtures/${name}.json`] : undefined
  if (!load) throw new Error(`no chat fixture named "${name}"`)
  const loaded = await load()
  const goalPreview = params.has('chat-goal') ? withGoal(loaded, params.get('chat-goal')) : null
  const fixture = goalPreview ? goalPreview.fixture : loaded
  window.papayaChatStats = markdownStats

  // The fake hub's hello: the pilot's by default (on an enrolled device);
  // &chat-caps=none sends none (everything off); &chat-caps=a,b grants only those.
  const socket = createMockSocket({ fixture, realtime: params.get('chat-realtime') !== '0', hello: helloFor(params.get('chat-caps')), respond: goalPreview?.respond ?? null })
  window.papayaChatMock = socket
  // Test hooks: re-create the view, and slow the body loader down.
  const dev = {
    itemDelayMs: 0,
    remount: () => tabs.get(`chat-fixture-${name}`)?.remount(),
    refreshSession: () => tabs.get(`chat-fixture-${name}`)?.refreshSession(),
  }
  window.papayaChatDev = dev
  // Test hook: the wake word's listener in this browser, as wake mode runs it
  // (tests/chat/wake.spec.js). Resolves with the first score that woke it.
  window.papayaWakeTest = () =>
    new Promise((resolve, reject) => {
      const l = createWakeListener({ onWake: (score) => { l.stop(); resolve(score) } })
      l.start().catch(reject)
      window.papayaWakeState = () => l.state()
    })
  const delayed = (fn) => async (...args) => {
    if (dev.itemDelayMs) await new Promise((r) => setTimeout(r, dev.itemDelayMs))
    return fn(...args)
  }
  const loaders = synthetic ? { loadItem: delayed(synthetic.loadItem), loadHistory: synthetic.loadHistory } : {}
  tabs.registerKind('chat', (session, callbacks) => new ChatTab(session, { ...callbacks, socket, ...loaders }))

  // A thread fixture starts with its snapshot. The shell fixture has none: its
  // tab shows the first listed thread, which never loads (the sidebar that
  // shows the shell is package U6).
  const first = fixture.frames.find((f) => f.frame?.threadId)?.frame
  if (!first) socket.subscribeShell()
  if (params.has('chat-waiting')) showWaitingPreview(params)
  tabs.add({
    id: `chat-fixture-${name}`,
    kind: 'chat',
    threadId: first?.threadId ?? fixture.frames[0]?.frame?.threads?.[0]?.id ?? '',
    name: first?.thread?.name || first?.thread?.title || name,
    host: 'fixture',
    user: 'fixture',
  })
}

// "Waiting on you" over the fixture, on an in-memory hub; a chat it opens is
// only named in the page's title (the fixture has one chat).
async function showWaitingPreview(params) {
  const [{ h, render }, { WaitingShelf }, { waitingPreset, createFakeWaitingApi }] = await Promise.all([
    import('preact'),
    import('./waiting/WaitingView.jsx'),
    import('./waiting/devWaiting.js'),
  ])
  const api = createFakeWaitingApi(waitingPreset(params.get('chat-waiting')), { win: window })
  window.papayaWaitingFake = api
  const host = document.createElement('div')
  host.className = 'waiting-preview'
  host.style.cssText = 'position:fixed;top:8px;right:8px;z-index:50;width:280px'
  document.body.append(host)
  const onOpen = (id) => {
    document.title = `opened ${id}`
  }
  render(h(WaitingShelf, { onOpen, variant: 'nav', api, startOpen: params.get('chat-waiting-open') !== '0' }), host)
}
