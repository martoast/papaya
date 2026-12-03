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
