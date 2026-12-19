// Starting a chat (POST /api/threads, internal/httpapi/chat_http.go
// createThread): pick the machine and go. The request, the words for each
// refusal, the machines in order, and the last one used. Pure apart from
// fetch and localStorage, both passed in or guarded, so it is tested in Node.

/**
 * The request for a chat on machine: the home folder (cwd empty: the hub
 * resolves it to the account's home), the default model, and Auto, the most
 * autonomous mode that needs no extra step (Full access needs a confirmed
 * session). No name: the thread is titled from its first message. All of it
 * can be changed in the chat itself.
 * The agent is Claude unless a choice names another:
 * {kind: 'codex', account: 'hub:<id>'} runs Codex on a hub account.
 * @param {string} machine
 * @param {{kind?: string, account?: string}} [agent]
 */
export function requestBody(machine, choice = null, projectId = '') {
  const kind = choice?.agent || choice?.kind || 'claude'
  const model = choice?.model || 'default'
  const body = { machine, sshUser: '', cwd: '', agent: kind, name: '', model, permMode: '' } // '': the hub's default (full access where the agent can run it)
  if (choice?.account) body.account = choice.account
  if (choice?.effort) body.effort = choice.effort
  // The project the chat starts in (projects/projects.js); none when ''.
  if (projectId) body.projectId = projectId
  return body
}

/**
 * The agents a new chat can run: Claude first, then Codex and Gemini on each
 * hub account that is signed in.
 * @param {object[]} accounts  GET /api/chat/accounts {accounts}
 * @returns {{key: string, label: string, kind: string, account?: string}[]}
 */
export function agentChoices(accounts = []) {
  const out = [{ key: 'claude', label: 'Claude', kind: 'claude' }]
  for (const a of Array.isArray(accounts) ? accounts : []) {
    if (a?.state === 'needs_sign_in' || !a?.id) continue
    if (a.driver === 'codex') {
      out.push({ key: `hub:${a.id}`, label: `GPT · ${a.label || 'ChatGPT'}`, kind: 'codex', account: `hub:${a.id}` })
    } else if (a.driver === 'gemini') {
      out.push({ key: `hub:${a.id}`, label: `Gemini · ${a.label || 'Gemini'}`, kind: 'gemini', account: `hub:${a.id}` })
    }
  }
  return out
}

const AGENT_KEY = 'papaya.chat.lastAgent'

/** The agent choice used last, if it is still offered; else the first. */
export function lastAgent(choices, storage = globalThis.localStorage) {
  let key = ''
  try {
    key = storage?.getItem(AGENT_KEY) || ''
  } catch {}
  return choices.find((c) => c.key === key) || choices[0]
}

export function rememberAgent(key, storage = globalThis.localStorage) {
  try {
    storage?.setItem(AGENT_KEY, key)
  } catch {}
}

const MODEL_KEY = 'papaya.chat.lastModel.v1'

/**
 * Sticky last model selection ({agent, account, model, effort}) per browser.
 * Falls back to the first ready provider instance's default model when the
 * remembered selection is missing or no longer offered.
 */
export function lastModelSelection(instances = [], storage = globalThis.localStorage) {
  let saved = null
  try {
    const raw = storage?.getItem(MODEL_KEY)
    if (raw) saved = JSON.parse(raw)
  } catch {}
  const list = Array.isArray(instances) ? instances : []
  if (saved && typeof saved === 'object' && typeof saved.agent === 'string' && saved.agent) {
    if (!list.length) {
      return {
        agent: saved.agent,
        account: typeof saved.account === 'string' ? saved.account : '',
        model: typeof saved.model === 'string' && saved.model ? saved.model : 'default',
        effort: typeof saved.effort === 'string' ? saved.effort : '',
      }
    }
    const inst =
      list.find((i) => i.ready !== false && i.driver === saved.agent && (i.account || '') === (saved.account || '')) ||
      list.find((i) => i.ready !== false && i.driver === saved.agent)
    if (inst) {
      const m =
        (saved.model && saved.model !== 'default' && inst.models?.find((x) => x.id === saved.model)) ||
        inst.models?.find((x) => x.isDefault) ||
        inst.models?.[0] ||
        null
      const effs = Array.isArray(m?.efforts) ? m.efforts : []
      const eff = effs.length
        ? saved.effort && effs.includes(saved.effort)
          ? saved.effort
          : m.defaultEffort || effs[0] || ''
        : ''
      return {
        agent: inst.driver,
        account: inst.account || '',
        model: m?.id || 'default',
        effort: eff,
      }
    }
  }
  const first = list.find((i) => i.ready !== false && i.models?.length) || list.find((i) => i.ready !== false) || list[0]
  if (first) {
    const m = first.models?.find((x) => x.isDefault) || first.models?.[0] || null
    return {
      agent: first.driver || 'claude',
      account: first.account || '',
      model: m?.id || 'default',
      effort: m?.defaultEffort || (Array.isArray(m?.efforts) && m.efforts[0]) || '',
    }
  }
  return { agent: 'claude', account: '', model: 'default', effort: '' }
}

export function rememberModelSelection(sel, storage = globalThis.localStorage) {
  if (!sel || typeof sel !== 'object') return
  try {
    storage?.setItem(
      MODEL_KEY,
      JSON.stringify({
        agent: sel.agent || 'claude',
        account: sel.account || '',
        model: sel.model || 'default',
        effort: sel.effort || '',
      }),
    )
  } catch {}
}

/**
 * A refusal of POST /api/threads in words. The hub's own message is kept: it
 * names the reason (missing runner, account, quarantine, single person).
 * @param {number} status
 * @param {string} message  the hub's {error}
 * @param {string} [code]  the hub's {code}, when it gives one
 * @returns {string}
 */
export function refusalWords(status, message = '', code = '') {
  const said = (message || '').trim()
  const cap = said ? said[0].toUpperCase() + said.slice(1) : ''
  const end = cap && !/[.!?]$/.test(cap) ? `${cap}.` : cap
  // The agent is not installed there, or its install folder is unsafe.
  if (code === 'machine_not_ready') return `This machine is not ready for chat.${end ? ` ${end}` : ''}`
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
  const code = typeof data?.code === 'string' ? data.code : ''
  throw { status: res.status, code, message, words: refusalWords(res.status, message, code) }
}

// The machine last used, in this browser.
const LAST = 'papaya.chat.lastMachine.v1'

/** The machine last used for a chat, or ''. */
export function lastMachine(storage = globalThis.localStorage) {
  try {
    const v = storage?.getItem(LAST)
    return typeof v === 'string' ? v : ''
  } catch {
    return ''
  }
}

/** Remembers the machine a chat was started on. */
export function rememberMachine(machine, storage = globalThis.localStorage) {
  try {
    storage?.setItem(LAST, machine)
  } catch {
    // Private mode or a full quota: the order is only a convenience.
  }
}

/**
 * The machines a chat can start on, the last one used first, then the rest
 * in the hub's order; after them the ones that cannot, each with a short
 * reason (terminal only: the operator has not allowed chat there; no account
 * set up; offline). `hosts` is the host picker's list
 * (GET /api/hosts: name, user, online, known); without it, the shell's
 * machines are offered as they are.
 * @param {Array<{name: string, online: boolean}>} shell
 * @param {Array<{name: string, user?: string, online?: boolean, known?: boolean}>|null} hosts
 * @param {string} [last]
 * @returns {Array<{name: string, reason: string}>}
 */
export function machineChoices(shell = [], hosts = null, last = '') {
  const online = new Map(shell.map((m) => [m.name, !!m.online]))
  // The operator chooses which machines chat may run on (shell machine.chat);
  // the others are terminal only.
  const notAllowed = new Set(shell.filter((m) => m.chat === 'not_allowed').map((m) => m.name))
  const rows = Array.isArray(hosts)
    ? hosts.map((h) => {
        const up = online.has(h.name) ? online.get(h.name) : !(h.known && !h.online)
        return { name: h.name, reason: notAllowed.has(h.name) ? 'terminal only' : !h.user ? 'no account set up' : !up ? 'offline' : '' }
      })
    : shell.map((m) => ({ name: m.name, reason: notAllowed.has(m.name) ? 'terminal only' : m.online ? '' : 'offline' }))
  const usable = rows.filter((r) => !r.reason)
  const first = usable.filter((r) => r.name === last)
  return [...first, ...usable.filter((r) => r.name !== last), ...rows.filter((r) => r.reason)]
}
