// Development entry: `?chat-fixture=<name>` opens one chat tab driven by the
// mock socket playing fixtures/<name>.json. Loaded only when that parameter is
// present (main.js imports it dynamically), so nothing changes for anyone
// else. `&chat-realtime=0` plays the fixture as fast as possible instead of at
// its recorded pace.
//
// The mock is exposed as window.papayaChatMock so a test can answer an
// `_expect` point (mock.send(...)) and read mock.mismatches; the Markdown
// render counter as window.papayaChatStats. `?chat-fixture=big-2000` opens a
// synthetic thread of about 2,000 rows.

import { createMockSocket } from './mockSocket.js'
import { ChatTab } from './tab.js'
import { markdownStats } from './markdown/Markdown.jsx'
import { bigThread } from './devBigThread.js'

const fixtures = import.meta.glob('./fixtures/*.json', { import: 'default' })

/**
 * Opens the fixture's chat tab.
 * @param {import('../tabs.js').TabManager} tabs
 * @param {URLSearchParams} params  The page's query.
 * @returns {Promise<void>} rejects with a message when the fixture does not exist
 */
export async function openFixtureTab(tabs, params) {
  const name = params.get('chat-fixture') ?? ''
  // big-<rows>: the synthetic long thread for the scrolling test.
  const big = name.match(/^big-(\d{1,5})$/)
  const load = big ? async () => bigThread(Number(big[1])) : /^[a-z0-9-]+$/.test(name) ? fixtures[`./fixtures/${name}.json`] : undefined
  if (!load) throw new Error(`no chat fixture named "${name}"`)
  const fixture = await load()
  window.papayaChatStats = markdownStats

  const socket = createMockSocket({ fixture, realtime: params.get('chat-realtime') !== '0' })
  window.papayaChatMock = socket
  tabs.registerKind('chat', (session, callbacks) => new ChatTab(session, { ...callbacks, socket }))

  // A thread fixture starts with its snapshot. The shell fixture has none: its
  // tab shows the first listed thread, which never loads (the sidebar that
  // shows the shell is package U6).
  const first = fixture.frames.find((f) => f.frame?.threadId)?.frame
  if (!first) socket.subscribeShell()
  tabs.add({
    id: `chat-fixture-${name}`,
    kind: 'chat',
    threadId: first?.threadId ?? fixture.frames[0]?.frame?.threads?.[0]?.id ?? '',
    name: first?.thread?.name || first?.thread?.title || name,
    host: 'fixture',
    user: 'fixture',
  })
}
