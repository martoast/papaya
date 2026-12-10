import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  goalOf,
  stateWord,
  duration,
  elapsedMs,
  budgetText,
  setByText,
  goalMenuLabel,
  validateGoal,
  goalCommand,
  goalEdit,
  goalAction,
  applyGoalChange,
  GOAL_MAX,
  DONE_MAX,
} from './goal.js'

const H = 3600000
const M = 60000

test('goalOf reads thread.goal and nothing else', () => {
  assert.equal(goalOf(null), null)
  assert.equal(goalOf({}), null)
  assert.equal(goalOf({ goal: null }), null)
  assert.equal(goalOf({ goal: { text: '  ', state: 'active' } }), null)
  assert.equal(goalOf({ goal: { text: 'Ship it', state: 'paused' } }).state, 'paused')
  assert.equal(goalOf({ goal: { text: 'Ship it', state: 'odd' } }).state, 'active')
})

test('state and setter in words', () => {
  assert.equal(stateWord('active'), 'Active')
  assert.equal(stateWord('paused'), 'Paused')
  assert.equal(stateWord('met'), 'Met ✓')
  assert.equal(setByText({ setBy: 'you' }), 'Set by you')
  assert.equal(setByText({ setBy: 'Conductor' }), 'Set by the Conductor')
  assert.equal(setByText({}), '')
  assert.equal(goalMenuLabel(null), 'Set a goal')
  assert.equal(goalMenuLabel({ state: 'active' }), 'Edit goal')
  assert.equal(goalMenuLabel({ state: 'met' }), 'Set a new goal')
})

test('durations', () => {
  assert.equal(duration(0), '0m')
  assert.equal(duration(59 * 1000), '0m')
  assert.equal(duration(45 * M), '45m')
  assert.equal(duration(H + 12 * M), '1h 12m')
  assert.equal(duration(4 * H), '4h')
  assert.equal(duration(-5), '0m')
})

test('elapsed stops at pausedAt while paused and at metAt once met', () => {
  const setAt = 1_000_000
  assert.equal(elapsedMs({ setAt, state: 'active' }, setAt + 5 * M), 5 * M)
  assert.equal(elapsedMs({ setAt, state: 'paused', pausedAt: setAt + 2 * M }, setAt + 50 * M), 2 * M)
  assert.equal(elapsedMs({ setAt, state: 'paused' }, setAt + 3 * M), 3 * M)
  assert.equal(elapsedMs({ setAt, state: 'met', metAt: setAt + 7 * M }, setAt + 50 * M), 7 * M)
  assert.equal(elapsedMs({ state: 'active' }, 5), 0)
  assert.equal(elapsedMs({ setAt, state: 'active' }, setAt - 10), 0)
})

test('budget text, and over budget', () => {
  const setAt = 1_000_000
  assert.equal(budgetText({ setAt, state: 'active' }, setAt + H), null)
  assert.equal(budgetText({ setAt, state: 'active', budgetMin: 0 }, setAt + H), null)
  assert.deepEqual(budgetText({ setAt, state: 'active', budgetMin: 240 }, setAt + H + 12 * M), { text: '1h 12m of 4h', over: false })
  assert.deepEqual(budgetText({ setAt, state: 'active', budgetMin: 30 }, setAt + 31 * M), { text: '31m of 30m', over: true })
  assert.deepEqual(budgetText({ setAt, state: 'paused', pausedAt: setAt + 10 * M, budgetMin: 30 }, setAt + 5 * H), { text: '10m of 30m', over: false })
})

test('validation trims and checks lengths and budgets', () => {
  assert.deepEqual(validateGoal({ text: '  Ship v2  ', done: ' tests pass ', budgetMin: 60 }), { ok: true, value: { text: 'Ship v2', done: 'tests pass', budgetMin: 60 } })
  assert.equal(validateGoal({ text: '   ' }).ok, false)
  assert.equal(validateGoal({ text: 'x'.repeat(GOAL_MAX) }).ok, true)
  assert.equal(validateGoal({ text: 'x'.repeat(GOAL_MAX + 1) }).ok, false)
  assert.equal(validateGoal({ text: 'x', done: 'y'.repeat(DONE_MAX + 1) }).ok, false)
  assert.equal(validateGoal({ text: 'x', budgetMin: 45 }).ok, false)
  assert.deepEqual(validateGoal({ text: 'x', budgetMin: '240' }).value, { text: 'x', done: '', budgetMin: 240 })
})

test('thread.set bodies', () => {
  assert.deepEqual(goalCommand('t1', goalAction.pause()), { type: 'thread.set', threadId: 't1', goal: { state: 'paused' } })
  assert.deepEqual(goalAction.resume(), { state: 'active' })
  assert.deepEqual(goalAction.met(), { state: 'met' })
  assert.deepEqual(goalAction.clear(), { clear: true })
  const value = { text: 'Ship v2', done: 'tests pass', budgetMin: 60 }
  // No goal, a met one or a new text: a new goal.
  assert.deepEqual(goalEdit(null, value), value)
  assert.deepEqual(goalEdit({ text: 'Ship v2', state: 'met' }, value), value)
  assert.deepEqual(goalEdit({ text: 'Ship v1', state: 'active' }, value), value)
  // The same text: only what changed, so the goal keeps its start.
  const prev = { text: 'Ship v2', done: 'tests pass', budgetMin: 60, state: 'paused', setAt: 1 }
  assert.equal(goalEdit(prev, value), null)
  assert.deepEqual(goalEdit(prev, { ...value, done: '' }), { done: '' })
  assert.deepEqual(goalEdit(prev, { ...value, budgetMin: 0 }), { budgetMin: 0 })
})

test('the fake hub applies changes as the contract says', () => {
  const g = applyGoalChange(null, { text: 'Ship', done: 'green', budgetMin: 60 }, 100)
  assert.deepEqual(g, { text: 'Ship', done: 'green', budgetMin: 60, state: 'active', setAt: 100, setBy: 'you' })
  const p = applyGoalChange(g, { state: 'paused' }, 200)
  assert.equal(p.state, 'paused')
  assert.equal(p.pausedAt, 200)
  const r = applyGoalChange({ ...p, note: 'paused when you stopped it' }, { state: 'active' }, 300)
  assert.equal(r.state, 'active')
  assert.equal(r.pausedAt, undefined)
  assert.equal(r.note, undefined)
  assert.equal(applyGoalChange(r, { state: 'met' }, 400).metAt, 400)
  assert.equal(applyGoalChange(r, { done: '' }, 400).done, undefined)
  assert.equal(applyGoalChange(r, { clear: true }), null)
  assert.equal(applyGoalChange(null, { state: 'paused' }), null)
})
