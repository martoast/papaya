// The banner that makes a silent phone-notification failure obvious (Alex,
// 2026-12-10): the Conductor pinged and nothing arrived, or no device has
// notifications on at all. Pure; NotifyBanner.jsx shows it.

const DAY = 24 * 3600 * 1000
export const REMIND_EVERY = 7 * DAY
const KEY = 'papaya:notify-banner'

/**
 * What to show for a push status ({count, lastFailure}) at now, given what
 * was dismissed ({failureAt, remindAt}); null for nothing.
 */
export function bannerFor(status, now, dismissed = {}) {
  if (!status || typeof status.count !== 'number') return null
  const f = status.lastFailure
  if (f && Number.isFinite(f.at) && now - f.at < DAY && dismissed.failureAt !== f.at) {
    return { kind: 'failure', at: f.at, text: `A notification didn't reach you at ${clock(f.at)}: ${f.reason || 'it was not delivered'}.` }
  }
  if (status.count === 0 && !(Number.isFinite(dismissed.remindAt) && now - dismissed.remindAt < REMIND_EVERY)) {
    return { kind: 'reminder', text: "Phone notifications are off, so the Conductor can't reach you when you're away." }
  }
  return null
}

/** What dismissing banner b records. */
export function dismissal(b, now, prev = {}) {
  return b.kind === 'failure' ? { ...prev, failureAt: b.at } : { ...prev, remindAt: now }
}

/** The storage key of login's dismissals: per person (Sol, conductor-plus-fce0d00 3). */
export function dismissKey(login) {
  return `${KEY}:${login || ''}`
}

export function readDismissed(login, storage = globalThis.localStorage) {
  try {
    return JSON.parse(storage?.getItem(dismissKey(login)) || '{}') || {}
  } catch {
    return {}
  }
}

export function saveDismissed(login, d, storage = globalThis.localStorage) {
  try {
    storage?.setItem(dismissKey(login), JSON.stringify(d))
  } catch {
    // private mode: it shows again next time, which is fine
  }
}

function clock(ms) {
  const d = new Date(ms)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}
