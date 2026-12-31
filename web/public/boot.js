// Before the first paint: whether this page runs with chat on, as the last
// load found it (main.js keeps papaya.chat.mode right once /api/capabilities
// answers). With chat on, the old page's chrome is hidden from the first
// frame (style.css), so a launch never flashes the terminal page first.
//
// On a normal load (!location.search), start /api/capabilities in <head> so it
// overlaps index.js download/parse. When chat was already confirmed on for
// this origin, also preload the chat module/CSS chunks (stamped onto this
// script tag at build time) and pre-open /ws/chat for the handshake + hello
// only (no shell.subscribe or thread.subscribe is sent until the initialized
// client confirms chat-on and processes hello).
//
// All state is private inside this IIFE; window holds only the opaque
// __papayaEarlyWS { take, close } handle (with lifetime + byte caps and buffer
// wipe on take/close) and __papayaEarlyCaps, both deleted on adoption or close.
(function () {
  'use strict'
  // This classic script also runs on an old index whose hashed entry has
  // disappeared. Recover before the app exists, once per navigation, even
  // without storage. Keep the original deep link until startup succeeds.
  var original = new URL(location.href)
  var retried = original.searchParams.has('_papayaRetry')
  if (retried) {
    original.searchParams.delete('_papayaRetry')
    history.replaceState(history.state, '', original.href)
  }
  var finished = false
  var timerID = setTimeout(function () {
    // Older releases have no startup panel and no ready signal.
    if (document.getElementById('papaya-launch')) fail()
    else finish()
  }, 10000)
  function finish() {
    finished = true
    delete document.documentElement.dataset.launching
    clearTimeout(timerID)
    window.removeEventListener('error', assetError, true)
    document.getElementById('papaya-launch')?.remove()
    delete window.__papayaLaunch
  }
  function fail() {
    if (finished) return
    clearTimeout(timerID)
    if (!retried) {
      retried = true
      var fresh = new URL(original.href)
      fresh.searchParams.set('_papayaRetry', String(Date.now()))
      location.replace(fresh.href)
      return
    }
    var status = document.getElementById('launch-status')
    if (status) status.textContent = "Papaya couldn't finish opening. Check your connection and try again."
    var retry = document.getElementById('launch-retry')
    if (retry) {
      retry.href = original.href
      retry.dataset.failed = 'true'
    }
  }
  function assetError(event) {
    var node = event.target
    if (node?.tagName === 'SCRIPT' && node.type === 'module' && node.src) fail()
    if (node?.tagName === 'LINK' && node.rel === 'stylesheet' && /\/assets\/index-[^/]+\.css$/.test(node.href)) fail()
  }
  window.__papayaLaunch = { finish: finish, fail: fail }
  window.addEventListener('error', assetError, true)
  document.documentElement.dataset.launching = 'true'
  var EARLY_TIMEOUT_MS = 10000
  var EARLY_MAX_BYTES = 262144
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
          var phone = typeof matchMedia === 'function' && matchMedia('(max-width: 767px)').matches
          var assets = function (kind) {
            return [cur.getAttribute('data-chat-' + kind), phone && cur.getAttribute('data-phone-' + kind)].filter(Boolean).join(',')
          }
          var jsList = assets('js')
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
          var cssList = assets('css')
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
          var url = (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/ws/chat'
          var ws = new WebSocket(url)
          var buffered = []
          var bufferedBytes = 0
          var closed = false
          var taken = false
          var timer = null
          var clearGlobal = function () {
            try {
              if (window.__papayaEarlyWS === handle) delete window.__papayaEarlyWS
            } catch (e) {
              window.__papayaEarlyWS = null
            }
          }
          var closeEarly = function () {
            if (taken) return
            taken = true
            closed = true
            if (timer !== null) {
              clearTimeout(timer)
              timer = null
            }
            buffered.length = 0
            bufferedBytes = 0
            clearGlobal()
            ws.onopen = ws.onmessage = ws.onclose = ws.onerror = null
            try {
              ws.close()
            } catch (e) {}
          }
          var takeEarly = function () {
            if (taken) return null
            taken = true
            if (timer !== null) {
              clearTimeout(timer)
              timer = null
            }
            clearGlobal()
            ws.onopen = ws.onmessage = ws.onclose = ws.onerror = null
            if (closed || ws.readyState >= 2) {
              buffered.length = 0
              bufferedBytes = 0
              try {
                ws.close()
              } catch (e) {}
              return null
            }
            var out = buffered.slice()
            buffered.length = 0
            bufferedBytes = 0
            return { ws: ws, buffered: out }
          }
          var handle = { take: takeEarly, close: closeEarly }
          timer = setTimeout(closeEarly, EARLY_TIMEOUT_MS)
          ws.onmessage = function (ev) {
            if (taken || closed) return
            if (typeof ev.data !== 'string') {
              closeEarly()
              return
            }
            var t
            try {
              var parsed = JSON.parse(ev.data)
              t = parsed && typeof parsed.type === 'string' ? parsed.type : ''
            } catch (e) {
              return
            }
            // Buffer only connection-level metadata before chat initialization; drop unsolicited notices/captions/snapshots.
            if (t !== 'hello' && t !== 'providers' && t !== 'usage') return
            bufferedBytes += ev.data.length
            if (bufferedBytes > EARLY_MAX_BYTES) {
              closeEarly()
              return
            }
            buffered.push(ev.data)
          }
          ws.onclose = function () {
            closed = true
            buffered.length = 0
            bufferedBytes = 0
            if (timer !== null) {
              clearTimeout(timer)
              timer = null
            }
            clearGlobal()
          }
          ws.onerror = function () {}
          window.__papayaEarlyWS = handle
        }
      }
    }
  } catch (e) {
    // No storage (private mode): the first frame is the plain page, as before.
  }
})()
