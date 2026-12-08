// Before the first paint: whether this page runs with chat on, as the last
// load found it (main.js keeps papaya.chat.mode right once /api/capabilities
// answers). With chat on, the old page's chrome is hidden from the first
// frame (style.css), so a launch never flashes the terminal page first.
//
// On a normal load, start /api/capabilities immediately in <head> so it
// overlaps index.js download/parse. When chat was already confirmed on for
// this origin, also preload the chat module/CSS chunks (stamped onto this
// script tag at build time) and pre-open /ws/chat with pipelined
// shell.subscribe + the remembered thread's thread.subscribe.
// earlySocket.js adopts the socket handle and deletes it from window;
// initChat closes it immediately if /api/capabilities says chat is off.
try {
  if (!location.search && typeof fetch === 'function') {
    var capsPromise = fetch('/api/capabilities', {
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
    }).then(function (r) {
      if (!r.ok) throw new Error('HTTP ' + r.status)
      return r.json()
    })
    // Silence unhandled-rejection noise if the request fails before main.js adopts it.
    capsPromise.catch(function () {})
    window.__papayaEarlyCaps = capsPromise
  }
  if (localStorage.getItem('papaya.chat.mode') === 'on') {
    document.documentElement.dataset.chat = 'on'
    if (!location.search) {
      var cur = document.currentScript
      var head = document.head
      if (cur && head) {
        var jsList = cur.getAttribute('data-chat-js')
        if (jsList) {
          var jsUrls = jsList.split(',')
          for (var i = 0; i < jsUrls.length; i++) {
            if (!jsUrls[i]) continue
            var jl = document.createElement('link')
            jl.rel = 'modulepreload'
            jl.crossOrigin = ''
            jl.href = jsUrls[i]
            head.appendChild(jl)
          }
        }
        var cssList = cur.getAttribute('data-chat-css')
        if (cssList) {
          var cssUrls = cssList.split(',')
          for (var j = 0; j < cssUrls.length; j++) {
            if (!cssUrls[j]) continue
            var cl = document.createElement('link')
            cl.rel = 'preload'
            cl.as = 'style'
            cl.crossOrigin = ''
            cl.href = cssUrls[j]
            head.appendChild(cl)
          }
        }
      }
      if (typeof WebSocket === 'function' && location.host) {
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
  }
} catch (e) {
  // No storage (private mode): the first frame is the plain page, as before.
}
