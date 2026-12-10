import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { goalPreset, withGoal } from './devGoal.js'
import { budgetText, goalOf } from './goal.js'
import { createStore } from '../store.js'

const fixture = JSON.parse(readFileSync(new URL('../fixtures/01-plain-answer.json', import.meta.url), 'utf8'))

test('presets read as the bar would show them', () => {
  const now = 10_000_000_000
  assert.deepEqual(budgetText(goalPreset('active', now), now), { text: '1h 12m of 4h', over: false })
  assert.deepEqual(budgetText(goalPreset('over', now), now), { text: '47m of 30m', over: true })
  assert.equal(budgetText(goalPreset('paused', now), now).text, '50m of 2h')
  assert.equal(goalPreset('met', now).state, 'met')
  assert.equal(goalPreset('none', now), null)
})

test('every copy of the thread carries the goal, and the fake hub applies changes', () => {
  const { fixture: f, respond } = withGoal(fixture, 'active')
  const store = createStore()
  for (const { frame } of f.frames) store.apply(frame)
  const id = 't_demo1'
  assert.equal(goalOf(store.selectThread(id))?.state, 'active')
  const frames = respond({ type: 'thread.set', threadId: id, clientId: 'c1', goal: { state: 'paused' } }, { lastSeq: () => 11 })
  assert.equal(frames.length, 1)
  assert.equal(frames[0].seq, 12)
  store.apply(frames[0])
  assert.equal(goalOf(store.selectThread(id))?.state, 'paused')
  store.apply(respond({ type: 'thread.set', threadId: id, clientId: 'c2', goal: { clear: true } }, { lastSeq: () => 12 })[0])
  assert.equal(goalOf(store.selectThread(id)), null)
  assert.equal(respond({ type: 'thread.set', threadId: id, clientId: 'c3', name: 'x' }, { lastSeq: () => 13 }), null)
})
