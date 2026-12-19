// The page's sidebar with chat on (the owner's ruling: the sidebar is the only
// navigation, laid out as T3's; docs/chat/17-layout.md 17.2-17.4). One flat
// list of chats, each a three-line card:
//   1. the project (the chat's folder: its badge and name, home is "~") and,
//      at the right, the age ("24m") or the status that replaces it;
//   2. the title: the chat's name, else the hub's title from the first
//      message, else "New chat" with its time;
//   3. the machine's name and, at the right, the agent's kind.
// Chats by newest activity, working ones in a Working shelf (the
// owner: no Working shelf); settled ones in "Settled" at the bottom. Read and
// working rows recede (17.3). Pure, tested in Node.

import { isConductor } from '../conductor/conductor.js'

// The status a row shows in place of its time (17.3), by our statuses.
const WORDS = {
  connecting: 'Connecting',
  reconnecting: 'Reconnecting',
  offline: 'Offline',
  approval: 'Approval',
  answer: 'Input',
  setup: 'Setting up',
  working: 'Working',
  background: 'Background',
  limited: 'Limited',
  failed: 'Failed',
  unread: 'Done',
  deleting: 'Deleting',
}
const NEEDS_YOU = new Set(['approval', 'answer', 'failed'])
const ATTENTION = { quarantined: 'The machine is quarantined until an admin verifies it.', not_ready: 'The machine is not ready for chat.', not_sent: 'A message was not sent.' }
const CONNECTION = { connecting: 'connecting', reconnecting: 'reconnecting', unreachable: 'offline' }
// What qualifies a word, shown on touch and said to screen readers (Sol: not
// in a hover tooltip only): whose approval, and why it waits.
const APPROVE_NOTE = { confirm: 'confirm it is you', enrol: 'not enrolled here', paused: 'paused', other_device: 'other device' }
const APPROVE_TIP = {
  confirm: 'Needs approval. To approve from this device, Confirm it is you.',
  enrol: 'Needs approval. This device is not enrolled to approve.',
  paused: 'Needs approval. Approvals are paused until an admin verifies a machine.',
  other_device: 'Needs approval. Approve from an enrolled device.',
}

/**
 * Whether the hub is still deleting a thread: DELETE /api/threads/{id}
 * answered 202 (the machine unreachable or its stop not yet confirmed), and
 * the shell lists it with thread.attention {kind: 'deleting', text} until the
 * removal frame. `local` covers the moment between the 202 and that frame.
 */
export const isDeleting = (t, local = () => false) => !!t && (t.attention?.kind === 'deleting' || local(t))

/** "Deleting · waiting for hp" (the machine the deletion waits on). */
export const deletingWords = (machine) => (machine ? `Deleting · waiting for ${machine}` : 'Deleting')

/**
 * The status of one chat, from the hub's thread (the shell's Thread) and this
 * page's connection; true to the hub, never guessed. Which field drives each:
 *   connecting / reconnecting / offline  this page's chat connection (connection.js phase);
 *   offline                              thread.offline, or the machine offline in shell.machines
 *                                        (an idle agent the hub closed, status 'stopped', is not a status:
 *                                        the row keeps its age, or Done if unread);
 *   approval / input                     thread.status 'waiting' + pendingKind (approval|plan / question);
 *   setting up                           thread.status 'starting' (thread.phase says which step);
 *   working                              thread.status 'running' | 'stopping', elapsed from
 *                                        thread.activeRunStartedAt (ticked here, one frame per change);
 *                                        thread.queued in the tooltip;
 *   limited                              thread.status 'limited' (+ limitResetAt);
 *   failed                               thread.status 'failed', only while there is news unseen;
 *   done                                 idle (or stopped) with a result unseen (lastSeq past what was
 *                                        seen), and thread.lastRunStatus 'completed' (when sent);
 *   machine name                         thread.machineName (machineNameOf, liveState.js);
 *   failed (attention)                   thread.attention {kind, text}, until the chat is opened.
 * @returns {{status: string, tip: string}}
 */
export function chatStatus(t, { connection = 'open', machineOffline = false, isUnread = () => false, hasNew = () => false, approval = 'here', attentionSeen = () => false } = {}) {
  // What the chat waits on the person for (an approval or an answer): it stays
  // in view through a reconnect or an offline machine, as it was last known (Sol).
  const pending = t.status === 'waiting' ? (t.pendingKind === 'question' ? 'answer' : 'approval') : null
  const approveNote = approval === 'here' ? '' : (APPROVE_NOTE[approval] ?? APPROVE_NOTE.other_device)
  const pendingTip = pending === 'answer' ? 'It was waiting for your answer.' : pending ? `It was waiting for approval${approveNote ? ` (${approveNote})` : ''}.` : ''
  const withPending = (r) => (pending ? { ...r, pending, note: pending === 'answer' ? 'Input' : 'Approval', tip: `${r.tip} ${pendingTip}` } : r)
  const conn = CONNECTION[connection]
  if (conn) return withPending({ status: conn, tip: conn === 'offline' ? 'Papaya cannot be reached.' : 'Papaya is reconnecting; the status is from before.' })
  if (t.offline || machineOffline) return withPending({ status: 'offline', tip: 'The machine is offline.' })
  // The hub's attention (quarantined | not_ready | not_sent): Failed's colour,
  // its words as the tooltip, until the chat is opened; a quarantine until
  // the hub clears it (Sol), whether or not the chat was opened.
  const kind = t.attention?.kind
  if (kind && (kind === 'quarantined' || !attentionSeen(t))) {
    const r = { status: 'failed', tip: t.attention.text || ATTENTION[kind] || 'Needs a look.', ...(kind === 'not_sent' ? { word: 'Not sent' } : kind === 'quarantined' ? { word: 'Quarantined' } : {}) }
    return withPending(r)
  }
  if (pending === 'answer') return { status: 'answer', tip: 'Needs an answer.' }
  if (pending) return { status: 'approval', tip: approval === 'here' ? 'Needs approval.' : (APPROVE_TIP[approval] ?? APPROVE_TIP.other_device), ...(approveNote ? { note: approveNote } : {}) }
  const waiting = t.queuedCount
  const queued = waiting ? ` ${waiting} queued.` : ''
  const queuedNote = waiting ? { note: `${waiting} queued` } : {}
  if (t.status === 'starting') return { status: 'setup', tip: `Setting up${t.phase ? `: ${t.phase}` : ''}.${queued}`, ...queuedNote }
  if (t.status === 'running' || t.status === 'stopping') return { status: 'working', tip: `${t.status === 'stopping' ? 'Stopping' : 'Working'}.${queued}`, ...queuedNote }
  // Work the agent left running (a command, a watcher, a subagent): not
  // Working (T3 Code keeps them apart), but shown, with what it is.
  // The sidebar gets only the kinds (the details go with the open chat).
  const bg = Array.isArray(t.background) ? t.background.filter((x) => x && x.kind) : []
  if (bg.length && t.status !== 'failed' && t.status !== 'limited') {
    const n = (k) => bg.filter((x) => x.kind === k).length
    const parts = [
      [n('command'), 'command'],
      [n('monitor'), 'watcher'],
      [n('subagent'), 'subagent'],
    ]
      .filter(([c]) => c)
      .map(([c, w]) => `${c} ${w}${c === 1 ? '' : 's'}`)
    return { status: 'background', tip: `Running in the background: ${parts.join(', ')}.`, ...(bg.length > 1 ? { note: `${bg.length}` } : {}) }
  }
  if (t.status === 'limited') return { status: 'limited', tip: 'Usage limit reached.' }
  if (t.status === 'failed') return hasNew(t) ? { status: 'failed', tip: t.lastError || 'The last run failed.' } : { status: 'idle', tip: '' }
  if (isUnread(t) && (!t.lastRunStatus || t.lastRunStatus === 'completed')) return { status: 'unread', tip: 'A new result.' }
  return { status: 'idle', tip: '' }
}

/** "24m", "2h", "1d" (at least "1m"). */
export function age(ms, now = Date.now()) {
  const m = Math.max(1, Math.round((now - ms) / 60000))
  if (m < 60) return `${m}m`
  const h = Math.round(m / 60)
  if (h < 24) return `${h}h`
  return `${Math.round(h / 24)}d`
}

/** Two letters for a badge ("web-store" → "WS", "notes app" → "NA", "~" → "~"). */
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
export function buildNav(shell, { deleting = () => false, isUnread = () => false, hasNew = () => false, attentionSeen = () => false, machineName = () => '', now = Date.now(), query = '', selected = '', connection = 'open', approval = 'here' } = {}) {
  const threads = (Array.isArray(shell?.threads) ? shell.threads : []).filter((t) => !t.archivedAt && !t.parentId)
  const offline = new Set((shell?.machines ?? []).filter((m) => m.online === false).map((m) => m.name))
  const q = query.trim().toLowerCase()
  const toRow = (t) => {
    const machine = machineName(t) || ''
    if (isDeleting(t, deleting)) {
      const words = (t.attention?.kind === 'deleting' && t.attention.text) || deletingWords(machine)
      const project = projectOf(t.cwd, t.sshUser)
      return { id: t.id, projectId: t.projectId || '', project, badge: project && project !== '~' ? badge(project) : '', machine, title: chatTitle(t), name: t.name || '', status: 'deleting', word: words, tip: `${words.replace(/\.$/, '')}. The chat goes when the deletion completes.`, since: 0, age: '', needsYou: false, recede: true, dim: true, folder: shortFolder(t.cwd, t.sshUser), kind: t.agent || 'claude', updatedAt: t.updatedAt ?? 0, settled: false, deleting: true }
    }
    const { status, tip, word, note = '', pending = null } = chatStatus(t, { connection, machineOffline: !!machine && offline.has(machine), isUnread, hasNew, approval, attentionSeen: (x) => x.id === selected || attentionSeen(x) })
    const project = projectOf(t.cwd, t.sshUser)
    const running = status === 'working' || status === 'setup'
    return {
      id: t.id,
      // The Papaya project the chat is in (projects/projects.js), '' when none.
      projectId: t.projectId || '',
      // The project's lead chat (its orchestrator), listed first in it.
      projectLead: t.projectLead === true,
      project,
      badge: project && project !== '~' ? badge(project) : '',
      machine,
      title: chatTitle(t),
      name: t.name || '',
      status,
      word: word || WORDS[status] || '',
      // Shown beside the word on touch and said with it (Sol): "Approval · paused", "Offline · Approval", "Working · 2 queued".
      note,
      pending,
      tip,
      // Everything a screen reader says for the row.
      spoken: [chatTitle(t), [word || WORDS[status] || '', note].filter(Boolean).join(', '), tip].filter(Boolean).join('. '),
      // Elapsed time after Working / Setting up, when the hub says when the run started.
      since: running && Number.isFinite(t.activeRunStartedAt) ? t.activeRunStartedAt : 0,
      age: age(t.updatedAt || t.createdAt || now, now),
      needsYou: NEEDS_YOU.has(status) || !!pending,
      // Read and running rows recede; the open row and rows that need the person never do (17.3).
      recede: t.id !== selected && !pending && (status === 'idle' || running || status === 'offline' || status === 'connecting' || status === 'reconnecting'),
      dim: t.id !== selected && running,
      folder: shortFolder(t.cwd, t.sshUser),
      kind: t.agent || 'claude',
      updatedAt: t.updatedAt ?? 0,
      settled: !!t.settledAt,
    }
  }
  const newest = (a, b) => b.updatedAt - a.updatedAt || (a.id < b.id ? -1 : 1)
  // The Conductor is a place of its own (appNav.js; Alex, 2026-12-11): its
  // chat is not a row; whether it needs the person marks the place.
  const conductorIds = new Set(threads.filter((t) => isConductor(t)).map((t) => t.id))
  const rowsAll = threads.map(toRow)
  const all = rowsAll.filter((r) => !conductorIds.has(r.id) && matches(r, q))
  const conductorNeedsYou = rowsAll.some((r) => conductorIds.has(r.id) && r.needsYou)
  return {
    // Alex, 2026-12-06 (T3 Code's sidebar): working chats go in a Working
    // shelf, so the list shows who is NOT working. The open chat stays in
    // the list while it works (no jump under the person), and a chat that
    // needs the person never hides in the shelf. A chat being deleted stays
    // in the list, muted, until it is gone.
    rows: all.filter((r) => !r.settled && !inWorking(r, selected)).sort(newest),
    working: all.filter((r) => !r.settled && inWorking(r, selected)).sort(newest),
    settled: all.filter((r) => r.settled).sort(newest),
    needsYou: all.filter((r) => r.needsYou).length + (conductorNeedsYou ? 1 : 0),
    conductorNeedsYou,
  }
}

/**
 * Whether a row goes in the Working shelf. A chat whose agent left work
 * running in the background (subagents, watchers, commands) is working too,
 * though its main turn is quiet (Alex, 2026-12-09).
 */
function inWorking(r, selected) {
  return (r.status === 'working' || r.status === 'setup' || r.status === 'background') && !r.needsYou && !r.deleting && r.id !== selected
}

/** "2m 14s", "1h 3m" for an elapsed time. */
export function elapsed(ms) {
  const s = Math.max(0, Math.floor(ms / 1000))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${s % 60}s`
  return `${Math.floor(m / 60)}h ${m % 60}m`
}
