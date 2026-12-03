import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createAnnouncer, STILL_MS, CLEAR_MS } from './announce.js'
import { createManualClock } from '../fakes/manualClock.js'

function setup() {
  const clock = createManualClock()
  const regions = [{ textContent: '' }, { textContent: '' }]
  return { clock, regions, a: createAnnouncer({ regions, clock }) }
}
const said = (regions) => regions.map((r) => r.textContent)

test('the documented numbers: 250 ms still, cleared after 7 s', () => {
  assert.deepEqual([STILL_MS, CLEAR_MS], [250, 7000])
})

test('spoken at once when focus is still; regions alternate; cleared after 7 s', () => {
  const { clock, regions, a } = setup()
  a.announce('Sent')
  clock.advance(0)
  assert.deepEqual(said(regions), ['Sent', ''])
  a.announce('Sent', 'other')
  clock.advance(0)
  assert.deepEqual(said(regions), ['', 'Sent'], 'the same words again are spoken from the other region')
  clock.advance(CLEAR_MS)
  assert.deepEqual(said(regions), ['', ''])
})

test('waits until focus has been still for 250 ms', () => {
  const { clock, regions, a } = setup()
  a.focusMoved()
  a.announce('Stopping')
  clock.advance(200)
  assert.deepEqual(said(regions), ['', ''])
  a.focusMoved() // moved again
  clock.advance(200)
  assert.deepEqual(said(regions), ['', ''])
  clock.advance(60)
  assert.deepEqual(said(regions), ['Stopping', ''])
})

test('a newer message of the same kind replaces one still waiting', () => {
  const { clock, regions, a } = setup()
  a.focusMoved()
  a.announce('Reconnecting', 'connection')
  a.announce('Connected again', 'connection')
  clock.advance(STILL_MS)
  assert.deepEqual(said(regions), ['Connected again', ''])
})
