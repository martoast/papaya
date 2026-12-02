import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createDelayedStatus, SHOW_AFTER_MS, MIN_VISIBLE_MS } from './delayedStatus.js'
import { createManualClock } from '../fakes/manualClock.js'

function setup() {
  const clock = createManualClock()
  const changes = []
  const status = createDelayedStatus({ clock, onChange: (s) => changes.push(s) })
  return { clock, changes, status }
}

test('the documented numbers are 400 ms and 400 ms', () => {
  assert.equal(SHOW_AFTER_MS, 400)
  assert.equal(MIN_VISIBLE_MS, 400)
})

test('a status shows only once it has lasted 400 ms', () => {
  const { clock, changes, status } = setup()
  status.set('Reconnecting')
  clock.advance(399)
  assert.deepEqual(changes, [])
  assert.equal(status.shown, null)
  clock.advance(1)
  assert.deepEqual(changes, ['Reconnecting'])
  assert.equal(status.shown, 'Reconnecting')
})

test('a status that ends within 400 ms never shows', () => {
  const { clock, changes, status } = setup()
  status.set('Saving')
  clock.advance(300)
  status.set(null)
  clock.advance(5000)
  assert.deepEqual(changes, [])
})

test('a shown status stays at least 400 ms', () => {
  const { clock, changes, status } = setup()
  status.set('Syncing')
  clock.advance(400)
  clock.advance(50)
  status.set(null)
  clock.advance(349)
  assert.deepEqual(changes, ['Syncing'])
  clock.advance(1)
  assert.deepEqual(changes, ['Syncing', null])
})

test('a shown status that already lasted 400 ms hides at once', () => {
  const { clock, changes, status } = setup()
  status.set('Syncing')
  clock.advance(1000)
  status.set(null)
  assert.deepEqual(changes, ['Syncing', null])
})

test('an urgent status shows at once and still stays the minimum', () => {
  const { clock, changes, status } = setup()
  status.set('Needs approval', { urgent: true })
  assert.deepEqual(changes, ['Needs approval'])
  status.set(null)
  clock.advance(399)
  assert.equal(status.shown, 'Needs approval')
  clock.advance(1)
  assert.equal(status.shown, null)
})

test('an urgent status replaces a status still waiting to show', () => {
  const { clock, changes, status } = setup()
  status.set('Saving')
  clock.advance(100)
  status.set('Failed', { urgent: true })
  clock.advance(1000)
  assert.deepEqual(changes, ['Failed'])
})

test('a new status while one is shown replaces it at once, and a pending hide is cancelled', () => {
  const { clock, changes, status } = setup()
  status.set('Reconnecting')
  clock.advance(400)
  status.set(null)
  clock.advance(100)
  status.set('Saving')
  assert.deepEqual(changes, ['Reconnecting', 'Saving'])
  clock.advance(1000)
  assert.equal(status.shown, 'Saving')
})

test('setting the same status again changes nothing', () => {
  const { clock, changes, status } = setup()
  status.set('Saving')
  clock.advance(400)
  status.set('Saving')
  assert.deepEqual(changes, ['Saving'])
})

test('dispose cancels what is pending', () => {
  const { clock, changes, status } = setup()
  status.set('Saving')
  status.dispose()
  clock.advance(1000)
  assert.deepEqual(changes, [])
  assert.equal(clock.pending(), 0)
})
