// A human check Colibrí waits on (a "confirm you're human" checkbox, a press
// and hold; Alex, 2026-12-14): a card over every screen with a live picture
// of that browser tab. The person's own pointer on the picture (a tap, a
// press and hold, a drag) is passed to the tab as theirs, from wherever they
// are. Papaya never presses anything by itself.

import { h, render } from 'preact'
import { useEffect, useRef, useState } from 'preact/hooks'
import './humancheck.css'
import { fraction, left } from './humancheck.js'

const LIST_MS = 4000
const SHOT_MS = 900
const MOVE_MS = 150

async function getJSON(url) {
  const r = await fetch(url, { credentials: 'same-origin', headers: { Accept: 'application/json' } })
  if (!r.ok) throw new Error(String(r.status))
  return r.json()
}

function Check({ check }) {
  const [src, setSrc] = useState('')
  const [now, setNow] = useState(Date.now())
  const [err, setErr] = useState('')
  const img = useRef(null)
  const down = useRef(false)
  const lastMove = useRef(0)
  const pending = useRef(Promise.resolve())
  // A fresh picture about once a second, the next asked only when the last came.
  useEffect(() => {
    let alive = true
    let url = ''
    const next = async () => {
      if (!alive) return
      try {
        const r = await fetch(`/api/chat/humancheck/${encodeURIComponent(check.id)}/screen?t=${Date.now()}`, { credentials: 'same-origin' })
        if (r.ok) {
          const b = await r.blob()
          if (!alive) return
          if (url) URL.revokeObjectURL(url)
          url = URL.createObjectURL(b)
          setSrc(url)
          setErr('')
        } else setErr(`Can’t show the picture here. Open the tab on ${check.host} to continue.`)
      } catch {
        setErr(`Can’t show the picture here. Open the tab on ${check.host} to continue.`)
      }
      setTimeout(next, SHOT_MS)
    }
    if (check.live) next()
    const tick = setInterval(() => setNow(Date.now()), 1000)
    return () => {
      alive = false
      clearInterval(tick)
      if (url) URL.revokeObjectURL(url)
    }
  }, [check.id, check.live])
  const send = (phase, e) => {
    const rect = img.current?.getBoundingClientRect()
    if (!rect || !rect.width) return
    const { x, y } = fraction(e, rect)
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
  return (
    <section class="hc-card" role="dialog" aria-label={`${check.site || 'A site'} wants you to confirm you're human`}>
      <header class="hc-head">
        <span class="hc-title">{check.site || 'A site'} wants you to confirm you're human</span>
        <span class="hc-time" aria-label="Time left">
          {left(check.until, now)}
        </span>
      </header>
      {check.live && src && !err && <p class="hc-how">
        Tap the check in the picture, or press and hold it if it asks you to. Your touch goes to the browser on {check.host}.
      </p>}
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
    </section>
  )
}

function HumanChecks() {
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
  return (
    <div class="hc-layer">
      {checks.map((c) => (
        <Check key={c.id} check={c} />
      ))}
    </div>
  )
}

/** Mounts the human-check card over the page. */
export function mountHumanChecks(doc = document) {
  const host = doc.createElement('div')
  host.className = 'hc-host'
  doc.body.appendChild(host)
  render(h(HumanChecks, {}), host)
  return host
}
