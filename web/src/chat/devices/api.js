// The device routes of the hub (docs/chat/progress/henry-b7.md, chat_caller.go):
// GET /api/chat/devices, PUT and DELETE /api/chat/devices/{nodeId},
// POST /api/chat/session. Every 4xx body is {error, code}; the page says what
// happened from the code, and keeps the hub's own words as the detail.

/** An enrolment code: 32 random bytes as unpadded base64url, exactly 43 characters. */
export const ENROL_CODE = /^[A-Za-z0-9_-]{43}$/

/** A pasted code without spaces or line breaks (the hub trims only the ends). */
export const cleanCode = (s) => String(s ?? '').replace(/\s+/g, '')

/** What is wrong with a code before it is sent, or '' when its shape is right. */
export function codeProblem(code) {
  const c = cleanCode(code)
  if (!c) return 'Paste the code from the Papaya host.'
  if (/[^A-Za-z0-9_-]/.test(c)) return 'That is not a Papaya code: it has characters a code never has.'
  if (c.length !== 43) return `A Papaya code is 43 characters; this one is ${c.length}.`
  return ''
}

const WORDS = {
  bad_code: 'That code is not valid: wrong, already used, or expired. Run papaya chat-enrol-code on the Papaya host for a new one.',
  needs_session: 'This needs an enrolled device with an active session (Confirm it is you there first), or an enrolment code.',
  worker: 'This device runs agents (it is a machine in Papaya), so it can never approve.',
  not_self: 'A code enrols only the device you are using now.',
  paused: 'Approvals are paused until an admin verifies a machine.',
  not_enrolled: 'This device is not enrolled.',
  forbidden: 'Only an admin can do this.',
  too_many_sessions: 'End a session on another device first: Papaya allows only so many at once.',
}

/** The page's words for a refusal code, or the hub's own words for anything else. */
export function refusalWords(code, fallback = '') {
  return WORDS[code] ?? (fallback || 'Papaya refused it.')
}

/** A default label for this device, from the browser ("Firefox on Mac"). */
export function defaultLabel(ua = globalThis.navigator?.userAgent ?? '') {
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser'
  const os = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? 'Android' : /Mac OS X|Macintosh/.test(ua) ? 'Mac' : /Windows/.test(ua) ? 'Windows' : /Linux/.test(ua) ? 'Linux' : 'this computer'
  return `${browser} on ${os}`
}

/**
 * Approvals need the session cookie, which is Secure: a browser keeps it only
 * in a secure context (HTTPS, or the machine's own localhost).
 */
export const needsHttps = (win = globalThis) => win?.isSecureContext !== true

/** The words for a page that cannot keep the session cookie, with the next step. */
export const HTTPS_WORDS =
  'Approvals need Papaya over HTTPS: this page cannot keep the session that approving needs. Open Papaya at its https:// address (turn on HTTPS certificates for the tailnet in Tailscale, if it has none), then enrol or confirm there.'

/** A refused or failed call: status, code (when the hub gave one), words. */
export class DeviceError extends Error {
  constructor(status, code, message) {
    super(message)
    this.name = 'DeviceError'
    this.status = status
    this.code = code
    // A server error or too many requests may pass; a 4xx is the hub's answer.
    // The session cap (429, too_many_sessions) does not pass by waiting.
    this.temporary = code !== 'too_many_sessions' && (status === 0 || status >= 500 || status === 408 || status === 429)
  }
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
    const words = res.status >= 500 ? data?.error || `Papaya could not do it now (${res.status}).` : refusalWords(code, data?.error)
    throw new DeviceError(res.status, code, words)
  }
  return data
}

/** @param {typeof fetch} [fetchImpl] */
export function createDevicesApi(fetchImpl = (...a) => globalThis.fetch(...a)) {
  const path = (nodeId) => `/api/chat/devices/${encodeURIComponent(nodeId)}`
  return {
    /** {devices: [{nodeId, label, role, enrolledBy, enrolledAt}], self: {nodeId, enrolled, worker}} */
    list: () => call(fetchImpl, 'GET', '/api/chat/devices'),
    /** Enrols this device with a code from the Papaya host. */
    enrol: (nodeId, label, code) => call(fetchImpl, 'PUT', path(nodeId), { label, proof: cleanCode(code) }),
    /** Renames an enrolled device (needs an approving session). */
    relabel: (nodeId, label) => call(fetchImpl, 'PUT', path(nodeId), { label }),
    remove: (nodeId) => call(fetchImpl, 'DELETE', path(nodeId)),
    /** Confirm it is you: a person session for this device. */
    mintSession: () => call(fetchImpl, 'POST', '/api/chat/session'),
    /** {devices: [{nodeId, name, on, here}]}: computers that run agents, with Conductor calls on or off. */
    voiceDevices: () => call(fetchImpl, 'GET', '/api/chat/voice/devices'),
    /** Turns Conductor calls on or off on one such computer (needs an approving session). */
    setVoiceDevice: (nodeId, on) => call(fetchImpl, 'PUT', `/api/chat/voice/devices/${encodeURIComponent(nodeId)}`, { on }),
  }
}
