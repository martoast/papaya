// Live, ephemeral message in the source chat and its project lead.
// Only the person's own gestures on the picture are forwarded.
import { h } from 'preact'
import { useEffect, useRef, useState } from 'preact/hooks'
import './humancheck.css'
import { fraction, left, sourceFor } from './humancheck.js'

const LIST_MS = 4000
const SHOT_MS = 350
const MOVE_MS = 32

async function getJSON(url) {
  const r = await fetch(url, { credentials: 'same-origin', headers: { Accept: 'application/json' } })
  if (!r.ok) throw new Error(String(r.status))
  return r.json()
}

function Check({ check, sender }) {
  const [src, setSrc] = useState('')
  const [now, setNow] = useState(Date.now())
  const [err, setErr] = useState('')
  const img = useRef(null)
  const down = useRef(false)
  const lastMove = useRef(0)
  const pending = useRef(Promise.resolve())
  const card = useRef(null)
  const stream = useRef(null)
  const [visible, setVisible] = useState(false)
  useEffect(() => {
    let inView = true
    const update = () => setVisible(inView && document.visibilityState === 'visible')
    const observer = new IntersectionObserver(([entry]) => {
      inView = entry.isIntersecting
      update()
    })
    observer.observe(card.current)
    document.addEventListener('visibilitychange', update)
    const tick = setInterval(() => setNow(Date.now()), 1000)
    return () => {
      clearInterval(tick)
      observer.disconnect()
      document.removeEventListener('visibilitychange', update)
    }
  }, [])
  const expired = now >= check.until
  useEffect(() => {
    if (!visible || !check.live || expired) return
    let alive = true
    let url = ''
    let fallback = false
    let timer
    const base = `/api/chat/humancheck/${encodeURIComponent(check.id)}`
    const paint = (blob) => {
      if (!alive) return
      const previous = url
      url = URL.createObjectURL(blob)
      setSrc(url)
      setErr('')
      if (previous) URL.revokeObjectURL(previous)
    }
    const next = async () => {
      if (!alive) return
      try {
        const r = await fetch(`${base}/screen?t=${Date.now()}`, { credentials: 'same-origin' })
        if (r.status === 404) { if (alive) setSrc(''); return }
        if (!r.ok) throw new Error()
        paint(await r.blob())
      } catch {
        if (alive) setErr(`Can’t show the picture here. Open the tab on ${check.host} to continue.`)
      }
      if (alive) timer = setTimeout(next, SHOT_MS)
    }
    const dest = new URL(base + '/stream', location.href)
    dest.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
    const ws = new WebSocket(dest)
    const usePictures = () => {
      if (!alive || fallback) return
      fallback = true
      clearTimeout(timer)
      stream.current = null
      down.current = false
      setSrc('')
      ws.close()
      next()
    }
    ws.onmessage = ({ data }) => {
      if (!alive || fallback || !(data instanceof Blob)) return
      clearTimeout(timer)
      stream.current = ws
      paint(data)
    }
    ws.onclose = usePictures
    // Some background tabs and older browsers cannot start a screencast.
    timer = setTimeout(usePictures, 2200)
    return () => {
      alive = false
      clearTimeout(timer)
      stream.current = null
      down.current = false
      ws.close()
      if (url) URL.revokeObjectURL(url)
    }
  }, [check.id, check.live, visible, expired])
  const send = (phase, e) => {
    const rect = img.current?.getBoundingClientRect()
    if (!rect || !rect.width) return
    const { x, y } = fraction(e, rect)
    const ws = stream.current
    if (ws) {
      if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ phase, x, y }))
      return
    }
    // A quick tap can otherwise release before the remote press arrives.
    pending.current = pending.current.then(() => fetch(`/api/chat/humancheck/${encodeURIComponent(check.id)}/pointer`, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ phase, x, y }),
    }))
      .then((r) => {
        if (!r.ok) return r.json().then((b) => setErr(b?.error || 'That did not reach the tab.'), () => setErr('That did not reach the tab.'))
      })
      .catch(() => setErr('That did not reach the tab.'))
  }
  if (now >= check.until) return null
  return (
    <li ref={card} class="hc-card" aria-label="Verification request">
      <div class="hc-head">
        <strong class="hc-sender">{sender}</strong>
        <span class="hc-host">{check.host}</span>
        <span class="hc-time" aria-label="Time left">{left(check.until, now)}</span>
      </div>
      <p class="hc-title">{check.site || 'This site'} needs a human check.</p>
      {!check.live ? (
        <p class="hc-wait">{check.message || `It is waiting on ${check.host}: it cannot be shown here.`}</p>
      ) : src ? (
        <img
          ref={img}
          class="hc-shot"
          src={src}
          alt={`The page on ${check.host}: tap it as you would the page itself`}
          draggable={false}
          onPointerDown={(e) => {
            if (!e.isTrusted || !e.isPrimary || e.button !== 0) return
            e.preventDefault()
            e.currentTarget.setPointerCapture?.(e.pointerId)
            down.current = true
            send('down', e)
          }}
          onPointerMove={(e) => {
            if (!e.isTrusted || !e.isPrimary || !down.current || Date.now() - lastMove.current < MOVE_MS) return
            lastMove.current = Date.now()
            send('move', e)
          }}
          onPointerUp={(e) => {
            if (!e.isTrusted || !e.isPrimary || !down.current) return
            down.current = false
            send('up', e)
          }}
          onPointerCancel={(e) => {
            if (!e.isTrusted || !e.isPrimary || !down.current) return
            down.current = false
            send('up', e)
          }}
          onContextMenu={(e) => e.preventDefault()}
        />
      ) : (
        err ? null : <p class="hc-wait">Loading the picture…</p>
      )}
      {err ? (
        <p class="hc-err" role="alert">
          {err}
        </p>
      ) : null}
    </li>
  )
}

export function HumanChecks({ store, threadId }) {
  const [checks, setChecks] = useState([])
  useEffect(() => {
    let alive = true
    let timer = 0
    const poll = async () => {
      if (!alive) return
      if (document.visibilityState === 'visible') {
        try {
          const l = await getJSON('/api/chat/humancheck')
          if (alive) setChecks(Array.isArray(l) ? l : [])
        } catch {
          // keep what was shown; the next poll tries again
        }
      }
      timer = setTimeout(poll, LIST_MS)
    }
    poll()
    return () => {
      alive = false
      clearTimeout(timer)
    }
  }, [])
  if (!checks.length) return null
  const threads = store.selectShell().threads
  return checks.map((check) => {
    const from = sourceFor(check, threadId, threads)
    if (!from) return null
    return <Check key={check.id} check={check} sender={from.name || from.title || 'Agent'} />
  })
}
