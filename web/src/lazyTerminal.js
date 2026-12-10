// Lazy loader for TerminalTab (@xterm/xterm + addons + WebGL).
// Chat-first cold loads never download or parse xterm unless a terminal tab
// (or a chat's linked terminal) is actually opened, while TabManager.add stays
// synchronous and keeps a stable DOM host element throughout the handoff.

let terminalModulePromise = null

export function preloadTerminal() {
  if (!terminalModulePromise) {
    terminalModulePromise = import('./terminal.js')
  }
  return terminalModulePromise
}

export class LazyTerminalTab {
  constructor(session, callbacks) {
    this.session = session
    this._callbacks = callbacks
    this._real = null
    this._disposed = false
    this._active = false
    this._syncAlways = false
    this._state = session.state || 'connecting'
    this._attention = Boolean(session.attention)
    this._activity = 'idle'
    this._agentMsg = ''
    this._userNamed = Boolean(session.name && session.name !== session.host)
    this._queued = []

    this.el = document.createElement('div')
    this.el.className = 'term-host'
    this.el.dataset.active = 'false'
    this.el.dataset.terminalId = session.id

    preloadTerminal()
      .then(({ TerminalTab }) => {
        if (this._disposed) return
        const real = new TerminalTab(this.session, { ...this._callbacks, el: this.el })
        this._real = real
        real.syncAlways = this._syncAlways
        if (this._userNamed) real.userNamed = true
        if (this._active) real.activate()
        const queued = this._queued
        this._queued = []
        for (const fn of queued) fn(real)
      })
      .catch((err) => {
        if (this._disposed) return
        this._state = 'closed'
        this._callbacks?.onStateChange?.(this, 'closed')
        this._callbacks?.onNotice?.(`could not load terminal: ${err?.message || err}`, 'error')
      })
  }

  get id() {
    return this.session.id
  }

  get term() {
    return this._real?.term ?? null
  }

  get ws() {
    return this._real?.ws ?? null
  }

  get state() {
    return this._real ? this._real.state : this._state
  }

  set state(v) {
    if (this._real) this._real.state = v
    else this._state = v
  }

  get active() {
    return this._real ? this._real.active : this._active
  }

  set active(v) {
    this._active = Boolean(v)
    if (this._real) this._real.active = this._active
  }

  get attention() {
    return this._real ? this._real.attention : this._attention
  }

  get activity() {
    return this._real ? this._real.activity : this._activity
  }

  get agentMsg() {
    return this._real ? this._real.agentMsg : this._agentMsg
  }

  get syncAlways() {
    return this._real ? this._real.syncAlways : this._syncAlways
  }

  set syncAlways(v) {
    this._syncAlways = Boolean(v)
    if (this._real) this._real.syncAlways = this._syncAlways
  }

  _run(fn) {
    if (this._disposed) return
    if (this._real) fn(this._real)
    else this._queued.push(fn)
  }

  activate() {
    this._active = true
    this.el.dataset.active = 'true'
    if (this._real) this._real.activate()
  }

  deactivate() {
    this._active = false
    this.el.dataset.active = 'false'
    if (this._real) this._real.deactivate()
  }

  onLayoutChange() {
    this._real?.onLayoutChange()
  }

  tick(now, visible) {
    this._real?.tick(now, visible)
  }

  send(data) {
    this._run((r) => r.send(data))
  }

  sendPresence(active) {
    this._run((r) => r.sendPresence(active))
  }

  claim() {
    this._run((r) => r.claim())
  }

  wake() {
    this._run((r) => r.wake())
  }

  reconnectNow() {
    this._run((r) => r.reconnectNow())
  }

  // Looking at the session (the grid's panel focus) dismisses its badge. Before
  // the terminal loads there is only the session's flag to drop.
  clearAttention() {
    if (this._real) this._real.clearAttention()
    else if (this._attention) {
      this._attention = false
      this._callbacks?.onAttention?.(this, false)
      fetch(`/api/sessions/${this.id}/seen`, { method: 'POST' }).catch(() => {})
    }
  }

  focusIfDesktop() {
    this._run((r) => r.focusIfDesktop())
  }

  pasteFromClipboard() {
    this._run((r) => r.pasteFromClipboard())
  }

  handleEvent(raw) {
    this._run((r) => r.handleEvent(raw))
  }

  markUserNamed(name) {
    this._userNamed = true
    this.session.name = name
    if (this._real) this._real.markUserNamed(name)
  }

  findNext(q) {
    this._run((r) => r.findNext(q))
  }

  findPrevious(q) {
    this._run((r) => r.findPrevious(q))
  }

  clearSearch() {
    this._run((r) => r.clearSearch())
  }

  focus() {
    this._run((r) => r.focus())
  }

  dispose() {
    this._disposed = true
    this._queued = []
    if (this._real) {
      this._real.dispose()
      this._real = null
    } else {
      this.el.remove()
    }
  }
}
