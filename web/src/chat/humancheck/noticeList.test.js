import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createManualClock } from '../fakes/manualClock.js'
import { createNoticeList } from './noticeList.js'

const flush = () => new Promise((resolve) => setImmediate(resolve))

function fixture() {
  const doc = new EventTarget()
  doc.visibilityState = 'visible'
  const clock = createManualClock()
  const calls = []
  const request = (_, { signal }) => new Promise((resolve) => calls.push({
    signal, answer: (list, status = 200) => resolve({ ok: status === 200, status, json: async () => list }),
  }))
  const feed = createNoticeList({ doc, clock, request })
  const show = (visible) => {
    doc.visibilityState = visible ? 'visible' : 'hidden'
    doc.dispatchEvent(new Event('visibilitychange'))
  }
  return { feed, clock, calls, show }
}

test('four views share one request and one timer until the last view leaves', async () => {
  const { feed, clock, calls } = fixture()
  const seen = []
  const leave = Array.from({ length: 4 }, (_, i) => feed.subscribe((v) => { seen[i] = v }))
  assert.equal(calls.length, 0)
  feed.identity(true)
  clock.advance(8000)
  assert.equal(calls.length, 1)
  calls[0].answer(['first'])
  await flush()
  assert.deepEqual(seen, Array(4).fill(['first']))
  leave.slice(0, 3).forEach((off) => off())
  clock.advance(4000)
  assert.equal(calls.length, 2)
  leave[3]()
  assert.ok(calls[1].signal.aborted)
  calls[1].answer(['stale'])
  await flush()
  assert.equal(clock.pending(), 0)
  let latest
  const off = feed.subscribe((v) => { latest = v })
  assert.deepEqual(latest, [])
  assert.equal(calls.length, 3)
  off()
})

test('visibility, reconnect and reauthorization invalidate late replies', async () => {
  const { feed, clock, calls, show } = fixture()
  let latest
  feed.identity(true)
  const off = feed.subscribe((v) => { latest = v })
  show(false)
  assert.ok(calls[0].signal.aborted)
  clock.advance(20000)
  assert.equal(calls.length, 1)
  show(true)
  calls[1].answer(['current'])
  await flush()
  assert.deepEqual(latest, ['current'])
  feed.identity(true)
  assert.deepEqual(latest, [])
  feed.identity(false)
  calls[0].answer(['late'])
  calls[2].answer(['previous'])
  await flush()
  clock.advance(20000)
  assert.deepEqual(latest, [])
  assert.equal(calls.length, 3)
  feed.identity(true)
  calls[3].answer(['new'])
  await flush()
  assert.deepEqual(latest, ['new'])
  clock.advance(4000)
  calls[4].answer([], 403)
  await flush()
  assert.deepEqual(latest, [])
  off()
  assert.equal(clock.pending(), 0)
})
