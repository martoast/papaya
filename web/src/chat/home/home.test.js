import { test } from 'node:test'
import assert from 'node:assert/strict'
import { cleanHome, factsLine, greeting, heldThreads, liveRequests, visibleNeeds, movingWords, createHomeApi, NEEDS_SHOWN } from './home.js'

test('greeting follows the local hour', () => {
  const at = (h) => new Date(2026, 11, 10, h, 0)
  assert.equal(greeting(at(3)), 'Still up')
  assert.equal(greeting(at(8)), 'Good morning')
  assert.equal(greeting(at(13)), 'Good afternoon')
  assert.equal(greeting(at(21)), 'Good evening')
})

test('cleanHome keeps the hub order and drops malformed rows', () => {
  const h = cleanHome({
    at: 5,
    conductorId: 'c1',
    brief: { text: '  hello  ', at: 4 },
    needs: [
      { id: 'request:r1', kind: 'question', chatId: 't1', at: 9, options: [] },
      { id: 'decision:2', kind: 'decision', at: 1, options: [{ label: 'Yes' }] },
      { kind: 'bad' },
    ],
    moving: [{ chatId: 't2', name: 'builder', state: 'working', goal: 'green', at: 3 }, { name: 'no id' }],
    stuck: [{ chatId: 't3', name: 'x', what: 'failed', at: 2 }, { chatId: 't4' }],
    done: [{ kind: 'goal', title: 'shipped', at: 1 }, { kind: 'goal' }],
  })
  assert.deepEqual(h.needs.map((n) => n.id), ['request:r1', 'decision:2'], 'ranked by the hub, not re-sorted')
  assert.equal(h.brief.text, 'hello')
  assert.equal(h.moving.length, 1)
  assert.equal(h.stuck.length, 1)
  assert.equal(h.done.length, 1)
  assert.equal(cleanHome(null).brief, null)
  assert.deepEqual(cleanHome({ brief: { text: '   ' } }).brief, null)
})

test('factsLine says what needs you and what is going on', () => {
  const h = (n, m, s, d) => ({ needs: Array(n).fill({}), moving: Array(m).fill({}), stuck: Array(s).fill({}), done: Array(d).fill({}) })
  assert.equal(factsLine(h(0, 0, 0, 0)), 'Nothing needs you right now.')
  assert.equal(factsLine(h(1, 0, 0, 0)), '1 thing needs you')
  assert.equal(factsLine(h(2, 3, 1, 4)), '2 things need you · 3 chats moving · 1 stuck · 4 done today')
  assert.equal(factsLine(h(0, 1, 0, 0)), 'Nothing needs you · 1 chat moving')
})

test('only the request cards Home renders, with that very request pending, are live', () => {
  const needs = cleanHome({
    needs: [
      ...Array.from({ length: 6 }, (_, i) => ({ id: `decision:${i}`, kind: 'decision', at: 1 })),
      { id: 'request:r7', kind: 'approval', chatId: 't7', at: 1 }, // the seventh card
    ],
  }).needs
  const pending = { t7: { id: 'r7', status: 'pending' } }
  assert.deepEqual(heldThreads(visibleNeeds(needs, false)), [], 'a card below "Show all" is not held')
  assert.deepEqual(liveRequests(visibleNeeds(needs, false), (t) => pending[t]), [], 'nor live')
  assert.deepEqual(liveRequests(visibleNeeds(needs, true), (t) => pending[t]), ['r7'], 'shown once all are')
  assert.equal(NEEDS_SHOWN, 6)

  const shown = cleanHome({
    needs: [
      { id: 'request:a', kind: 'approval', chatId: 't1', at: 1 },
      { id: 'request:b', kind: 'question', chatId: 't2', at: 1 },
      { id: 'request:c', kind: 'question', chatId: 't3', at: 1 },
      { id: 'asked:t4', kind: 'asked', chatId: 't4', at: 1 },
    ],
  }).needs
  const store = { t1: { id: 'a', status: 'pending' }, t2: { id: 'other', status: 'pending' }, t3: { id: 'c', status: 'answered' } }
  assert.deepEqual(heldThreads(shown), ['t1', 't2', 't3'])
  assert.deepEqual(liveRequests(shown, (t) => store[t]), ['a'], 'a replaced request (t2) and an answered one (t3) are not live')
})

test('movingWords', () => {
  assert.equal(movingWords({ state: 'working' }), 'working')
  assert.equal(movingWords({ state: 'needs-you' }), 'waiting on you')
  assert.equal(movingWords({ state: 'idle' }), 'idle')
})

test('the api reports a refusal in words', async () => {
  const api = createHomeApi(async () => ({ ok: false, status: 403 }))
  await assert.rejects(api.load(), /Sign in again/)
  const ok = createHomeApi(async () => ({ ok: true, status: 200, json: async () => ({ needs: [], moving: [] }) }))
  const h = await ok.load()
  assert.deepEqual(h.needs, [])
})
