import { test } from 'node:test'
import assert from 'node:assert/strict'
import { atEnd, spacerFor, shouldPinTurn, FOLLOW_SLACK_PX, TURN_TOP_PX, JUMP_DELAY_MS } from './scroll.js'

test('the documented numbers: 48 px follow slack, 24 px turn top, 150 ms jump delay', () => {
  assert.deepEqual([FOLLOW_SLACK_PX, TURN_TOP_PX, JUMP_DELAY_MS], [48, 24, 150])
})

test('within 48 px of the end counts as following', () => {
  assert.equal(atEnd({ scrollTop: 952, scrollHeight: 2000, clientHeight: 1000 }), true)
  assert.equal(atEnd({ scrollTop: 951, scrollHeight: 2000, clientHeight: 1000 }), false)
  assert.equal(atEnd({ scrollTop: 0, scrollHeight: 500, clientHeight: 1000 }), true)
})

test('the spacer lets a new turn sit 24 px from the top, then shrinks to zero', () => {
  assert.equal(spacerFor(800, 100), 676)
  assert.equal(spacerFor(800, 776), 0)
  assert.equal(spacerFor(800, 5000), 0)
})

test('short conversations stay bottom-anchored until already overflowing', () => {
  assert.equal(shouldPinTurn(false, true), false)
  assert.equal(shouldPinTurn(false, false), false)
  assert.equal(shouldPinTurn(true, false), false)
  assert.equal(shouldPinTurn(true, true), true)
})
