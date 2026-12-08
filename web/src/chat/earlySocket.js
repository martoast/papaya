// Speculative early /ws/chat pre-open (started in public/boot.js before
// index.js finishes loading, or in main.js while the chat bundle downloads and
// /api/capabilities resolves, only when chat was already confirmed on). Zero
// dependencies so main.js stays tiny.

/**
 * Adopts an early socket started by public/boot.js (if any), or opens /ws/chat
 * immediately, sending shell.subscribe (and thread.subscribe for
 * selectedThreadId when set) as soon as the socket opens and buffering early
 * server frames until createSocket adopts the connection.
 * @param {{ url: string, selectedThreadId?: string, WebSocketImpl?: typeof WebSocket, win?: object }} o
 */
export function preopenChatSocket({ url, selectedThreadId = '', WebSocketImpl = globalThis.WebSocket, win = globalThis }) {
  const boot = win && win.__papayaEarlyWS
  if (boot) {
    try {
      delete win.__papayaEarlyWS
    } catch {
      win.__papayaEarlyWS = null
    }
    return wrapHandle(boot)
  }
  if (!WebSocketImpl) return null
  let ws
  try {
    ws = new WebSocketImpl(url)
  } catch {
    return null
  }
  const h = { ws, buffered: [], sentShell: false, sentThread: '', closed: false, taken: false }

  ws.onopen = () => {
    if (h.taken || h.closed) return
    try {
      ws.send(JSON.stringify({ type: 'shell.subscribe' }))
      h.sentShell = true
      if (selectedThreadId) {
        ws.send(JSON.stringify({ type: 'thread.subscribe', threadId: selectedThreadId }))
        h.sentThread = selectedThreadId
      }
    } catch {
      // createSocket handles normal open/reconnect if send fails
    }
  }
  ws.onmessage = (event) => {
    if (!h.taken && !h.closed) h.buffered.push(event.data)
  }
  ws.onclose = () => {
    h.closed = true
  }
  ws.onerror = () => {}

  return wrapHandle(h)
}

function wrapHandle(h) {
  return {
    /** Transfers ownership of the socket and buffered frames to createSocket. */
    take() {
      if (h.taken) return null
      h.taken = true
      h.ws.onopen = h.ws.onmessage = h.ws.onclose = h.ws.onerror = null
      if (h.closed || h.ws.readyState >= 2) {
        try {
          h.ws.close()
        } catch {
          // already closed
        }
        return null
      }
      return { ws: h.ws, buffered: h.buffered, sentShell: h.sentShell, sentThread: h.sentThread }
    },
    /** Closes the speculative socket if chat turns out to be off. */
    close() {
      if (h.taken) return
      h.taken = true
      h.closed = true
      h.ws.onopen = h.ws.onmessage = h.ws.onclose = h.ws.onerror = null
      try {
        h.ws.close()
      } catch {
        // already closed
      }
    },
  }
}
