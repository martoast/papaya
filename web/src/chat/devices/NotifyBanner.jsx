// A one-line banner above the chat list when phone notifications are off, or
// one the Conductor sent reached no device. Logic: notifyBanner.js.

import { useEffect, useState } from 'preact/hooks'
import { createPushApi } from './push.js'
import { bannerFor, dismissal, readDismissed, saveDismissed } from './notifyBanner.js'

export function NotifyBanner({ api = createPushApi(), now = () => Date.now() }) {
  const [status, setStatus] = useState(null)
  const [dismissed, setDismissed] = useState(readDismissed)
  useEffect(() => {
    let live = true
    const load = () =>
      api.status().then(
        (s) => live && setStatus(s),
        () => {}, // no push on this hub, or offline: show nothing
      )
    load()
    // The Conductor's activity (a ping among it) and coming back to the page.
    document.addEventListener('papaya:conductor-activity', load)
    document.addEventListener('visibilitychange', load)
    return () => {
      live = false
      document.removeEventListener('papaya:conductor-activity', load)
      document.removeEventListener('visibilitychange', load)
    }
  }, [api])
  const b = bannerFor(status, now(), dismissed)
  if (!b) return null
  const dismiss = () => {
    const d = dismissal(b, now(), dismissed)
    saveDismissed(d)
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
