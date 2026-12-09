// Phone notifications (Web Push) for this browser: whether it can take them,
// and turning them on and off. The hub's routes (internal/httpapi/chat_push.go):
// GET /api/chat/push?endpoint=… → {publicKey, subscribed, count},
// PUT /api/chat/push {endpoint, keys: {p256dh, auth}, label, tz} (tz: this
// browser's IANA zone, for the morning brief),
// DELETE /api/chat/push {endpoint}, POST /api/chat/push/test → {sent}.
//
// Everything that touches the browser takes `win`, so the node tests can hand
// in a fake one.

import { DeviceError, defaultLabel, refusalWords } from './api.js'

/** iPhone and iPad, including an iPad that says it is a Mac (it has touch). */
export function isIOS(win = globalThis) {
  const nav = win?.navigator ?? {}
  const ua = nav.userAgent ?? ''
  return /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && (nav.maxTouchPoints ?? 0) > 1)
}

/** Opened from the Home Screen (or installed as an app on a computer). */
export function isStandalone(win = globalThis) {
  return win?.navigator?.standalone === true || win?.matchMedia?.('(display-mode: standalone)')?.matches === true
}

/**
 * Whether this browser can take notifications, and if not, why:
 * 'ok' | 'insecure' (not HTTPS) | 'home-screen' (an iPhone outside the Home
 * Screen app: Safari offers push only there, iOS 16.4 and later) |
 * 'unsupported' | 'denied' (the person blocked them for Papaya).
 */
export function pushSupport(win = globalThis) {
  if (win?.isSecureContext !== true) return 'insecure'
  const has = !!win?.navigator?.serviceWorker && 'PushManager' in (win ?? {}) && 'Notification' in (win ?? {})
  if (!has) return isIOS(win) && !isStandalone(win) ? 'home-screen' : 'unsupported'
  if (win.Notification.permission === 'denied') return 'denied'
  return 'ok'
}

/** The words for a browser that cannot take notifications. */
export const SUPPORT_WORDS = {
  insecure: 'Notifications need Papaya over HTTPS. Open Papaya at its https:// address.',
  'home-screen': 'On iPhone, notifications work only in the Home Screen app: tap Share, then Add to Home Screen, open Papaya from there and turn them on (iOS 16.4 or later).',
  unsupported: 'This browser cannot show notifications from Papaya.',
  denied: 'Notifications are blocked for Papaya in this browser. Allow them in its settings (on iPhone: Settings > Notifications > Papaya), then come back.',
}

/** A base64url VAPID key as the bytes applicationServerKey wants. */
export function keyBytes(b64) {
  const s = String(b64 ?? '').replace(/-/g, '+').replace(/_/g, '/')
  const bin = atob(s + '='.repeat((4 - (s.length % 4)) % 4))
  const out = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i)
  return out
}

/** Whether a subscription was made with this key (a hub with a new key needs a new one). */
export function sameKey(sub, publicKey) {
  const k = sub?.options?.applicationServerKey
  if (!k) return true // the browser does not say: assume it is
  const a = new Uint8Array(k)
  const b = keyBytes(publicKey)
  return a.length === b.length && a.every((x, i) => x === b[i])
}

async function call(fetchImpl, method, url, body) {
  let res
  try {
    res = await fetchImpl(url, {
      method,
      credentials: 'same-origin',
      headers: body ? { 'Content-Type': 'application/json', Accept: 'application/json' } : { Accept: 'application/json' },
      ...(body ? { body: JSON.stringify(body) } : {}),
    })
  } catch {
    throw new DeviceError(0, '', 'Papaya could not be reached.')
  }
  let data = null
  if (res.status !== 204) {
    try {
      data = await res.json()
    } catch {
      data = null
    }
  }
  if (!res.ok) {
    const code = typeof data?.code === 'string' ? data.code : ''
    throw new DeviceError(res.status, code, res.status >= 500 ? data?.error || `Papaya could not do it now (${res.status}).` : refusalWords(code, data?.error))
  }
  return data
}

/** This browser's IANA time zone ("Europe/Madrid"), or '' when it does not say. */
export function browserZone(intl = globalThis.Intl) {
  try {
    const tz = intl?.DateTimeFormat?.().resolvedOptions?.().timeZone
    return typeof tz === 'string' ? tz : ''
  } catch {
    return ''
  }
}

/** @param {typeof fetch} [fetchImpl] */
export function createPushApi(fetchImpl = (...a) => globalThis.fetch(...a)) {
  return {
    status: (endpoint = '') => call(fetchImpl, 'GET', endpoint ? `/api/chat/push?endpoint=${encodeURIComponent(endpoint)}` : '/api/chat/push'),
    save: (sub, label, tz = browserZone()) => {
      const j = typeof sub?.toJSON === 'function' ? sub.toJSON() : sub
      return call(fetchImpl, 'PUT', '/api/chat/push', { endpoint: j.endpoint, keys: { p256dh: j.keys?.p256dh, auth: j.keys?.auth }, label, tz })
    },
    remove: (endpoint) => call(fetchImpl, 'DELETE', '/api/chat/push', { endpoint }),
    test: () => call(fetchImpl, 'POST', '/api/chat/push/test'),
  }
}

/** The worker's registration, or null when it has not registered (soon enough). */
async function registration(win, waitMs = 4000) {
  const sw = win.navigator.serviceWorker
  const ready = sw.ready
  let timer
  const late = new Promise((r) => {
    timer = setTimeout(() => r(null), waitMs)
  })
  try {
    return await Promise.race([ready, late])
  } finally {
    clearTimeout(timer)
  }
}

/**
 * Where this browser stands: {state: 'on'|'off'|'none', publicKey}, or
 * {state: support reason} when it cannot take them. 'none': the hub has no
 * push (404 push_off).
 */
export async function readPush({ win = globalThis, api = createPushApi() } = {}) {
  const support = pushSupport(win)
  if (support !== 'ok' && support !== 'denied') return { state: support }
  let reg = null
  let sub = null
  if (support === 'ok') {
    reg = await registration(win)
    sub = reg ? await reg.pushManager.getSubscription() : null
  }
  let data
  try {
    data = await api.status(sub?.endpoint ?? '')
  } catch (err) {
    if (err?.status === 404) return { state: 'none' }
    throw err
  }
  if (support === 'denied') return { state: 'denied', publicKey: data?.publicKey ?? '' }
  const on = Boolean(sub && data?.subscribed)
  // A browser subscribed before the hub kept time zones, or one that moved
  // to another zone, tells the hub its zone again (the morning brief's hour).
  if (on && typeof sub.toJSON === 'function') api.save(sub, defaultLabel(win.navigator?.userAgent ?? '')).catch(() => {})
  return { state: on ? 'on' : 'off', publicKey: data?.publicKey ?? '' }
}

/**
 * Turns notifications on in this browser: asks permission (call it straight
 * from the tap: Safari asks only in answer to one), subscribes with the hub's
 * key and tells the hub. Resolves 'on', or a support reason ('denied').
 */
export async function turnOn({ win = globalThis, api = createPushApi(), publicKey }) {
  const perm = await win.Notification.requestPermission()
  if (perm !== 'granted') return 'denied'
  const reg = await registration(win, 10000)
  if (!reg) throw new Error('Papaya’s service worker is not running here. Reload the page and try again.')
  let sub = await reg.pushManager.getSubscription()
  if (sub && !sameKey(sub, publicKey)) {
    await sub.unsubscribe().catch(() => {})
    sub = null
  }
  if (!sub) sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(publicKey) })
  await api.save(sub, defaultLabel(win.navigator?.userAgent ?? ''))
  return 'on'
}

/** Turns them off in this browser: the hub forgets it, then the browser does. */
export async function turnOff({ win = globalThis, api = createPushApi() } = {}) {
  const reg = await registration(win)
  const sub = reg ? await reg.pushManager.getSubscription() : null
  if (!sub) return 'off'
  await api.remove(sub.endpoint)
  await sub.unsubscribe().catch(() => {})
  return 'off'
}
