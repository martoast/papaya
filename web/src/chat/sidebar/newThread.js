// Starting a thread (POST /api/threads, internal/httpapi/chat_http.go
// createThread): the form's checks, the words for each refusal, and the folder
// last used on each machine. Pure apart from fetch and localStorage, both
// passed in or guarded, so it is tested in Node.

/** The permission modes a thread can start in, most careful first. */
export const MODES = [
  { id: 'supervised', label: 'Supervised' },
  { id: 'accept-edits', label: 'Accept edits' },
  { id: 'auto', label: 'Auto' },
  { id: 'full', label: 'Full access' },
]
/** Agents start autonomous unless the person picks otherwise. */
export const DEFAULT_MODE = 'auto'
export const DEFAULT_MODEL = 'default'

// The hub's limits (createThread): name 64, model 128, cwd 4096, no control characters.
const MAX_NAME = 64
const MAX_CWD = 4096
const CONTROL = /[\u0000-\u001f\u007f]/

/**
 * The form's own checks, before anything is sent. Each problem is keyed by
 * its field, in words.
 * @param {{machine?: string, cwd?: string, name?: string}} form
 * @param {Array<{name: string, online: boolean}>} machines
 * @returns {Record<string, string>} empty when the form may be sent
 */
export function checkForm(form, machines = []) {
  const out = {}
  const machine = (form.machine ?? '').trim()
  const cwd = (form.cwd ?? '').trim()
  const name = (form.name ?? '').trim()
  if (!machine) out.machine = 'Choose a machine.'
  else {
    const m = machines.find((x) => x.name === machine)
    if (m && !m.online) out.machine = `${machine} is offline.`
  }
  if (!cwd) out.cwd = 'Enter the folder the agent works in.'
  else if (!cwd.startsWith('/')) out.cwd = 'Use a full path, starting with /.'
  else if (cwd.length > MAX_CWD || CONTROL.test(cwd)) out.cwd = 'That path is too long or holds a control character.'
  if (name.length > MAX_NAME) out.name = `At most ${MAX_NAME} characters.`
  else if (CONTROL.test(name)) out.name = 'The name holds a control character.'
  return out
}

/**
 * The request body for a checked form.
 * @param {{machine: string, cwd: string, name?: string, model?: string, permMode?: string}} form
 */
export function requestBody(form) {
  return {
    machine: form.machine.trim(),
    sshUser: '',
    cwd: form.cwd.trim(),
    agent: 'claude',
    name: (form.name ?? '').trim(),
    model: form.model || DEFAULT_MODEL,
    permMode: form.permMode || DEFAULT_MODE,
  }
}

/**
 * A refusal of POST /api/threads in words. The hub's own message is kept: it
 * names the reason (missing runner, account, quarantine, single person).
 * @param {number} status
 * @param {string} message  the hub's {error}
 * @returns {string}
 */
export function refusalWords(status, message = '') {
  const said = (message || '').trim()
  const cap = said ? said[0].toUpperCase() + said.slice(1) : ''
  const end = cap && !/[.!?]$/.test(cap) ? `${cap}.` : cap
  switch (status) {
    case 503:
      // Chat is off, the runner is missing there, or the account could not be resolved.
      return `The agent cannot start there yet. ${end || 'The hub is not ready for chat.'}`
    case 403:
      return said === 'forbidden' || !said ? 'You may not start an agent on that machine.' : end
    case 409:
      return end || 'That machine or account is taken or not verified.'
    case 422:
      return end || 'Plan mode is not available yet.'
    case 400:
      return end || 'The hub did not accept the form.'
    case 0:
      return 'The hub could not be reached. Check the connection and try again.'
    default:
      return `The thread could not be created${end ? `: ${end}` : '.'}`
  }
}

/**
 * Creates the thread. Resolves with the thread, or rejects with
 * {status, message, words}.
 * @param {object} body  requestBody(form)
 * @param {typeof fetch} [fetchImpl]
 */
export async function createThread(body, fetchImpl = globalThis.fetch) {
  let res
  try {
    res = await fetchImpl('/api/threads', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify(body),
    })
  } catch {
    throw { status: 0, message: '', words: refusalWords(0) }
  }
  let data = null
  try {
    data = await res.json()
  } catch {
    data = null
  }
  if (res.ok && data?.id) return data
  const message = typeof data?.error === 'string' ? data.error : ''
  throw { status: res.status, message, words: refusalWords(res.status, message) }
}

// The folder last used on each machine, in this browser.
const FOLDERS = 'papaya.chat.folders.v1'

function readFolders(storage) {
  try {
    const v = JSON.parse(storage?.getItem(FOLDERS) ?? '{}')
    return v && typeof v === 'object' ? v : {}
  } catch {
    return {}
  }
}

/** The folder last used on machine, or ''. */
export function lastFolder(machine, storage = globalThis.localStorage) {
  const v = readFolders(storage)[machine]
  return typeof v === 'string' ? v : ''
}

/** Remembers the folder used on machine. */
export function rememberFolder(machine, cwd, storage = globalThis.localStorage) {
  try {
    const all = readFolders(storage)
    all[machine] = cwd
    storage?.setItem(FOLDERS, JSON.stringify(all))
  } catch {
    // Private mode or a full quota: the default is only a convenience.
  }
}

/**
 * The machine to preselect: the first online one.
 * @param {Array<{name: string, online: boolean}>} machines
 */
export function firstMachine(machines) {
  return machines.find((m) => m.online)?.name ?? ''
}
