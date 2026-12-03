// The production entry of chat: loaded by main.js only when /api/capabilities
// says chat is on, so a hub without chat never loads any of this.
//
// - One ChatSocket to /ws/chat for the page. connection.js keeps it open on
//   the page's shared reconnect policy, and every chat tab shares it.
// - Tab kind 'chat' (ChatTab on that socket, the hub's item and history
//   loaders by default).
// - The + menu's choice between a terminal and a chat, with the threads to
//   open, and the new-thread form on its own when no chat window is open.
// - The open chat tabs, remembered in this browser and put back on a reload
//   (each only while the hub still lists its thread).

import { h, render } from 'preact'
import { createSocket } from './socket.js'
import { ChatTab } from './tab.js'
import { chatPage } from './index.js'
import { NewThread, fetchHosts, startOn } from './sidebar/NewThread.jsx'
import { lastMachine, machineChoices } from './sidebar/newThread.js'
import { sessionFor, recallChatTabs, rememberChatTabs, recentThreads } from './liveState.js'

export { tabIdFor, sessionFor, recallChatTabs, rememberChatTabs, recentThreads } from './liveState.js'

function socketUrl(loc = location) {
  return `${loc.protocol === 'https:' ? 'wss' : 'ws'}://${loc.host}/ws/chat`
}

/**
 * Starts chat on the page.
 * @param {{tabs: import('../tabs.js').TabManager, overlays: HTMLElement,
 *   adopt?: (session: object, o?: {activate?: boolean}) => void, notice?: (msg: string, kind?: string) => void}} o
 */
export function startChat({ tabs, overlays, adopt = (s, o) => tabs.add(s, o), notice = () => {}, storage = globalThis.localStorage }) {
  const socket = createSocket({ url: socketUrl() })
  const page = chatPage(socket)
  const threadById = (id) => page.store.selectShell().threads.find((t) => t.id === id) ?? null
  // A thread chosen in a chat window's sidebar opens in its own tab.
  const openById = (id) => {
    const t = threadById(id)
    if (t) openThread(t)
  }
  tabs.registerKind('chat', (session, callbacks) => new ChatTab(session, { ...callbacks, socket, openThread: openById }))

  /** Opens the thread's chat tab, or brings the open one forward. */
  function openThread(thread, { focus = true, machineName = '', activate = true } = {}) {
    const session = sessionFor(thread, machineName)
    const existing = tabs.get(session.id)
    if (existing) {
      if (activate) tabs.activate(session.id)
    } else if (tabs.atLimit) {
      notice('maximum sessions open', 'error')
      return null
    } else adopt(session, { activate })
    const tab = tabs.get(session.id)
    if (focus && activate) requestAnimationFrame(() => tab?.focus())
    return tab
  }

  // After a reload: the chat tabs that were open, once the hub's shell says
  // which threads still exist. Remembering starts only after that, so the
  // list is not overwritten before it is read.
  const remembered = recallChatTabs(storage)
  let restored = false
  const restore = () => {
    if (restored || page.store.selectShell().seq === null) return
    restored = true
    offShell()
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
   * Starts a chat: with one machine a chat can start on, at once; otherwise
   * the machine list in a sheet over the page. Resolves with the thread, or null.
   */
  async function newThread() {
    const [hosts] = await Promise.all([fetchHosts().catch(() => null), shellReady()])
    const choices = machineChoices(page.store.selectShell().machines ?? [], hosts, lastMachine(storage))
    const usable = choices.filter((c) => !c.reason)
    if (usable.length === 1) {
      try {
        const { thread, body } = await startOn(usable[0].name, { storage })
        openThread(thread, { machineName: body.machine })
        return thread
      } catch (err) {
        return sheet(err?.words || 'The chat could not be started.')
      }
    }
    return sheet('')
  }

  /** The machine list in a sheet (a bottom sheet with a grabber on a phone). */
  function sheet(refusal) {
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
        h(NewThread, {
          store: page.store,
          socket,
          storage,
          refusal,
          onClose: () => finish(null),
          onCreated: (thread, created) => {
            finish(thread)
            openThread(thread, { machineName: created?.machine ?? '' })
          },
        }),
        body,
      )
    })
  }

  /** The threads to offer under + now. */
  const threads = () => recentThreads(page.store.selectShell().threads)

  return { socket, store: page.store, connection: page.connection, openThread, newThread, threads }
}

/**
 * The + menu with chat on: a terminal, a chat with an agent, or one of the
 * threads to open. Resolves with 'terminal', 'chat', {thread} or null.
 * @param {HTMLElement} overlays
 * @param {object[]} [threads]  recentThreads(...)
 */
export function chooseKind(overlays, threads = []) {
  return new Promise((resolve) => {
    const root = document.createElement('div')
    root.className = 'lg-scrim fixed inset-0 z-30 grid place-items-center'
    root.dataset.modal = 'new-kind'
    const make = (tag, cls, text) => {
      const n = document.createElement(tag)
      if (cls) n.className = cls
      if (text) n.textContent = text
      return n
    }
    const sheet = make('div', 'lg-sheet w-[min(22rem,calc(100vw-2rem))] p-5')
    sheet.setAttribute('role', 'dialog')
    sheet.setAttribute('aria-modal', 'true')
    sheet.setAttribute('aria-labelledby', 'new-kind-title')
    const title = make('h2', 'lg-sheet-title mb-4', 'New')
    title.id = 'new-kind-title'
    const list = make('div', 'grid gap-2')
    const terminal = make('button', 'lg-pill-btn w-full', 'Terminal')
    terminal.dataset.kind = 'terminal'
    const chat = make('button', 'lg-pill-btn lg-pill-primary w-full', 'Chat with an agent')
    chat.dataset.kind = 'chat'
    list.append(terminal, chat)
    sheet.append(title, list)
    if (threads.length) {
      const head = make('h3', 'text-xs text-text-lo mt-4 mb-2', 'Open a chat')
      head.id = 'new-kind-threads'
      const ul = make('ul', 'grid gap-1 max-h-64 overflow-y-auto')
      ul.setAttribute('aria-labelledby', 'new-kind-threads')
      ul.dataset.chatThreads = ''
      threads.forEach((t, i) => {
        const li = make('li')
        const b = make('button', 'lg-pill-btn w-full text-left truncate')
        b.dataset.thread = String(i)
        b.textContent = t.name || t.title || 'Chat'
        if (t.lastLine) b.title = t.lastLine
        li.appendChild(b)
        ul.appendChild(li)
      })
      sheet.append(head, ul)
    }
    root.appendChild(sheet)
    let done = false
    const finish = (v) => {
      if (done) return
      done = true
      document.removeEventListener('keydown', onKey, true)
      root.remove()
      resolve(v)
    }
    const onKey = (e) => {
      e.stopPropagation()
      if (e.key === 'Escape') {
        e.preventDefault()
        finish(null)
      }
    }
    document.addEventListener('keydown', onKey, true)
    root.addEventListener('click', (e) => {
      const btn = e.target.closest?.('button')
      if (btn?.dataset.kind) finish(btn.dataset.kind)
      else if (btn?.dataset.thread) finish({ thread: threads[Number(btn.dataset.thread)] })
      else if (e.target === root) finish(null)
    })
    overlays.appendChild(root)
    chat.focus()
  })
}
