// A one-line banner above the chat list when phone notifications are off, or
// one the Conductor sent reached no device. Logic: notifyBanner.js.

import { useEffect, useRef, useState } from 'preact/hooks'
import { createPushApi } from './push.js'
import { bannerFor, dismissal, readDismissed, saveDismissed } from './notifyBanner.js'

// One api for every banner: a new one per render would restart the effect
// below on every render, and it would fetch without end (Sol,
// conductor-plus-fce0d00 3).
const defaultApi = createPushApi()
const defaultNow = () => Date.now()

export function NotifyBanner({ api = defaultApi, now = defaultNow }) {
  const [status, setStatus] = useState(null)
  const [dismissed, setDismissed] = useState({})
  // Only the newest answer counts: one that comes back after a later ask
  // (another login, say) is dropped (Sol, conductor-plus-882fdcf 3).
  const asked = useRef(0)
  useEffect(() => {
    let live = true
    const load = () => {
      const n = ++asked.current
      return api.status().then(
        (s) => {
          if (!live || n !== asked.current) return
          // Shown only for the person the hub says is signed in, and what
          // was dismissed is theirs: another login's state never carries
          // over (Sol, conductor-plus-0594a82).
          if (!s || typeof s.login !== 'string' || !s.login) {
            setStatus(null)
            return
          }
          setStatus(s)
          setDismissed(readDismissed(s.login))
        },
        () => {
          // No push on this hub, offline, or not allowed any more: show
          // nothing, not the last answer (Sol, conductor-plus-7884b82 4).
          if (live && n === asked.current) setStatus(null)
        },
      )
    }
    load()
    // The Conductor's activity (a ping among it) and coming back to the page.
    // themes.js raises it on window (not document).
    window.addEventListener('papaya:conductor-activity', load)
    document.addEventListener('visibilitychange', load)
    return () => {
      live = false
      window.removeEventListener('papaya:conductor-activity', load)
      document.removeEventListener('visibilitychange', load)
    }
  }, [api])
  const b = bannerFor(status, now(), dismissed)
  if (!b) return null
  const dismiss = () => {
    const d = dismissal(b, now(), dismissed)
    saveDismissed(status?.login, d)
    setDismissed(d)
  }
  return (
    <div class="notify-banner" role="status" data-kind={b.kind}>
      <span class="notify-banner-text">{b.text}</span>
      <button type="button" class="lg-pill-btn lg-pill-primary" onClick={() => document.dispatchEvent(new CustomEvent('papaya:open-devices'))}>
        Turn on
      </button>
      <button type="button" class="lg-pill-btn" onClick={dismiss}>
        Dismiss
      </button>
    </div>
  )
}
