// The production entry of chat: loaded by main.js only when /api/capabilities
// says chat is on, so a hub without chat never loads any of this.
//
// - One ChatSocket to /ws/chat for the page. connection.js keeps it open on
//   the page's shared reconnect policy, and every chat tab shares it.
// - Tab kind 'chat' (ChatTab on that socket, the hub's item and history
//   loaders by default).
// - The + menu's choice between a terminal and a chat, and the new-thread
//   form on its own when no chat window is open.

import { h, render } from 'preact'
import { createSocket } from './socket.js'
import { ChatTab } from './tab.js'
import { chatPage } from './index.js'
import { NewThread } from './sidebar/NewThread.jsx'

/** The chat tab's id for a thread: one tab per thread on a page. */
export const tabIdFor = (threadId) => `chat:${threadId}`

/** The session object of a chat tab for a thread (tabs.js). */
export function sessionFor(thread) {
  return {
    id: tabIdFor(thread.id),
    kind: 'chat',
    threadId: thread.id,
    name: thread.name || thread.title || 'Chat',
    host: thread.machine || '',
    user: thread.sshUser || '',
  }
}

function socketUrl(loc = location) {
  return `${loc.protocol === 'https:' ? 'wss' : 'ws'}://${loc.host}/ws/chat`
}

/**
 * Starts chat on the page.
 * @param {{tabs: import('../tabs.js').TabManager, overlays: HTMLElement,
 *   adopt?: (session: object) => void, notice?: (msg: string, kind?: string) => void}} o
 */
export function startChat({ tabs, overlays, adopt = (s) => tabs.add(s), notice = () => {} }) {
  const socket = createSocket({ url: socketUrl() })
  const page = chatPage(socket)
  tabs.registerKind('chat', (session, callbacks) => new ChatTab(session, { ...callbacks, socket }))

  /** Opens the thread's chat tab, or brings the open one forward. */
  function openThread(thread, { focus = true } = {}) {
    const session = sessionFor(thread)
    const existing = tabs.get(session.id)
    if (existing) tabs.activate(session.id)
    else if (tabs.atLimit) {
      notice('maximum sessions open', 'error')
      return null
    } else adopt(session)
    const tab = tabs.get(session.id)
    if (focus) requestAnimationFrame(() => tab?.focus())
    return tab
  }

  /** The new-thread form in a sheet over the page. Resolves with the thread, or null. */
  function newThread() {
    return new Promise((resolve) => {
      const root = document.createElement('div')
      root.className = 'chat-new-overlay'
      root.dataset.modal = 'new-chat'
      const sheet = document.createElement('div')
      sheet.className = 'chat-new-sheet'
      sheet.setAttribute('role', 'dialog')
      sheet.setAttribute('aria-modal', 'true')
      sheet.setAttribute('aria-labelledby', 'chat-new-title')
      root.appendChild(sheet)
      const opener = document.activeElement
      let done = false
      const finish = (thread) => {
        if (done) return
        done = true
        render(null, sheet)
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
          onClose: () => finish(null),
          onCreated: (thread) => {
            finish(thread)
            openThread(thread)
          },
        }),
        sheet,
      )
    })
  }

  return { socket, store: page.store, connection: page.connection, openThread, newThread }
}

/**
 * The + menu with chat on: a terminal, or a chat with an agent. Resolves with
 * 'terminal', 'chat' or null.
 * @param {HTMLElement} overlays
 */
export function chooseKind(overlays) {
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
      const kind = e.target.closest?.('[data-kind]')?.dataset.kind
      if (kind) finish(kind)
      else if (e.target === root) finish(null)
    })
    overlays.appendChild(root)
    root.querySelector('[data-kind="chat"]').focus()
  })
}
