// Pure API & formatting helpers for native session scan & import
// (GET /api/chat/sessions/scan, POST /api/chat/sessions/import).

export async function scanSessions(machine, { agent = '', fetchImpl = (...a) => globalThis.fetch(...a) } = {}) {
  const params = new URLSearchParams({ machine })
  if (agent) params.set('agent', agent)
  const res = await fetchImpl(`/api/chat/sessions/scan?${params.toString()}`, {
    credentials: 'same-origin',
    headers: { Accept: 'application/json' },
  })
  let data = null
  try {
    data = await res.json()
  } catch {
    data = null
  }
  if (!res.ok) {
    const err = new Error(data?.error || `Could not scan sessions (${res.status}).`)
    err.status = res.status
    err.code = data?.code || ''
    throw err
  }
  return Array.isArray(data?.sessions) ? data.sessions : []
}

export async function importSession(payload, { fetchImpl = (...a) => globalThis.fetch(...a) } = {}) {
  const res = await fetchImpl('/api/chat/sessions/import', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify(payload),
  })
  let data = null
  try {
    data = await res.json()
  } catch {
    data = null
  }
  if (!res.ok) {
    const err = new Error(data?.error || `Could not import session (${res.status}).`)
    err.status = res.status
    err.code = data?.code || ''
    err.livePid = data?.livePid || 0
    err.tmuxSession = data?.tmuxSession || ''
    err.tmuxPane = data?.tmuxPane || ''
    throw err
  }
  return data
}

const AGENT_LABEL = { claude: 'Claude', codex: 'Codex', gemini: 'Gemini' }
export const agentBadge = (agent) => AGENT_LABEL[agent] || String(agent || 'Agent')

export function relativeAge(ms, now = Date.now()) {
  if (!ms) return ''
  const mins = Math.floor(Math.max(0, now - ms) / 60000)
  if (mins < 1) return 'just now'
  if (mins < 60) return `${mins}m ago`
  const hrs = Math.floor(mins / 60)
  if (hrs < 24) return `${hrs}h ago`
  return `${Math.floor(hrs / 24)}d ago`
}

/** Sort scanned sessions putting any session matching a given terminal tab first. */
export function sortForTab(sessions = [], tab = null) {
  const list = Array.isArray(sessions) ? [...sessions] : []
  if (!tab) return list
  const matches = (s) =>
    (tab.id && s.tabId === tab.id) ||
    (tab.name && s.tmuxSession && s.tmuxSession.toLowerCase() === tab.name.toLowerCase()) ||
    (tab.name && s.tabName && s.tabName.toLowerCase() === tab.name.toLowerCase())
  return list.sort((a, b) => {
    const am = matches(a) ? 1 : 0
    const bm = matches(b) ? 1 : 0
    if (am !== bm) return bm - am
    return (b.updatedAt || 0) - (a.updatedAt || 0)
  })
}
