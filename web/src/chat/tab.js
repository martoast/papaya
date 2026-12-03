// A tab that hosts a chat thread instead of a terminal. It has the parts of
// TerminalTab's interface that the tab bar, the grid and main.js use, so a
// cell can hold either; the terminal-only calls are no-ops here.
//
// The session object of a chat tab is { id, kind: 'chat', threadId, name,
// host }. TabManager builds this class through registerKind('chat', ...), so
// the terminal code never imports the chat module.

import { mountChat, storeFor } from './index.js'

// Socket state as the tab dot names it (tabs.js DOT_CLASS).
const DOT = { connecting: 'connecting', open: 'connected', closed: 'closed' }

/** A tab whose cell shows one chat thread. */
export class ChatTab {
  /**
   * @param {{id: string, kind: 'chat', threadId: string, name?: string, host?: string}} session
   * @param {{socket: import('./socket.js').ChatSocket, onStateChange?: (tab: ChatTab, state: string) => void,
   *   loadItem?: Function, loadHistory?: Function, openThread?: ((threadId: string) => void)|null}} options
 *   loaders default to the hub's API; openThread opens another thread in its own tab
   */
  constructor(session, { socket, onStateChange, onRename, loadItem, loadHistory, openThread = null, navOutside = false, onHome = null, menu = null }) {
    this.session = session
    this.kind = 'chat'
    this.active = false
    this.attention = false
    this.activity = 'idle'
    this.agentMsg = ''
    this.syncAlways = false

    this.el = document.createElement('div')
    this.el.className = 'chat-host'
    this.el.dataset.active = 'false'
    this.el.dataset.chatTabId = session.id

    this.state = DOT[socket.state] ?? 'connecting'
    this.unwatch = socket.watchState((s) => {
      this.state = DOT[s] ?? 'connecting'
      onStateChange?.(this, this.state)
    })
    // The tab is named after its thread, and follows a rename (or the title
    // the hub gives it from the first message).
    const store = storeFor(socket)
    const follow = () => {
      const t = store.selectThread(session.threadId)
      const name = t?.name || t?.title
      if (name && name !== this.session.name) {
        this.session.name = name
        onRename?.(this, name)
      }
    }
    this.unfollow = store.subscribe(session.threadId, follow)
    this.unmount = mountChat(this.el, {
      socket,
      threadId: session.threadId,
      openThread,
      navOutside,
      onHome,
      menu,
      ...(loadItem ? { loadItem } : {}),
      ...(loadHistory ? { loadHistory } : {}),
    })
  }

  get id() {
    return this.session.id
  }

  get focused() {
    return this.active
  }

  activate() {
    this.active = true
    this.el.dataset.active = 'true'
  }

  deactivate() {
    this.active = false
    this.el.dataset.active = 'false'
  }

  /** Focuses the composer (the timeline when there is none). */
  focus() {
    const target = this.el.querySelector('[data-composer]') ?? this.el.querySelector('.chat-scroll')
    target?.focus({ preventScroll: true })
  }

  /** The keypad's clipboard button: pastes text into the composer. */
  async pasteFromClipboard() {
    const area = this.el.querySelector('[data-composer]')
    if (!area) return
    let text = ''
    try {
      text = await navigator.clipboard.readText()
    } catch {
      return
    }
    if (!text) return
    area.focus({ preventScroll: true })
    area.setRangeText(text, area.selectionStart, area.selectionEnd, 'end')
    area.dispatchEvent(new Event('input', { bubbles: true }))
  }

  /** Re-creates the view (tests: what a navigation back to it does). */
  remount() {
    this.unmount.remount?.()
  }

  dispose() {
    this.unwatch()
    this.unfollow()
    this.unmount()
    this.el.remove()
  }

  // Terminal-only parts of the tab interface: nothing to do for a chat.
  onLayoutChange() {}
  tick() {}
  clearAttention() {}
  focusIfDesktop() {
    if (!globalThis.matchMedia?.('(pointer: coarse)').matches) this.focus()
  }
  // Terminal key sequences from the touch keypad mean nothing to a chat.
  send() {}
  /** The page came back: the chat socket checks itself (connection.js). */
  wake() {
    this.unmount.connection?.wake()
  }

  /** After "confirm it is you": a new connection, so its hello says approveHere. */
  refreshSession() {
    this.unmount.connection?.refresh()
  }

  /** Reconnect now, skipping the backoff (after a probe). */
  reconnectNow() {
    this.unmount.connection?.reconnectNow()
  }
  claim() {}
  sendPresence() {}
  markUserNamed() {}
}
