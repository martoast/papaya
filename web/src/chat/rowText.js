// The words of the minimal timeline: what kind of row an item is, and one
// short line saying what it holds. Pure functions over the item shapes in
// internal/agent/types.go, so the view stays a thin layer and this is tested
// in Node. Every result is plain text; nothing here is ever treated as HTML.

const LABELS = {
  user_message: 'You',
  assistant_message: 'Assistant',
  reasoning: 'Thinking',
  command: 'Command',
  file_change: 'Edit',
  file_read: 'Read',
  search: 'Search',
  web: 'Web',
  tool: 'Tool',
  todo_list: 'Todo',
  plan: 'Plan',
  subagent: 'Subagent',
  approval: 'Approval',
  question: 'Question',
  notice: 'Notice',
  error: 'Error',
  compaction: 'Compaction',
  checkpoint: 'Checkpoint',
  interrupt: 'Stop',
}

const str = (v) => (typeof v === 'string' ? v : '')
const num = (v) => (Number.isFinite(v) ? v : 0)
const tokens = (n) => `${Math.round(num(n) / 1000)}k`
const firstLine = (text) => str(text).split('\n').find((line) => line.trim()) ?? ''

/**
 * How an agent that sent a message is named: an agent on a linked Papaya
 * (another person's hub) as name@hub, so it is never taken for one of yours.
 * @param {{name?: string, hub?: string}} sender
 * @returns {string}
 */
export function senderName(sender) {
  const name = str(sender?.name)
  const hub = str(sender?.hub)
  if (!name) return ''
  return hub ? `${name}@${hub}` : name
}

/**
 * Names the kind of row: "You", "Assistant", "From Atlas" for a message from
 * another agent, and so on. Unknown types show their raw name.
 * @param {{type: string, payload?: object}} entry
 * @returns {string}
 */
export function typeLabel(entry) {
  const sender = entry.payload?.sender
  if (entry.type === 'user_message' && sender?.kind === 'agent') return `From ${senderName(sender) || 'an agent'}`
  if (entry.type === 'user_message' && sender?.kind === 'system') return 'Papaya'
  return LABELS[entry.type] ?? str(entry.type)
}

/**
 * The text of a row. User, assistant and thinking text is returned whole; the
 * other types get one line.
 * @param {{type: string, payload?: object, status?: string}} entry
 * @returns {string}
 */
export function rowText(entry) {
  const p = entry.payload && typeof entry.payload === 'object' ? entry.payload : {}
  switch (entry.type) {
    case 'user_message':
    case 'assistant_message':
    case 'reasoning':
    case 'notice':
      return str(p.text)
    case 'command':
      return str(p.input)
    case 'file_change':
      return `${str(p.kind)} ${str(p.path)} +${num(p.additions)} −${num(p.deletions)}`.trim()
    case 'file_read':
      return p.range ? `${str(p.path)} ${str(p.range)}` : str(p.path)
    case 'search':
      return `${str(p.tool)} ${str(p.pattern)}`.trim()
    case 'web':
      return str(p.query) || str(p.url)
    case 'tool':
      return p.server ? `${str(p.server)}: ${str(p.name)}` : str(p.name)
    case 'todo_list': {
      const steps = Array.isArray(p.steps) ? p.steps : []
      return `${steps.filter((s) => s?.status === 'completed').length} of ${steps.length} done`
    }
    case 'plan':
      return firstLine(p.markdown)
    case 'subagent':
      return str(p.name) || firstLine(p.prompt)
    case 'approval':
      return str(p.title)
    case 'question':
      return Array.isArray(p.questions) ? str(p.questions[0]?.question) : ''
    case 'error': {
      const r = p.retry
      return r && Number.isFinite(r.attempt) ? `${str(p.message)} (attempt ${r.attempt}${r.max ? ` of ${r.max}` : ''})` : str(p.message)
    }
    case 'compaction':
      return p.beforeTokens ? `Context compacted ${tokens(p.beforeTokens)} → ${tokens(p.afterTokens)} tokens` : 'Context compacted'
    case 'checkpoint': {
      const files = Array.isArray(p.files) ? p.files : []
      const add = files.reduce((n, f) => n + num(f?.additions), 0)
      const del = files.reduce((n, f) => n + num(f?.deletions), 0)
      return `${files.length} file${files.length === 1 ? '' : 's'} changed +${add} −${del}`
    }
    case 'interrupt':
      return interruptText(entry)
    default:
      return ''
  }
}

/**
 * The words of a stop's item, from its status (the hub's interrupt item):
 * - a plain Stop is written completed when it is ASKED for: "Stop requested".
 *   Whether the agent stopped is the run's to say (its end folds the turn as
 *   "You stopped after …"); a slow or ignored stop must not read as done;
 * - a Force stop is running until its process ends (completed: done, "Force
 *   stopped"), or failed when that process had already ended (a notice beside
 *   it says so). The process may also not confirm in time: the item stays
 *   running and a notice says so.
 * An item without a status (an older log) goes by `done`.
 * @param {{status?: string, payload?: any}} entry
 * @param {{who?: boolean, owner?: string}} [opts] who: say who asked when it was not
 *   the thread's owner ("Stop requested by …")
 * @returns {string}
 */
export function interruptText(entry, { who = false, owner = '' } = {}) {
  const p = entry?.payload ?? {}
  const by = str(p.by)
  const other = who && by && by !== 'owner' && by !== 'you' && by !== owner
  if (!entry?.status) {
    // An older log: done meant the stop took effect.
    if (!p.done) return 'Stopping…'
    if (p.forced) return 'Force stopped'
    return other ? `Stopped by ${by}` : who ? 'You stopped' : 'Stopped'
  }
  if (entry.status === 'failed') return p.forced ? 'Force stop not needed: the process had already ended' : 'Stop did not take effect'
  if (p.forced) return entry.status === 'completed' ? 'Force stopped' : 'Force stopping…'
  return other ? `Stop requested by ${by}` : 'Stop requested'
}

/**
 * Reports whether a row shows its text whole (wrapped) rather than one line.
 * @param {{type: string}} entry
 * @returns {boolean}
 */
export function showsFullText(entry) {
  return entry.type === 'user_message' || entry.type === 'assistant_message' || entry.type === 'reasoning'
}

/**
 * The thread's name: the agent's name, else its generated title.
 * @param {{name?: string, title?: string}|null} thread
 * @returns {string}
 */
export function threadTitle(thread) {
  return str(thread?.name) || str(thread?.title) || 'New thread'
}

const PHASES = {
  preparing: 'Preparing machine',
  launching: 'Launching',
  tools: 'Loading tools',
  connecting: 'Connecting',
}

/**
 * The thread's status in words: the state, from real signals only.
 * @param {{status?: string, phase?: string, pendingKind?: string, agent?: string, offline?: boolean}|null} thread
 * @returns {string}
 */
export function statusLabel(thread) {
  if (!thread) return ''
  let text
  switch (thread.status) {
    case 'starting': {
      const phase = PHASES[thread.phase] ?? 'Starting'
      text = thread.phase === 'launching' && thread.agent === 'claude' ? 'Launching Claude' : phase
      break
    }
    case 'running':
      text = 'Working'
      break
    case 'waiting':
      text = thread.pendingKind === 'question' ? 'Needs an answer' : thread.pendingKind === 'approval' ? 'Needs approval' : 'Waiting'
      break
    case 'stopping':
      text = 'Stopping…'
      break
    case 'failed':
      text = 'Failed'
      break
    case 'limited':
      text = 'Usage limit reached'
      break
    case 'stopped':
      text = 'Stopped'
      break
    case 'idle':
      text = 'Idle'
      break
    default:
      text = str(thread.status)
  }
  return thread.offline ? `${text} · machine offline` : text
}
