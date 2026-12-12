// What a chat's agent has running in the background (hub thread.background:
// background shell commands, Monitors watching something, subagents, and
// workflows: swarms of agents), in words. Pure, tested in Node.

/** @typedef {{id: string, kind: 'command'|'monitor'|'subagent'|'workflow', description?: string, command?: string, startedAt?: number, progress?: string, toolUses?: number, agents?: number, agentsDone?: number, agentsFailed?: number}} BackgroundTask */

/** The thread's background tasks (an array; [] for none or anything else). */
export function backgroundOf(t) {
  const b = t?.background
  return Array.isArray(b) ? b.filter((x) => x && typeof x.id === 'string') : []
}

const NOUN = { command: ['command', 'commands'], monitor: ['watcher', 'watchers'], subagent: ['subagent', 'subagents'], workflow: ['swarm', 'swarms'] }

/** One task's label: its description, else its command, else its kind. */
export function taskLabel(task) {
  const d = String(task.description || '').trim()
  if (d) return d
  const c = String(task.command || '').trim()
  if (c) return c.length > 80 ? `${c.slice(0, 79)}…` : c
  return task.kind === 'workflow' ? 'A swarm' : task.kind === 'subagent' ? 'A subagent' : task.kind === 'monitor' ? 'A watcher' : 'A command'
}

/** A swarm's agents in words: "3 agents running, 2 done, 1 didn't finish"; '' before any is known. */
export function swarmAgents(task) {
  const run = Number(task?.agents) || 0
  const done = Number(task?.agentsDone) || 0
  const failed = Number(task?.agentsFailed) || 0
  if (!run && !done && !failed) return ''
  const parts = []
  if (run) parts.push(`${run} ${run === 1 ? 'agent' : 'agents'} running`)
  if (done) parts.push(`${done} done`)
  if (failed) parts.push(`${failed} didn't finish`) // failed, stopped or skipped alike (Sol)
  return parts.join(', ')
}

/** "Watching" for a watcher, "Subagent" for a subagent, "Swarm" for a workflow, else "Running". */
export function taskVerb(task) {
  return task.kind === 'monitor' ? 'Watching' : task.kind === 'subagent' ? 'Subagent' : task.kind === 'workflow' ? 'Swarm' : 'Running'
}

/**
 * The one line for the whole list: "Running in the background · <label>"
 * for one task, "In the background: 2 commands and 1 watcher" for more.
 */
export function backgroundSummary(tasks) {
  if (!tasks.length) return ''
  if (tasks.length === 1) return `${taskVerb(tasks[0])} in the background · ${taskLabel(tasks[0])}`
  const counts = {}
  for (const t of tasks) counts[t.kind] = (counts[t.kind] || 0) + 1
  const parts = Object.keys(NOUN)
    .filter((k) => counts[k])
    .map((k) => `${counts[k]} ${NOUN[k][counts[k] === 1 ? 0 : 1]}`)
  const words = parts.length > 1 ? `${parts.slice(0, -1).join(', ')} and ${parts[parts.length - 1]}` : parts[0]
  return `In the background: ${words}`
}

/** "12s", "4m", "1h 5m" since start (ms). */
export function since(startedAt, now = Date.now()) {
  if (!Number.isFinite(startedAt) || startedAt <= 0) return ''
  const s = Math.max(0, Math.round((now - startedAt) / 1000))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  return `${Math.floor(m / 60)}h ${m % 60}m`
}
