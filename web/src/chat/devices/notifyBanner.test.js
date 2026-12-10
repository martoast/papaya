import { test } from 'node:test'
import assert from 'node:assert/strict'
import { bannerFor, dismissal, REMIND_EVERY, dismissKey, readDismissed, saveDismissed } from './notifyBanner.js'

const NOW = 1764655200000

test('a failed notification in the last day shows, until dismissed', () => {
  const s = { count: 1, lastFailure: { at: NOW - 3600_000, reason: "the phone's notification service refused it" } }
  const b = bannerFor(s, NOW)
  assert.equal(b.kind, 'failure')
  assert.match(b.text, /didn't reach you at \d\d:\d\d: the phone's notification service refused it/)
  assert.equal(bannerFor(s, NOW, dismissal(b, NOW)), null)
  assert.equal(bannerFor(s, NOW + 25 * 3600_000), null, 'older than a day')
})

test('no device with notifications on: a reminder, again a week after dismissing', () => {
  const s = { count: 0 }
  const b = bannerFor(s, NOW)
  assert.equal(b.kind, 'reminder')
  const d = dismissal(b, NOW)
  assert.equal(bannerFor(s, NOW + 3600_000, d), null)
  assert.equal(bannerFor(s, NOW + REMIND_EVERY + 1, d).kind, 'reminder')
})

test('notifications on and nothing failed, or no status: nothing', () => {
  assert.equal(bannerFor({ count: 2 }, NOW), null)
  assert.equal(bannerFor(null, NOW), null)
  assert.equal(bannerFor({ error: 'push_off' }, NOW), null)
})

test('dismissals are kept per person', () => {
  const mem = new Map()
  const storage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, v) }
  saveDismissed('alex@example.com', { remindAt: NOW }, storage)
  assert.deepEqual(readDismissed('alex@example.com', storage), { remindAt: NOW })
  assert.deepEqual(readDismissed('vel@example.com', storage), {}, 'another person on the same browser')
  assert.notEqual(dismissKey('a'), dismissKey('b'))
})
