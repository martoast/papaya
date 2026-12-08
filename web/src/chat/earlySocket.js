// Speculative early /ws/chat pre-open (started in public/boot.js before
// index.js finishes loading, or in main.js while the chat bundle downloads and
// /api/capabilities resolves, only when chat was already confirmed on). Zero
// dependencies so main.js stays tiny.
//
// Security invariant: only the WebSocket handshake + server hello run early.
// No shell.subscribe or thread.subscribe is sent until the initialized chat
// client confirms chat-on and processes hello. Buffered frames are bounded in
// bytes and lifetime and wiped on take() or close().

export const EARLY_TIMEOUT_MS = 10_000
export const EARLY_MAX_BYTES = 262_144

/**
 * Adopts an early socket handle started by public/boot.js (if any), or opens
 * /ws/chat immediately for handshake + hello only, buffering early server
 * frames (bounded in bytes and lifetime) until createSocket adopts or closes
 * the connection.
 * @param {{ url: string, WebSocketImpl?: typeof WebSocket, win?: object,
 *   timeoutMs?: number, maxBytes?: number, setTimeoutImpl?: typeof setTimeout,
 *   clearTimeoutImpl?: typeof clearTimeout }} o
 */
export function preopenChatSocket({
  url,
  WebSocketImpl = globalThis.WebSocket,
  win = globalThis,
  timeoutMs = EARLY_TIMEOUT_MS,
  maxBytes = EARLY_MAX_BYTES,
  setTimeoutImpl = globalThis.setTimeout,
  clearTimeoutImpl = globalThis.clearTimeout,
}) {
  const boot = win && win.__papayaEarlyWS
  if (boot) {
    try {
      delete win.__papayaEarlyWS
    } catch {
      win.__papayaEarlyWS = null
    }
    if (typeof boot.take === 'function' && typeof boot.close === 'function') {
      return boot
    }
  }
  if (!WebSocketImpl) return null
  let ws
  try {
    ws = new WebSocketImpl(url)
  } catch {
    return null
  }
  const buffered = []
  let bufferedBytes = 0
  let closed = false
  let taken = false
  let timer = null

  const clearTimer = () => {
    if (timer !== null) {
      clearTimeoutImpl?.(timer)
      timer = null
    }
  }

  const close = () => {
    if (taken) return
    taken = true
    closed = true
    clearTimer()
    buffered.length = 0
    bufferedBytes = 0
    ws.onopen = ws.onmessage = ws.onclose = ws.onerror = null
    try {
      ws.close()
    } catch {
      // already closed
    }
  }

  const take = () => {
    if (taken) return null
    taken = true
    clearTimer()
    ws.onopen = ws.onmessage = ws.onclose = ws.onerror = null
    if (closed || ws.readyState >= 2) {
      buffered.length = 0
      bufferedBytes = 0
      try {
        ws.close()
      } catch {
        // already closed
      }
      return null
    }
    const out = buffered.slice()
    buffered.length = 0
    bufferedBytes = 0
    return { ws, buffered: out }
  }

  if (timeoutMs > 0 && typeof setTimeoutImpl === 'function') {
    timer = setTimeoutImpl(close, timeoutMs)
  }

  ws.onmessage = (event) => {
    if (taken || closed) return
    if (typeof event.data !== 'string') {
      close()
      return
    }
    let type = ''
    try {
      const parsed = JSON.parse(event.data)
      type = parsed && typeof parsed.type === 'string' ? parsed.type : ''
    } catch {
      return
    }
    // Buffer only connection-level metadata before chat initialization; drop unsolicited notices/captions/snapshots.
    if (type !== 'hello' && type !== 'providers' && type !== 'usage') return
    bufferedBytes += event.data.length
    if (maxBytes > 0 && bufferedBytes > maxBytes) {
      close()
      return
    }
    buffered.push(event.data)
  }
  ws.onclose = () => {
    closed = true
    buffered.length = 0
    bufferedBytes = 0
    clearTimer()
  }
  ws.onerror = () => {}

  return { take, close }
}
