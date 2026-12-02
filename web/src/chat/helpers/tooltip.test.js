import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createTipTimer, OPEN_DELAY_MS, WARM_WINDOW_MS } from './tooltip.js'
import { createManualClock } from '../fakes/manualClock.js'

function setup() {
  const clock = createManualClock()
  const log = []
  const t = createTipTimer({ clock, show: (x) => log.push(`show ${x}`), hide: () => log.push('hide') })
  return { clock, log, t }
}

test('the documented numbers are 600 ms and 400 ms', () => {
  assert.deepEqual([OPEN_DELAY_MS, WARM_WINDOW_MS], [600, 400])
})

test('a tooltip opens after 600 ms, not before', () => {
  const { clock, log, t } = setup()
  t.enter('a')
  clock.advance(599)
  assert.deepEqual(log, [])
  clock.advance(1)
  assert.deepEqual(log, ['show a'])
})

test('leaving before 600 ms shows nothing', () => {
  const { clock, log, t } = setup()
  t.enter('a')
  clock.advance(300)
  t.leave()
  clock.advance(1000)
  assert.deepEqual(log, [])
})

test('within 400 ms of a close, the next opens at once; after that it waits again', () => {
  const { clock, log, t } = setup()
  t.enter('a')
  clock.advance(600)
  t.leave()
  clock.advance(399)
  t.enter('b')
  assert.deepEqual(log, ['show a', 'hide', 'show b'])
  t.leave()
  clock.advance(400)
  t.enter('c')
  assert.equal(log.at(-1), 'hide')
  clock.advance(600)
  assert.equal(log.at(-1), 'show c')
})

test('moving from one open tip straight to another switches at once', () => {
  const { clock, log, t } = setup()
  t.enter('a')
  clock.advance(600)
  t.enter('b')
  assert.deepEqual(log, ['show a', 'hide', 'show b'])
})
