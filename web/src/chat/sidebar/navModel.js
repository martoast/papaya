// The page's sidebar with chat on (the owner's ruling: the sidebar is the only
// navigation, laid out as T3's; docs/chat/17-layout.md 17.2-17.4). One flat
// list of chats, each a three-line card:
//   1. the project (the chat's folder: its badge and name, home is "~") and,
//      at the right, the age ("24m") or the status that replaces it;
//   2. the title: the chat's name, else the hub's title from the first
//      message, else "New chat" with its time;
//   3. the machine's name and, at the right, the agent's kind.
// Open chats first by newest activity; working chats in a collapsed
// "Working" shelf, settled ones in "Settled", both at the bottom. Read and
// working rows recede (17.3). Pure, tested in Node.

import { rowStatus } from './model.js'

// The status a row shows in place of its time (17.3), by our statuses.
const WORDS = { approval: 'Approval', answer: 'Input', failed: 'Failed', limited: 'Limited', working: 'Working', unread: 'Done' }

/** "24m", "2h", "1d" (at least "1m"). */
export function age(ms, now = Date.now()) {
  const m = Math.max(1, Math.round((now - ms) / 60000))
  if (m < 60) return `${m}m`
  const h = Math.round(m / 60)
  if (h < 24) return `${h}h`
  return `${Math.round(h / 24)}d`
}

/** Two letters for a badge ("hp-prodesk" → "HP", "notes app" → "NA", "~" → "~"). */
export function badge(name) {
  if (name === '~') return '~'
  const parts = String(name || '').split(/[^a-zA-Z0-9]+/).filter(Boolean)
  if (!parts.length) return '··'
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase()
  return (parts[0][0] + parts[1][0]).toUpperCase()
}

/** A folder with the account's home shortened to ~. */
export function shortFolder(cwd, user = '') {
  const c = String(cwd || '')
  if (!c) return ''
  for (const home of [user === 'root' ? '/root' : '', user ? `/home/${user}` : '', user ? `/Users/${user}` : ''].filter(Boolean)) {
    if (c === home) return '~'
    if (c.startsWith(`${home}/`)) return `~${c.slice(home.length)}`
  }
  return c
}

/** The project a chat is in: its folder's last part ("~" for the home folder). */
export function projectOf(cwd, user = '') {
  const short = shortFolder(cwd, user)
  if (!short || short === '~') return short ? '~' : ''
  const parts = short.split('/').filter(Boolean)
  return parts[parts.length - 1] || short
}

const clock = (ms) => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })

/** The title of a chat: its name, the hub's title, or "New chat" with its time. */
export function chatTitle(t) {
  return t.name || t.title || `New chat · ${clock(t.createdAt || t.updatedAt || Date.now())}`
}

/** Whether a row matches a search (title, project, machine, folder). */
const matches = (row, q) => !q || [row.title, row.project, row.machine, row.folder].some((v) => String(v).toLowerCase().includes(q))

/**
 * @param {{threads: object[], machines?: object[]}} shell
 * @param {{isUnread?: (t: object) => boolean, machineName?: (t: object) => string, now?: number, query?: string, selected?: string}} [o]
 *   selected: the chat shown, which stays in the list while it works
 *   machineName: the name a thread's machine goes by ('' when unknown: never the identity key)
 * @returns {{rows: object[], working: object[], settled: object[]}}
 */
export function buildNav(shell, { isUnread = () => false, machineName = () => '', now = Date.now(), query = '', selected = '' } = {}) {
  const threads = (Array.isArray(shell?.threads) ? shell.threads : []).filter((t) => !t.archivedAt && !t.parentId)
  const offline = new Set((shell?.machines ?? []).filter((m) => m.online === false).map((m) => m.name))
  const q = query.trim().toLowerCase()
  const toRow = (t) => {
    const machine = machineName(t) || ''
    const status = machine && offline.has(machine) ? 'offline' : rowStatus(t, isUnread(t))
    const project = projectOf(t.cwd, t.sshUser)
    return {
      id: t.id,
      project,
      badge: project && project !== '~' ? badge(project) : '',
      machine,
      title: chatTitle(t),
      status,
      word: status === 'offline' ? 'Offline' : WORDS[status] || '',
      age: age(t.updatedAt || t.createdAt || now, now),
      // Read and working rows recede; rows that need the person never do (17.3).
      recede: status === 'idle' || status === 'working' || status === 'offline',
      dim: status === 'working',
      folder: shortFolder(t.cwd, t.sshUser),
      kind: t.agent || 'claude',
      updatedAt: t.updatedAt ?? 0,
      settled: !!t.settledAt,
    }
  }
  const newest = (a, b) => b.updatedAt - a.updatedAt || (a.id < b.id ? -1 : 1)
  const all = threads.map(toRow).filter((r) => matches(r, q))
  return {
    rows: all.filter((r) => !r.settled && (r.status !== 'working' || r.id === selected)).sort(newest),
    working: all.filter((r) => !r.settled && r.status === 'working' && r.id !== selected).sort(newest),
    settled: all.filter((r) => r.settled).sort(newest),
  }
}
