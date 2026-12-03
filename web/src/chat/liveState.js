// The chat tabs of the production entry (live.js), as data: a tab's session
// for a thread, the open chat tabs remembered in this browser, and the threads
// offered under +. Pure, so it is tested in Node.

/** The chat tab's id for a thread: one tab per thread on a page. */
export const tabIdFor = (threadId) => `chat:${threadId}`

// A thread's machine is its verified identity key (node:…), which says
// nothing to a person; the name it was started on is kept when known.
const machineLabel = (thread, name) => name || (String(thread.machine || '').startsWith('node:') ? '' : thread.machine || '')

/** The session object of a chat tab for a thread (tabs.js). */
export function sessionFor(thread, machineName = '') {
  return {
    id: tabIdFor(thread.id),
    kind: 'chat',
    threadId: thread.id,
    name: thread.name || thread.title || 'Chat',
    host: machineLabel(thread, machineName) || 'chat',
    user: thread.sshUser || '',
  }
}

// The open chat tabs, in this browser.
const REMEMBER = 'papaya.chat.tabs.v1'

/** The remembered chat tabs: [{threadId, host}]. */
export function recallChatTabs(storage = globalThis.localStorage) {
  try {
    const v = JSON.parse(storage?.getItem(REMEMBER) ?? '[]')
    return Array.isArray(v) ? v.filter((e) => e && typeof e.threadId === 'string' && e.threadId) : []
  } catch {
    return []
  }
}

/** Remembers the chat tabs among tabs, in order. Returns what was written. */
export function rememberChatTabs(tabs, storage = globalThis.localStorage) {
  const entries = tabs.filter((t) => t?.kind === 'chat' && t.session?.threadId).map((t) => ({ threadId: t.session.threadId, host: t.session.host || '' }))
  try {
    storage?.setItem(REMEMBER, JSON.stringify(entries))
  } catch {
    // Private mode or a full quota: a reload then shows no chat tabs.
  }
  return entries
}

/** The threads to offer under +: the newest first, at most n. */
export function recentThreads(threads, n = 8) {
  return [...(threads ?? [])].filter((t) => !t.archivedAt).sort((a, b) => (b.updatedAt ?? 0) - (a.updatedAt ?? 0)).slice(0, n)
}

// The chat (or terminal) shown in the main area, in this browser.
const SELECTED = 'papaya.chat.selected.v1'

/** The thread id last shown, or ''. */
export function recallSelected(storage = globalThis.localStorage) {
  try {
    const v = storage?.getItem(SELECTED)
    return typeof v === 'string' ? v : ''
  } catch {
    return ''
  }
}

/** Remembers the thread shown ('' for none). */
export function rememberSelected(threadId, storage = globalThis.localStorage) {
  try {
    if (threadId) storage?.setItem(SELECTED, threadId)
    else storage?.removeItem?.(SELECTED)
  } catch {
    // Private mode or a full quota: a reload then shows no chat.
  }
}

// The machine name each chat was started on from this browser, until the hub
// names it on the thread itself (a thread carries its machine's identity key).
const MACHINES = 'papaya.chat.threadMachines.v1'

function readMachines(storage) {
  try {
    const v = JSON.parse(storage?.getItem(MACHINES) ?? '{}')
    return v && typeof v === 'object' && !Array.isArray(v) ? v : {}
  } catch {
    return {}
  }
}

/** Remembers the machine name a chat was started on. */
export function rememberThreadMachine(threadId, name, storage = globalThis.localStorage) {
  try {
    const all = readMachines(storage)
    all[threadId] = name
    storage?.setItem(MACHINES, JSON.stringify(all))
  } catch {
    // The name is then unknown, which shows nothing rather than a key.
  }
}

/**
 * The name a thread's machine goes by: the hub's when it sends one, the one
 * remembered here, or the machine field when it is a name; never an identity
 * key ('' then).
 */
export function machineNameOf(thread, storage = globalThis.localStorage) {
  if (!thread) return ''
  if (typeof thread.machineName === 'string' && thread.machineName) return thread.machineName
  const remembered = readMachines(storage)[thread.id]
  if (typeof remembered === 'string' && remembered) return remembered
  const m = String(thread.machine || '')
  return m && !m.startsWith('node:') ? m : ''
}
