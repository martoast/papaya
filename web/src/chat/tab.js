// A tab that hosts a chat thread instead of a terminal. It has the parts of
// TerminalTab's interface that the tab bar, the grid and main.js use, so a
// cell can hold either; the terminal-only calls go to the chat's own
// terminal when it has one (termPane.js), and are no-ops otherwise.
//
// The session object of a chat tab is { id, kind: 'chat', threadId, name,
// host }. TabManager builds this class through registerKind('chat', ...), so
// the terminal code never imports the chat module, and the chat module never
// imports the terminal: the page passes `terminals` (how to open, make and
// close one).

import { isForeground, setForeground } from './foreground.js'
import { mountChat, storeFor } from './index.js'
import { heightAt, heightFor, layoutFor, rememberHeight, terminalRequest, clampHeight } from './termPane.js'

// Socket state as the tab dot names it (tabs.js DOT_CLASS).
const DOT = { connecting: 'connecting', open: 'connected', closed: 'closed' }

const div = (cls) => {
  const n = document.createElement('div')
  n.className = cls
  return n
}
const button = (cls, text) => {
  const b = document.createElement('button')
  b.type = 'button'
  b.className = cls
  b.textContent = text
  return b
}

/**
 * @typedef {object} Terminals  The page's terminals, for a chat's own.
 * @property {(request: {thread: string, cols: number, rows: number}) => Promise<object>} open  POST /api/sessions
 * @property {(session: object, callbacks: object) => object} make  a TerminalTab
 * @property {(session: object) => Promise<void>} close  DELETE /api/sessions/{id}
 */

/** A tab whose cell shows one chat thread, and its terminal beside it when open. */
export class ChatTab {
  /**
   * @param {{id: string, kind: 'chat', threadId: string, name?: string, host?: string}} session
   * @param {{socket: import('./socket.js').ChatSocket, onStateChange?: Function, onRename?: Function, onNotice?: Function,
   *   loadItem?: Function, loadHistory?: Function, openThread?: ((threadId: string) => void)|null,
   *   terminals?: Terminals|null, storage?: Storage}} options
   *   loaders default to the hub's API; openThread opens another thread in its own tab
   */
  constructor(session, { socket, onStateChange, onRename, onNotice, loadItem, loadHistory, openThread = null, navOutside = false, onHome = null, menu = null, terminals = null, onFront = null, storage = globalThis.localStorage, conductorCall = null }) {
    // Who is in front (foreground.js): the page's own rule when given (a phone's home), else this tab's state.
    this.onFront = onFront ?? (() => (this.active ? setForeground(session.threadId) : isForeground(session.threadId) && setForeground(null)))
    this.session = session
    this.kind = 'chat'
    this.active = false
    this.attention = false
    this.activity = 'idle'
    this.agentMsg = ''
    this.syncAlways = false
    this.terminals = terminals
    this.onNotice = onNotice
    this.storage = storage
    this.term = null // the chat's terminal (a TerminalTab), while open
    this.termListeners = new Set()
    this.termSession = null
    this.pane = 'chat' // the pane shown when they are tabs: 'chat' | 'terminal'

    this.el = div('chat-host')
    this.el.dataset.active = 'false'
    this.el.dataset.chatTabId = session.id
    this.el.dataset.terminal = 'closed'
    this.el.dataset.pane = 'chat'
    this.chatPane = div('chat-pane-chat')
    this.termPane = div('chat-pane-term')
    // The drawer's top edge resizes it (17.7).
    this.edge = div('chat-term-edge')
    this.edge.setAttribute('role', 'separator')
    this.edge.setAttribute('aria-orientation', 'horizontal')
    this.edge.setAttribute('aria-label', 'Resize the terminal')
    this.edge.tabIndex = 0
    this.termHead = div('chat-term-head')
    // On a phone the terminal is a page: the way back to the chat.
    this.termBack = button('chat-btn chat-term-back', '‹ Chat')
    this.termBack.addEventListener('click', () => this.showPane('chat', { focus: true }))
    this.termTitle = document.createElement('span')
    this.termTitle.className = 'chat-term-title'
    // Room for what an agent does in this terminal (typing, Stop): not built yet.
    this.termAgent = document.createElement('span')
    this.termAgent.className = 'chat-term-agent'
    this.termAgent.dataset.agentSlot = ''
    this.termClose = button('chat-btn chat-term-close', 'Close')
    this.termClose.setAttribute('aria-label', 'Close the terminal')
    this.termClose.addEventListener('click', () => this.closeTerminal())
    this.termHide = button('chat-btn chat-term-hide', 'Hide')
    this.termHide.setAttribute('aria-label', 'Hide the terminal')
    this.termHide.addEventListener('click', () => this.setHidden(true))
    this.termHead.append(this.termBack, this.termTitle, this.termAgent, this.termHide, this.termClose)
    this.termBody = div('chat-term-body')
    this.termPane.append(this.edge, this.termHead, this.termBody)
    this.el.append(this.chatPane, this.termPane)
    this.height = heightFor(session.threadId, globalThis.innerHeight || 800, storage)
    this.el.style.setProperty('--term-h', `${this.height}px`)
    this.hidden = false // the drawer, hidden by the header's toggle (its session goes on)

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
    this.unmount = mountChat(this.chatPane, {
      socket,
      threadId: session.threadId,
      openThread,
      navOutside,
      onHome,
      menu,
      conductorCall,
      // For the chat header's Terminal button: open, focus or close it here.
      terminal: terminals
        ? {
            isOpen: () => !!this.term,
            subscribe: (fn) => {
              this.termListeners.add(fn)
              return () => this.termListeners.delete(fn)
            },
            onToggle: () => this.toggleTerminal(),
          }
        : null,
      ...(loadItem ? { loadItem } : {}),
      ...(loadHistory ? { loadHistory } : {}),
    })

    // The header's Terminal button: open it, or bring it forward.
    this.el.addEventListener('papaya:chat-terminal', () => this.toggleTerminal())
    this.wireEdge()
    this.layout = layoutFor(globalThis.innerWidth || 1280)
    this.resizeObserver = new ResizeObserver(() => this.relayout())
    this.resizeObserver.observe(this.el)
  }

  get id() {
    return this.session.id
  }

  get focused() {
    return this.active
  }

  /** Whether the terminal is what this tab shows (the keypad then types into it). */
  get showsTerminal() {
    return !!this.term && this.layout === 'page' && this.pane === 'terminal'
  }

  // --- the terminal ---

  /**
   * The header's Terminal button: opens the terminal; when it is open, on a
   * desktop shows or hides the drawer (its session goes on), on a phone goes
   * to it, or back to the chat.
   */
  toggleTerminal() {
    if (!this.term) return this.openTerminal()
    if (this.layout === 'page') return this.showPane(this.pane === 'terminal' ? 'chat' : 'terminal', { focus: true })
    if (this.hidden) {
      this.setHidden(false)
      this.showPane('terminal', { focus: true })
    } else this.setHidden(true)
  }

  setHidden(hidden) {
    this.hidden = hidden
    this.el.dataset.terminal = this.term ? (hidden ? 'hidden' : 'open') : 'closed'
    if (hidden) this.showPane('chat', { focus: true })
    else this.relayout()
    this.notify()
  }

  notify() {
    for (const fn of [...this.termListeners]) fn(!!this.term && !this.hidden)
  }

  /** Opens the chat's terminal, or brings it forward when it is open. */
  async openTerminal() {
    if (this.term) {
      this.setHidden(false)
      this.showPane('terminal', { focus: true })
      return
    }
    if (!this.terminals || this.opening) return
    this.opening = true
    try {
      const session = await this.terminals.open(terminalRequest(this.session.threadId))
      this.attachTerminal(session)
      this.showPane('terminal', { focus: true })
    } catch (err) {
      this.onNotice?.(`Could not open the terminal: ${err?.message || err}`, 'error')
    } finally {
      this.opening = false
    }
  }

  /** Puts an existing terminal session of this chat in its pane (after a reload too). */
  attachTerminal(session) {
    if (this.term || !this.terminals) return
    this.termSession = session
    this.term = this.terminals.make(session, {
      onStateChange: () => {},
      onRename: () => {},
      onNotice: this.onNotice,
      onAttention: () => {},
      onActivity: () => {},
      onClipboardPending: () => {},
    })
    this.termBody.appendChild(this.term.el)
    const where = [session.user && session.host ? `${session.user}@${session.host}` : session.host, session.cwd].filter(Boolean).join(' · ')
    this.termTitle.textContent = where ? `Terminal · ${where}` : 'Terminal'
    this.termTitle.title = this.termTitle.textContent
    this.hidden = false
    this.el.dataset.terminal = 'open'
    this.relayout()
    if (this.active && this.layout === 'drawer') this.term.activate()
    this.announce()
    this.notify()
  }

  /** Closes the terminal (its session ends); the chat gets the whole space. */
  async closeTerminal() {
    const session = this.termSession
    this.detachTerminal()
    if (session) await this.terminals?.close(session).catch(() => {})
    this.showPane('chat', { focus: true })
  }

  detachTerminal() {
    this.term?.dispose()
    this.term = null
    this.termSession = null
    this.el.dataset.terminal = 'closed'
    this.relayout()
    this.notify()
  }

  /** The pane shown when they are tabs; in a split, where focus goes. */
  showPane(pane, { focus = false } = {}) {
    this.pane = pane === 'terminal' && this.term ? 'terminal' : 'chat'
    this.el.dataset.pane = this.pane
    if (this.term && this.pane === 'terminal') {
      if (this.active) this.term.activate()
      requestAnimationFrame(() => this.term?.onLayoutChange())
    }
    if (focus) {
      if (this.pane === 'terminal') this.term?.focus()
      else this.focusChat()
    }
    this.announce()
  }

  /** Tells the page which pane is in front (the keypad follows it). */
  announce() {
    this.el.dispatchEvent(new CustomEvent('papaya:chat-pane', { bubbles: true, detail: { pane: this.pane, terminal: !!this.term } }))
  }

  relayout() {
    this.layout = layoutFor(globalThis.innerWidth || 1280)
    this.el.dataset.layout = this.layout
    // The window may have shrunk: the drawer stays within 75% of it.
    this.setHeight(this.height)
    if (this.term) requestAnimationFrame(() => this.term?.onLayoutChange())
  }

  wireEdge() {
    const bottom = () => this.el.getBoundingClientRect().bottom
    this.edge.addEventListener('pointerdown', (e) => {
      e.preventDefault()
      this.edge.setPointerCapture?.(e.pointerId)
      this.el.dataset.dragging = 'true'
      const move = (ev) => this.setHeight(heightAt(ev.clientY, bottom(), globalThis.innerHeight || 800))
      const end = () => {
        this.edge.removeEventListener('pointermove', move)
        this.edge.removeEventListener('pointerup', end)
        this.edge.removeEventListener('pointercancel', end)
        delete this.el.dataset.dragging
        rememberHeight(this.session.threadId, this.height, this.storage)
        this.term?.onLayoutChange()
      }
      this.edge.addEventListener('pointermove', move)
      this.edge.addEventListener('pointerup', end)
      this.edge.addEventListener('pointercancel', end)
    })
    // Arrow keys move it by 20 px.
    this.edge.addEventListener('keydown', (e) => {
      const step = e.key === 'ArrowUp' ? 20 : e.key === 'ArrowDown' ? -20 : 0
      if (!step) return
      e.preventDefault()
      this.setHeight(this.height + step)
      rememberHeight(this.session.threadId, this.height, this.storage)
      this.term?.onLayoutChange()
    })
  }

  setHeight(px) {
    this.height = clampHeight(px, globalThis.innerHeight || 800)
    this.el.style.setProperty('--term-h', `${this.height}px`)
    this.edge.setAttribute('aria-valuenow', String(this.height))
    if (this.term) requestAnimationFrame(() => this.term?.onLayoutChange())
  }

  // --- the tab interface ---

  activate() {
    this.active = true
    this.el.dataset.active = 'true'
    this.el.inert = false
    this.onFront()
    // Shown first, then the held updates: what they check (seen, focus) sees an active page.
    this.unmount?.resume?.()
    if (this.term && ((this.layout === 'drawer' && !this.hidden) || this.pane === 'terminal')) this.term.activate()
    this.announce()
  }

  deactivate() {
    this.active = false
    // Not in front: it can neither answer nor be focused nor speak (Sol).
    this.onFront()
    this.unmount?.pause?.()
    this.el.dataset.active = 'false'
    this.el.inert = true
    this.term?.deactivate()
  }

  focusChat() {
    const target = this.chatPane.querySelector('[data-composer]') ?? this.chatPane.querySelector('.chat-scroll')
    target?.focus({ preventScroll: true })
  }

  /** Focuses the composer (the timeline when there is none), or the terminal when it is in front. */
  focus() {
    if (this.showsTerminal) this.term.focus()
    else this.focusChat()
  }

  /** The keypad's clipboard button: pastes text into the composer, or the terminal in front. */
  async pasteFromClipboard() {
    if (this.showsTerminal) return this.term.pasteFromClipboard?.()
    const area = this.chatPane.querySelector('[data-composer]')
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
    this.resizeObserver.disconnect()
    this.unwatch()
    this.unfollow()
    this.unmount()
    // The terminal's session is not ended: reopening the chat finds it again.
    this.term?.dispose()
    this.term = null
    this.el.remove()
  }

  onLayoutChange() {
    this.relayout()
  }
  tick(...args) {
    this.term?.tick?.(...args)
  }
  clearAttention() {}
  focusIfDesktop() {
    if (!globalThis.matchMedia?.('(pointer: coarse)').matches) this.focus()
  }
  /** Terminal key sequences from the touch keypad: to the terminal when it is in front. */
  send(data) {
    if (this.showsTerminal) this.term.send(data)
  }
  /** The page came back: the chat socket checks itself (connection.js), and the terminal too. */
  wake() {
    this.unmount.connection?.wake()
    this.term?.wake()
  }

  /** After "confirm it is you": a new connection, so its hello says approveHere. */
  refreshSession() {
    this.unmount.connection?.refresh()
  }

  /** Reconnect now, skipping the backoff (after a probe). */
  reconnectNow() {
    this.unmount.connection?.reconnectNow()
    this.term?.reconnectNow()
  }
  claim() {}
  sendPresence() {}
  markUserNamed() {}
}
