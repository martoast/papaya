// The sidebar's rows from the shell (04 4.1, 14.5). Pure, tested in Node.
//
// - Agents first: named threads, pinned order then name.
// - Tasks below, grouped by machine in the machines' order, newest activity
//   first. Settled tasks are hidden behind one "show settled" row.
// - One status per row, highest priority first: needs approval, needs an
//   answer, failed, limited (with its reset time), working, unread result,
//   idle. A row that needs the person is never receded and says so in words
//   as well as colour; a working row or a read idle row recedes.
// - A thread on an offline machine is marked offline.

import { threadMachineName } from '../machineName.js'

export const STATUS = {
  approval: { rank: 0, label: 'Needs approval', needsYou: true },
  answer: { rank: 1, label: 'Needs an answer', needsYou: true },
  failed: { rank: 2, label: 'Failed', needsYou: true },
  limited: { rank: 3, label: 'Usage limit', needsYou: false },
  working: { rank: 4, label: 'Working', needsYou: false },
  unread: { rank: 5, label: 'New result', needsYou: false },
  idle: { rank: 6, label: 'Idle', needsYou: false },
}

const WORKING = new Set(['starting', 'running', 'stopping'])

/** The one status a row shows. */
export function rowStatus(thread, unread = false) {
  if (thread.status === 'waiting' && thread.pendingKind === 'question') return 'answer'
  if (thread.status === 'waiting') return 'approval'
  if (thread.status === 'failed') return 'failed'
  if (thread.status === 'limited') return 'limited'
  if (WORKING.has(thread.status)) return 'working'
  return unread ? 'unread' : 'idle'
}

const clock = (ms) => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })

/** The row's words for its status ("Usage limit · resets at 14:30"). */
export function statusLabel(status, thread) {
  if (status === 'limited' && thread.limitResetAt) return `Usage limit · resets at ${clock(thread.limitResetAt)}`
  return STATUS[status].label
}

/** A working row, or an idle one already read, recedes to 70% (14.5). */
export const recedes = (status) => status === 'working' || status === 'idle'

function row(t, { isUnread, offlineMachines }) {
  const status = rowStatus(t, isUnread(t))
  return {
    id: t.id,
    name: t.name || '',
    title: t.title || (t.name ? '' : 'New thread'),
    machine: threadMachineName(t),
    status,
    label: statusLabel(status, t),
    needsYou: STATUS[status].needsYou,
    recede: recedes(status),
    lastLine: t.lastLine || '',
    offline: t.offline === true || offlineMachines.has(t.machine),
    updatedAt: t.updatedAt ?? 0,
  }
}

/**
 * @param {{threads: object[], machines: object[]}} shell
 * @param {{showSettled?: boolean, isUnread?: (t: object) => boolean}} [o]
 */
export function buildSidebar(shell, { showSettled = false, isUnread = () => false } = {}) {
  const threads = Array.isArray(shell?.threads) ? shell.threads : []
  const machines = Array.isArray(shell?.machines) ? shell.machines : []
  const offlineMachines = new Set(machines.filter((m) => m.online === false).map((m) => m.name))
  const ctx = { isUnread, offlineMachines }

  const agents = threads
    .filter((t) => t.name && !t.archivedAt)
    .sort((a, b) => (a.pinnedAt ?? Infinity) - (b.pinnedAt ?? Infinity) || a.name.localeCompare(b.name))
    .map((t) => row(t, ctx))

  const tasks = threads.filter((t) => !t.name && !t.archivedAt)
  const settled = tasks.filter((t) => t.settledAt)
  const shown = showSettled ? tasks : tasks.filter((t) => !t.settledAt)
  const order = machines.map((m) => m.name)
  for (const t of shown) if (t.machine && !order.includes(t.machine)) order.push(t.machine)
  const groups = order
    .map((name) => ({
      machine: name,
      // The heading: the machine's name, never its key.
      label: threadMachineName(shown.find((t) => t.machine === name)) || (/^(node|ssh):/.test(name) ? 'A machine' : name),
      online: !offlineMachines.has(name),
      rows: shown
        .filter((t) => t.machine === name)
        .sort((a, b) => (b.updatedAt ?? 0) - (a.updatedAt ?? 0))
        .map((t) => row(t, ctx)),
    }))
    .filter((g) => g.rows.length)

  return { agents, groups, settledCount: settled.length }
}
