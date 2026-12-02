import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createFadeMemory } from './fadeMemory.js'

test('a key is new once', () => {
  const m = createFadeMemory(10)
  assert.equal(m.firstTime('a:0'), true)
  assert.equal(m.firstTime('a:0'), false)
})

test('past the cap the oldest keys go, and recently touched ones stay', () => {
  const m = createFadeMemory(3)
  m.firstTime('a')
  m.firstTime('b')
  m.firstTime('c')
  m.firstTime('a') // touched again: newest now
  m.firstTime('d') // over the cap: b, the oldest, goes
  assert.equal(m.size, 3)
  assert.equal(m.has('b'), false)
  assert.equal(m.has('a'), true)
  // A retained message's block does not fade again.
  assert.equal(m.firstTime('a'), false)
})
