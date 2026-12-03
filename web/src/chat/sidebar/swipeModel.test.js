import { test } from 'node:test'
import assert from 'node:assert/strict'
import { fullAt, dragState, release, ACTION_W } from './swipeModel.js'

test('a full swipe commits past max(actions + 44, 58% of the row)', () => {
  assert.equal(fullAt(390, 1), 0.58 * 390)
  assert.equal(fullAt(150, 1), ACTION_W + 44)
  assert.equal(release(-230, 390), 'commit')
  assert.equal(dragState(-230, 390).armed, true)
  assert.equal(dragState(-200, 390).armed, false)
})

test('the actions reveal past 42% of their width; a short drag closes', () => {
  assert.equal(release(-25, 390), 'open')
  assert.equal(release(-20, 390), 'closed')
  assert.equal(release(10, 390), 'closed')
  // Open: a drag back past most of it closes.
  assert.equal(release(-40, 390, 1, true), 'open')
  assert.equal(release(-30, 390, 1, true), 'closed')
  assert.deepEqual(dragState(40, 390), { offset: 0, armed: false })
})
