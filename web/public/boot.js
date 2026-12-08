// Before the first paint: whether this page runs with chat on, as the last
// load found it (main.js keeps papaya.chat.mode right once /api/capabilities
// answers). With chat on, the old page's chrome is hidden from the first
// frame (style.css), so a launch never flashes the terminal page first.
//
// When chat was already confirmed on for this origin on a normal page load,
// pre-open /ws/chat and pipeline shell.subscribe + the remembered thread's
// thread.subscribe while index.js and live.js are still downloading.
// earlySocket.js adopts this handle and deletes it from window; initChat closes
// it immediately if /api/capabilities says chat is off.
try {
  if (localStorage.getItem('papaya.chat.mode') === 'on') {
    document.documentElement.dataset.chat = 'on'
    if (typeof WebSocket === 'function' && location.host && !location.search) {
      var selected = localStorage.getItem('papaya.chat.selected.v1') || ''
      var url = (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/ws/chat'
      var ws = new WebSocket(url)
      var h = { ws: ws, buffered: [], sentShell: false, sentThread: '', closed: false, taken: false }
      ws.onopen = function () {
        if (h.taken || h.closed) return
        try {
          ws.send(JSON.stringify({ type: 'shell.subscribe' }))
          h.sentShell = true
          if (selected) {
            ws.send(JSON.stringify({ type: 'thread.subscribe', threadId: selected }))
            h.sentThread = selected
          }
        } catch (e) {}
      }
      ws.onmessage = function (ev) {
        if (!h.taken && !h.closed) h.buffered.push(ev.data)
      }
      ws.onclose = function () {
        h.closed = true
      }
      ws.onerror = function () {}
      window.__papayaEarlyWS = h
    }
  }
} catch (e) {
  // No storage (private mode): the first frame is the plain page, as before.
}
