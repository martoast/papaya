// Your own accounts (Alex, 2026-12-19: teammates bring their own model and
// subscription): a person adds their own Claude subscription (a setup token
// from `claude setup-token`), sees and removes it. Their own chats run on
// it, and in a chat shared with them they may answer on it instead of the
// owner's quota. A personal OpenRouter key is not taken.

async function call(fetchImpl, method, url, body) {
  const res = await fetchImpl(url, {
    method,
    credentials: 'same-origin',
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  })
  if (res.status === 204) return null
  const data = await res.json().catch(() => null)
  if (!res.ok) {
    const err = new Error(data?.error || `the hub answered ${res.status}`)
    err.status = res.status
    throw err
  }
  return data
}

/** The caller's own accounts; none from an older hub. */
export async function listMyAccounts(fetchImpl = globalThis.fetch) {
  try {
    const list = await call(fetchImpl, 'GET', '/api/chat/my-accounts')
    return Array.isArray(list) ? list.filter((a) => a && typeof a.id === 'string') : []
  } catch (err) {
    if (err.status === 404) return []
    throw err
  }
}

export const addMyAccount = ({ label, token }, fetchImpl = globalThis.fetch) =>
  call(fetchImpl, 'POST', '/api/chat/my-accounts', { driver: 'claude', label: String(label).trim(), token: String(token).trim() })

export const removeMyAccount = (id, fetchImpl = globalThis.fetch) => call(fetchImpl, 'DELETE', `/api/chat/my-accounts/${encodeURIComponent(id)}`)

/** What is wrong with a new account, in words; '' when it can be sent. */
export function accountProblem({ label, token }) {
  const l = String(label ?? '').trim()
  const t = String(token ?? '').trim()
  if (!l) return 'Give it a name.'
  if (l.length > 60) return 'At most 60 characters for the name.'
  if (t.startsWith('sk-or-')) return 'A personal OpenRouter key is not taken: it would run on other people’s machines.'
  if (!t.startsWith('sk-ant-oat01-')) return 'Paste a Claude setup token (sk-ant-oat01-…), from `claude setup-token`.'
  return ''
}

/**
 * The choices for answering one message in a chat shared with you: the
 * owner's quota, or one of your own accounts (as a message.send driver).
 */
export function payerChoices(accounts) {
  return [{ key: '', label: 'Owner’s quota', driver: null }].concat(
    (accounts ?? []).filter((a) => a.driver === 'claude').map((a) => ({ key: a.id, label: `Your ${a.label}`, driver: { agent: 'claude', account: `hub:${a.id}` } })),
  )
}
