// The hub's provider accounts (docs/chat/19-providers.md, 19.13;
// internal/httpapi/chat_accounts.go): GET /api/chat/accounts, POST
// /api/chat/accounts/signin and /signin/{attempt}, PUT and DELETE
// /api/chat/accounts/{id}/machines/{machine}, DELETE /api/chat/accounts/{id}.
// Every refusal is {error, code}; the page shows the hub's own words.
//
// Nothing here keeps or logs what it carries: the sign-in address, the
// attempt and the pasted address live only in the caller's memory.

import { DeviceError, refusalWords } from '../devices/api.js'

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
    const said = typeof data?.error === 'string' ? data.error.trim() : ''
    // The hub's words first; the page's words for the code only when it sent none.
    const words = said || (res.status >= 500 ? `Papaya could not do it now (${res.status}).` : refusalWords(code))
    throw new DeviceError(res.status, code, words)
  }
  return data
}

/** The list is not for this hub or this person: the section is not shown at all. */
export const accountsHidden = (err) => (err?.status === 404 && err?.code === 'accounts_off') || err?.status === 403

/** @param {typeof fetch} [fetchImpl] */
export function createAccountsApi(fetchImpl = (...a) => globalThis.fetch(...a)) {
  const account = (id) => `/api/chat/accounts/${encodeURIComponent(id)}`
  const grant = (id, machine) => `${account(id)}/machines/${encodeURIComponent(machine)}`
  return {
    /** {accounts: [Account], signIn: boolean, machineSignIn?: boolean} */
    list: () => call(fetchImpl, 'GET', '/api/chat/accounts'),
    // Every account's usage limits (internal/usage), and a fresh reading.
    usage: () => call(fetchImpl, 'GET', '/api/chat/usage'),
    refreshUsage: () => call(fetchImpl, 'POST', '/api/chat/usage/refresh'),
    /** The chat machine settings: {configured: [{name, chat}]}. */
    machines: () => call(fetchImpl, 'GET', '/api/chat/machines'),
    /** {attempt, mode, machine?, url?, expiresAt} */
    startSignIn: (label, machine = '') =>
      call(fetchImpl, 'POST', '/api/chat/accounts/signin', machine ? { driver: 'codex', label, machine } : { driver: 'codex', label }),
    /** {status: 'waiting'|'done'|'failed'|'expired', machine?, account?, error?} */
    pollSignIn: (attempt) => call(fetchImpl, 'GET', `/api/chat/accounts/signin/${encodeURIComponent(attempt)}`),
    /** Cancel a waiting sign-in and close any remote loopback listener. */
    cancelSignIn: (attempt) => call(fetchImpl, 'DELETE', `/api/chat/accounts/signin/${encodeURIComponent(attempt)}`),
    /** The new Account. An attempt is spent by one try, whatever comes of it. */
    finishSignIn: (attempt, address) => call(fetchImpl, 'POST', `/api/chat/accounts/signin/${encodeURIComponent(attempt)}`, { address }),
    /** Enroll a Claude setup token. Never logged or echoed. */
    addToken: (driver, label, token) => call(fetchImpl, 'POST', '/api/chat/accounts/token', { driver, label, token }),
    /** Rename an account. Returns {account, accounts}. */
    rename: (id, label) => call(fetchImpl, 'PATCH', account(id), { label }),
    /** {accounts, stopping, note} */
    grant: (id, machine) => call(fetchImpl, 'PUT', grant(id, machine)),
    revoke: (id, machine) => call(fetchImpl, 'DELETE', grant(id, machine)),
    remove: (id) => call(fetchImpl, 'DELETE', account(id)),
  }
}
