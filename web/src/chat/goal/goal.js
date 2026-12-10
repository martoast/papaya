// A chat's goal (hub thread.goal), in words, and the thread.set bodies that
// change it. Pure, tested in Node (goal.test.js).
//
// thread.goal: absent/null for none, else
//   {text, done?, budgetMin?, state: 'active'|'paused'|'met', setAt, setBy?,
//    metAt?, pausedAt?, note?}
// The page changes it with {type: 'thread.set', threadId, goal: {...}}: a new
// text starts a new goal; `state` alone pauses, resumes or marks it met;
// `clear: true` removes it.

/** @typedef {{text: string, done?: string, budgetMin?: number, state: 'active'|'paused'|'met', setAt: number, setBy?: string, metAt?: number, pausedAt?: number, note?: string}} Goal */

export const GOAL_MAX = 300
export const DONE_MAX = 500

/** The budgets the editor offers: [minutes, label]; 0 is none. */
export const BUDGETS = Object.freeze([
  [0, 'No budget'],
  [30, '30 min'],
  [60, '1 h'],
  [120, '2 h'],
  [240, '4 h'],
  [480, '8 h'],
  [1440, '24 h'],
])

const STATES = new Set(['active', 'paused', 'met'])

/** The thread's goal, or null when it has none (or what it has is not one). */
export function goalOf(thread) {
  const g = thread?.goal
  if (!g || typeof g !== 'object' || typeof g.text !== 'string' || !g.text.trim()) return null
  return STATES.has(g.state) ? g : { ...g, state: 'active' }
}

/** The state chip's words. */
export function stateWord(state) {
  return state === 'paused' ? 'Paused' : state === 'met' ? 'Met ✓' : 'Active'
}

/** A duration as the goal bar says it: "0m", "45m", "1h 12m", "4h". */
export function duration(ms) {
  const m = Math.max(0, Math.floor((Number(ms) || 0) / 60000))
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  return m % 60 ? `${h}h ${m % 60}m` : `${h}h`
}

/** The goal's budget in minutes (0: none). */
export function budgetOf(goal) {
  const b = Number(goal?.budgetMin)
  return Number.isFinite(b) && b > 0 ? b : 0
}

/**
 * Time spent on the goal since it was set: it stops at pausedAt while paused
 * and at metAt once met.
 */
export function elapsedMs(goal, now = Date.now()) {
  const setAt = Number(goal?.setAt) || 0
  if (!setAt) return 0
  let end = now
  if (goal.state === 'paused' && Number(goal.pausedAt) > 0) end = Number(goal.pausedAt)
  else if (goal.state === 'met' && Number(goal.metAt) > 0) end = Number(goal.metAt)
  return Math.max(0, end - setAt)
}

/**
 * The time against the budget: {text: "1h 12m of 4h", over}, or null when the
 * goal has no budget.
 */
export function budgetText(goal, now = Date.now()) {
  const budget = budgetOf(goal)
  if (!budget) return null
  const spent = elapsedMs(goal, now)
  return { text: `${duration(spent)} of ${duration(budget * 60000)}`, over: spent > budget * 60000 }
}

/** Who set it, in words ("Set by you", "Set by the Conductor"), or ''. */
export function setByText(goal) {
  if (goal?.setBy === 'Conductor') return 'Set by the Conductor'
  if (goal?.setBy === 'you') return 'Set by you'
  return ''
}

/** The header menu's label for the goal entry. */
export function goalMenuLabel(goal) {
  if (!goal) return 'Set a goal'
  return goal.state === 'met' ? 'Set a new goal' : 'Edit goal'
}

/**
 * Checks the editor's fields. Returns {ok: true, value: {text, done, budgetMin}}
 * (trimmed) or {ok: false, error}.
 */
export function validateGoal({ text = '', done = '', budgetMin = 0 } = {}) {
  const t = String(text ?? '').trim()
  const d = String(done ?? '').trim()
  const b = Number(budgetMin) || 0
  if (!t) return { ok: false, error: 'Say what the goal is.' }
  if (t.length > GOAL_MAX) return { ok: false, error: `The goal is at most ${GOAL_MAX} characters.` }
  if (d.length > DONE_MAX) return { ok: false, error: `"Done when" is at most ${DONE_MAX} characters.` }
  if (!BUDGETS.some(([m]) => m === b)) return { ok: false, error: 'Pick a budget from the list.' }
  return { ok: true, value: { text: t, done: d, budgetMin: b } }
}

/** The thread.set command for a goal change (the socket adds the clientId). */
export function goalCommand(threadId, goal) {
  return { type: 'thread.set', threadId, goal }
}

/**
 * The goal part of thread.set for what the editor saved. Without a goal (or
 * with a met one, or a changed text) it starts a new goal: {text, done,
 * budgetMin}. Otherwise only what changed, so the goal keeps its start; null
 * when nothing changed.
 */
export function goalEdit(prev, value) {
  if (!prev || prev.state === 'met' || prev.text !== value.text) return { text: value.text, done: value.done, budgetMin: value.budgetMin }
  const change = {}
  if ((prev.done || '') !== value.done) change.done = value.done
  if (budgetOf(prev) !== value.budgetMin) change.budgetMin = value.budgetMin
  return Object.keys(change).length ? change : null
}

/** The goal part of thread.set for a button in the bar. */
export const goalAction = {
  pause: () => ({ state: 'paused' }),
  resume: () => ({ state: 'active' }),
  met: () => ({ state: 'met' }),
  clear: () => ({ clear: true }),
}

/**
 * What the hub does with a goal change, as the dev fixture's fake hub plays
 * it (devFixture.js &chat-goal=). Returns the next goal, or null for none.
 * @param {Goal|null} prev
 * @param {object} change  thread.set's goal
 * @param {number} now
 */
export function applyGoalChange(prev, change, now = Date.now()) {
  if (!change || change.clear) return null
  if (typeof change.text === 'string' && change.text.trim() && change.text !== prev?.text) {
    return {
      text: change.text,
      ...(change.done ? { done: change.done } : {}),
      ...(change.budgetMin ? { budgetMin: change.budgetMin } : {}),
      state: 'active',
      setAt: now,
      setBy: 'you',
    }
  }
  if (!prev) return null
  const next = { ...prev }
  if (typeof change.done === 'string') {
    if (change.done) next.done = change.done
    else delete next.done
  }
  if (typeof change.budgetMin === 'number') {
    if (change.budgetMin > 0) next.budgetMin = change.budgetMin
    else delete next.budgetMin
  }
  if (STATES.has(change.state) && change.state !== prev.state) {
    next.state = change.state
    delete next.note
    delete next.pausedAt
    delete next.metAt
    if (change.state === 'paused') next.pausedAt = now
    if (change.state === 'met') next.metAt = now
  }
  return next
}
