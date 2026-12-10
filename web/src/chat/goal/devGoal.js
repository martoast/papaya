// Dev preview of goals: `?chat-fixture=<name>&chat-goal=<preset>` gives the
// fixture's thread a goal (active, paused, met, over; none gives it none) and
// lets the fake hub answer the page's thread.set goal as the hub would, so the
// bar's buttons and the editor can be tried (devFixture.js).

import { applyGoalChange } from './goal.js'

const TEXT = 'Make the deploy script rebuild only when the Dockerfile changed'
const DONE = 'deploy.sh skips the build on an unchanged tree, and the tests pass'
const MIN = 60000

/** The preset's goal, its times relative to now; null for none or an unknown name. */
export function goalPreset(name, now = Date.now()) {
  switch (name) {
    case 'active':
      return { text: TEXT, done: DONE, budgetMin: 240, state: 'active', setAt: now - 72 * MIN, setBy: 'you' }
    case 'paused':
      return { text: TEXT, done: DONE, budgetMin: 120, state: 'paused', setAt: now - 60 * MIN, pausedAt: now - 10 * MIN, setBy: 'you', note: 'paused when you stopped it' }
    case 'met':
      return { text: TEXT, done: DONE, state: 'met', setAt: now - 95 * MIN, metAt: now - 3 * MIN, setBy: 'Conductor', note: 'All 42 tests pass; deploy.sh skipped the build on an unchanged tree.' }
    case 'over':
      return { text: TEXT, budgetMin: 30, state: 'active', setAt: now - 47 * MIN, setBy: 'Conductor' }
    default:
      return null
  }
}

/**
 * The fixture with the preset's goal on every copy of its thread, and the
 * fake hub's answer to thread.set goal.
 * @returns {{fixture: object, respond: (command: object, hub: {lastSeq: (id: string) => number}) => object[]|null}}
 */
export function withGoal(fixture, name, now = Date.now()) {
  let goal = goalPreset(name, now)
  let thread = null
  const put = (t) => {
    if (!t?.id) return t
    const next = { ...t }
    if (goal) next.goal = goal
    thread = next
    return next
  }
  const frames = (fixture.frames ?? []).map((entry) => {
    const f = entry.frame
    if (f?.type === 'thread.snapshot' && f.thread) return { ...entry, frame: { ...f, thread: put(f.thread) } }
    if (f?.type === 'thread.event' && f.event?.kind === 'thread') return { ...entry, frame: { ...f, event: { ...f.event, payload: put(f.event.payload) } } }
    return entry
  })
  const respond = (command, hub) => {
    if (command?.type !== 'thread.set' || !command.goal || !thread || command.threadId !== thread.id) return null
    goal = applyGoalChange(goal, command.goal, Date.now())
    const { goal: _old, ...rest } = thread
    thread = goal ? { ...rest, goal } : rest
    return [{ type: 'thread.event', threadId: thread.id, seq: hub.lastSeq(thread.id) + 1, event: { kind: 'thread', payload: thread } }]
  }
  return { fixture: { ...fixture, frames }, respond }
}
