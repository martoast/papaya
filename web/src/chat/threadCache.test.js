import { test } from 'node:test'
import assert from 'node:assert/strict'
import { toRecord, overflow, mismatch, MAX_CHARS, ENABLED, load, save, paint, owner, forget, clearAll, purge } from './threadCache.js'

const base = (over = {}) => ({
  threadId: 't_1',
  seq: 42,
  closed: null,
  overlays: {},
  thread: { id: 't_1', status: 'idle', name: 'Alpha' },
  runs: [{ id: 'r_1', status: 'completed' }],
  items: [{ id: 'u1', type: 'user_message', payload: { text: 'hi' } }, { id: 'a1', type: 'assistant_message', payload: { text: 'hello' } }],
  requests: [{ id: 'q_1', status: 'pending' }],
  historyCursor: null,
  ...over,
})

test('a settled thread is kept as a snapshot frame, without pending requests', () => {
  const r = toRecord(base(), 1000)
  assert.equal(r.id, 't_1')
  assert.equal(r.seq, 42)
  assert.equal(r.frame.type, 'thread.snapshot')
  assert.equal(r.frame.items.length, 2)
  assert.deepEqual(r.frame.requests, [])
})

test('nothing is kept while it runs, streams or waits, when closed, quarantined, withheld or too big', () => {
  assert.equal(toRecord(base({ thread: { id: 't_1', status: 'running' } })), null)
  assert.equal(toRecord(base({ thread: { id: 't_1', status: 'waiting' } })), null)
  assert.equal(toRecord(base({ overlays: { a1: { text: 'stre' } } })), null)
  assert.equal(toRecord(base({ runs: [{ id: 'r_2', status: 'queued' }] })), null)
  assert.equal(toRecord(base({ closed: 'forbidden' })), null)
  assert.equal(toRecord(base({ thread: { id: 't_1', status: 'idle', attention: { kind: 'quarantined' } } })), null)
  assert.equal(toRecord(base({ thread: { id: 't_1', status: 'idle', withheld: true } })), null)
  assert.equal(toRecord(base({ items: [{ id: 'big', type: 'assistant_message', payload: { text: 'x'.repeat(MAX_CHARS) } }] })), null)
})

test('withheld items are left out; the newest 20 are kept', () => {
  const r = toRecord(base({ items: [{ id: 'u1', payload: {} }, { id: 's1', withheld: true }, { id: 's2', payload: { withheld: true } }] }))
  assert.deepEqual(r.frame.items.map((i) => i.id), ['u1'])
  const recs = Array.from({ length: 23 }, (_, i) => ({ id: `t${i}`, savedAt: i }))
  assert.deepEqual(overflow(recs).sort(), ['t0', 't1', 't2'])
})

test('the copies are whose they were written under: another login clears them; the owner record is never trimmed', () => {
  assert.equal(mismatch('a@example.com', 'b@example.com'), true)
  assert.equal(mismatch('a@example.com', 'a@example.com'), false)
  assert.equal(mismatch(undefined, 'a@example.com'), false)
  assert.equal(mismatch('a@example.com', ''), false)
  const recs = [{ id: '__who', savedAt: 0 }, ...Array.from({ length: 21 }, (_, i) => ({ id: `t${i}`, savedAt: i + 1 }))]
  assert.deepEqual(overflow(recs), ['t0'])
})

test('off (Sol): nothing is opened, read or written; clearing and every load only delete the database', async () => {
  assert.equal(ENABLED, false)
  const calls = []
  const prev = globalThis.indexedDB
  globalThis.indexedDB = {
    open: (...a) => {
      calls.push(['open', ...a])
      throw new Error('must not open')
    },
    deleteDatabase: (name) => {
      calls.push(['delete', name])
      const req = {}
      setTimeout(() => req.onsuccess?.(), 0)
      return req
    },
  }
  try {
    const settled = { thread: { id: 't', status: 'idle' }, seq: 3, runs: [], items: [], requests: [] }
    assert.equal(await load('t'), null)
    assert.equal(await save(settled), false)
    assert.equal(await owner('someone@example.com'), false)
    await forget('t')
    const store = { selectThreadState: () => null, apply: () => assert.fail('a copy must never be applied') }
    assert.equal(await paint(store, 't'), false)
    assert.deepEqual(calls, []) // never opened: opening would create it again
    assert.equal(await clearAll(), true)
    assert.equal(await purge(), true)
    assert.deepEqual(calls, [['delete', 'papaya-chat-cache'], ['delete', 'papaya-chat-cache']])
  } finally {
    globalThis.indexedDB = prev
  }
})
