// The small decisions of Settings > Accounts, without a page: what a row
// says, which machine switches it has, how long a sign-in has left, and what
// a failed finish leaves possible.

/** The name a new account is offered. */
export const DEFAULT_LABEL = 'ChatGPT'
/** The hub's limit on an account's name. */
export const LABEL_MAX = 60

const PROVIDERS = { claude: 'Claude', codex: 'Codex · ChatGPT', gemini: 'Gemini · Antigravity' }
const KINDS = { api_key: 'API key' }

/** Provider sections in Settings > Accounts, in display order. */
export const PROVIDER_GROUPS = [
  { driver: 'claude', name: 'Claude', emptyLabel: 'Claude' },
  { driver: 'codex', name: 'ChatGPT', emptyLabel: 'ChatGPT' },
  { driver: 'gemini', name: 'Gemini', emptyLabel: 'Gemini' },
]

/** Prefix required for a `claude setup-token` value. */
export const CLAUDE_TOKEN_PREFIX = 'sk-ant-oat01-'

/** "Codex · ChatGPT"; a driver this page does not know keeps its own name. */
export const providerName = (driver) => PROVIDERS[driver] ?? String(driver || 'Account')

/** The badge of an account that is not ok, or '' for one that is. */
export function stateBadge(state) {
  if (state === 'needs_sign_in') return 'Needs sign-in'
  if (state === 'rotating') return 'Refreshing'
  return ''
}

/** "5 min ago", "3 h ago", "2 d ago"; '' without a time. */
export function ago(ms, now = Date.now()) {
  if (!ms) return ''
  const m = Math.floor(Math.max(0, now - ms) / 60000)
  if (m < 1) return 'just now'
  if (m < 60) return `${m} min ago`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h} h ago`
  return `${Math.floor(h / 24)} d ago`
}

/** The second line of a row: provider, then what the hub knows of the account. */
export function accountMeta(a, now = Date.now()) {
  const parts = [providerName(a?.driver)]
  if (KINDS[a?.kind]) parts.push(KINDS[a.kind])
  if (a?.identity) parts.push(a.identity)
  if (a?.plan) parts.push(a.plan)
  const used = ago(a?.usedAt, now)
  if (used) parts.push(`last used ${used}`)
  return parts.join(' · ')
}

/** The machines chat is allowed on, from GET /api/chat/machines, in its order. */
export function chatMachines(view) {
  const list = Array.isArray(view?.configured) ? view.configured : []
  return list.filter((m) => m && typeof m.name === 'string' && m.chat === 'allowed').map((m) => m.name)
}

/**
 * Configured machines that can run a one-tap sign-in, chat-allowed first,
 * then any other configured machine.
 */
export function signInMachines(view) {
  const list = Array.isArray(view?.configured) ? view.configured : []
  const allowed = []
  const other = []
  for (const m of list) {
    if (!m || typeof m.name !== 'string' || !m.name) continue
    if (m.chat === 'allowed') allowed.push(m.name)
    else other.push(m.name)
  }
  return [...allowed, ...other]
}

/**
 * Best guess for which machine to open the sign-in browser on:
 * the machine the person is currently on (if it is a team machine),
 * else the last machine used, else the first available machine.
 */
export function defaultSignInMachine(machines = [], { currentMachine = '', lastMachine = '' } = {}) {
  if (currentMachine && machines.includes(currentMachine)) return currentMachine
  if (lastMachine && machines.includes(lastMachine)) return lastMachine
  return machines[0] || ''
}

/**
 * One switch per chat machine, on when the account is granted there. A grant
 * on a machine chat is no longer allowed on keeps its switch (on), so it can
 * still be taken away; it is never offered once it is off.
 * @returns {{name: string, on: boolean, stale: boolean}[]}
 */
export function machineToggles(account, machines = []) {
  if (account?.allMachines) {
    // Every machine of the team, except the ones switched off.
    const off = Array.isArray(account.excluded) ? account.excluded : []
    return machines.map((name) => ({ name, on: !off.includes(name), stale: false }))
  }
  const granted = Array.isArray(account?.machines) ? account.machines : []
  const out = machines.map((name) => ({ name, on: granted.includes(name), stale: false }))
  for (const name of granted) if (!machines.includes(name)) out.push({ name, on: true, stale: true })
  return out
}

/** Milliseconds a sign-in has left (never negative). */
export const remaining = (expiresAt, now = Date.now()) => Math.max(0, (Number(expiresAt) || 0) - now)

/** A sign-in whose time has passed. */
export const expired = (expiresAt, now = Date.now()) => remaining(expiresAt, now) <= 0

/** "9:05" for the time left; "0:00" at the end. */
export function countdown(expiresAt, now = Date.now()) {
  const s = Math.ceil(remaining(expiresAt, now) / 1000)
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

// The hub checks who is asking before it takes the attempt: these refusals
// leave it waiting. Anything else (an answer about the address, no answer at
// all) may have spent it, so the page never sends it again.
const ATTEMPT_KEPT = new Set(['needs_session', 'worker', 'paused'])

/** After a failed finish: 'again' (the same attempt may be tried) or 'spent'. */
export const afterFinishFailure = (err) => (ATTEMPT_KEPT.has(err?.code) ? 'again' : 'spent')

/** "Stopping 2 chats on omarchy2." or '' when nothing is being stopped. */
export function stoppingWords(n, machine = '') {
  if (!(n > 0)) return ''
  return `Stopping ${n} chat${n === 1 ? '' : 's'}${machine ? ` on ${machine}` : ''}.`
}

/** What is said once after a grant is taken away or an account removed. */
export function changeNotice(res, machine = '') {
  return [stoppingWords(res?.stopping, machine), typeof res?.note === 'string' ? res.note : ''].filter(Boolean).join(' ')
}

/** What a name is missing before it is sent, or ''. */
export function labelProblem(label) {
  const l = String(label ?? '').trim()
  if (!l) return 'Give the account a name.'
  if (l.length > LABEL_MAX) return `A name is at most ${LABEL_MAX} characters.`
  return ''
}

/** Where the provider sends the browser back to: only such an address is sent to the hub. */
export const RETURN_PREFIX = 'http://127.0.0.1'

/** What is wrong with a pasted address before it is sent (a try spends the sign-in), or ''. */
export function addressProblem(address) {
  const a = String(address ?? '').trim()
  if (!a) return 'Paste the address from the address bar.'
  if (!a.startsWith(RETURN_PREFIX)) return `That is not it: the address starts with ${RETURN_PREFIX}. Copy the whole address bar of the error page.`
  return ''
}

/** What is wrong with a pasted Claude setup token before it is sent, or ''. */
export function claudeTokenProblem(token) {
  const t = String(token ?? '').trim()
  if (!t) return 'Paste the token from claude setup-token.'
  if (/\s/.test(t) || !t.startsWith(CLAUDE_TOKEN_PREFIX) || t.length < CLAUDE_TOKEN_PREFIX.length + 8) {
    return `That does not look like a Claude setup token (starts with ${CLAUDE_TOKEN_PREFIX}).`
  }
  return ''
}

/** Group accounts under Claude, ChatGPT, and Gemini (plus any unknown drivers at the end). */
export function groupAccounts(accounts = []) {
  const list = Array.isArray(accounts) ? accounts : []
  const byDriver = new Map()
  for (const a of list) {
    const d = a?.driver || 'other'
    if (!byDriver.has(d)) byDriver.set(d, [])
    byDriver.get(d).push(a)
  }
  const groups = PROVIDER_GROUPS.map((g) => ({
    ...g,
    accounts: byDriver.get(g.driver) || [],
  }))
  const known = new Set(PROVIDER_GROUPS.map((g) => g.driver))
  for (const [driver, items] of byDriver.entries()) {
    if (!known.has(driver)) groups.push({ driver, name: providerName(driver), emptyLabel: providerName(driver), accounts: items })
  }
  return groups
}

/** Suggest a default label like "Claude 1", "Claude 2", "ChatGPT", "ChatGPT 2". */
export function nextAccountLabel(driver, accounts = []) {
  const list = Array.isArray(accounts) ? accounts : []
  const taken = new Set(list.map((a) => String(a?.label || '').trim().toLowerCase()))
  const base = driver === 'claude' ? 'Claude' : driver === 'gemini' ? 'Gemini' : 'ChatGPT'
  if (driver !== 'claude' && !taken.has(base.toLowerCase())) return base
  let n = list.filter((a) => a?.driver === driver).length + 1
  while (taken.has(`${base} ${n}`.toLowerCase())) n++
  return `${base} ${n}`
}

/** Secondary details for an account row inside its provider group (no redundant provider name). */
export function accountRowMeta(a, now = Date.now()) {
  const parts = []
  if (a?.identity) parts.push(a.identity)
  if (a?.plan) parts.push(a.plan)
  const used = ago(a?.usedAt, now)
  if (used) parts.push(`last used ${used}`)
  return parts.join(' · ')
}
