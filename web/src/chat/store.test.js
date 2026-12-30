import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createStore, compareItems } from './store.js'

const T = 't_1'

const item = (id, pos, extra = {}) => ({
  id,
  threadId: T,
  runId: 'r_1',
  pos,
  type: 'assistant_message',
  status: 'completed',
  payload: { text: id },
  updatedAt: 1,
  ...extra,
})

const snapshot = (over = {}) => ({
  type: 'thread.snapshot',
  threadId: T,
  seq: 5,
  thread: { id: T, name: 'Henry', machine: 'hub', status: 'idle' },
  runs: [],
  items: [],
  requests: [],
  ...over,
})

const event = (seq, kind, payload) => ({ type: 'thread.event', threadId: T, seq, event: { kind, payload } })
const stream = (itemId, rev, text, pos = 50) => ({
  type: 'thread.stream',
  threadId: T,
  itemId,
  itemType: 'assistant_message',
  runId: 'r_1',
  pos,
  rev,
  text,
})

function loaded(over) {
  const store = createStore()
  store.apply(snapshot(over))
  return store
}

test('a snapshot sets the thread, its seq and sorts its items by (pos, id)', () => {
  const store = loaded({ items: [item('b', 20), item('a', 10), item('c', 10)] })
  const state = store.selectThreadState(T)
  assert.equal(state.seq, 5)
  assert.equal(state.synced, false)
  assert.equal(store.selectThread(T).name, 'Henry')
  assert.deepEqual(state.items.map((i) => i.id), ['a', 'c', 'b'])
})

test('thread.synced marks the thread synced without touching its seq', () => {
  const store = loaded()
  store.apply({ type: 'thread.synced', threadId: T, seq: 5 })
  const state = store.selectThreadState(T)
  assert.equal(state.synced, true)
  assert.equal(state.seq, 5)
  const before = store.selectThreadState(T)
  assert.equal(store.apply({ type: 'thread.synced', threadId: T, seq: 5 }), false)
  assert.equal(store.selectThreadState(T), before)
})

test('an event applies only when its seq is above the last applied one', () => {
  const store = loaded()
  assert.equal(store.apply(event(6, 'item', item('x', 10))), true)
  assert.equal(store.selectThreadState(T).seq, 6)

  // duplicate
  assert.equal(store.apply(event(6, 'item', item('x', 10, { payload: { text: 'changed' } }))), false)
  // out of order (older)
  assert.equal(store.apply(event(4, 'item', item('y', 20))), false)
  // equal to the snapshot's seq
  assert.equal(store.apply(event(5, 'item', item('z', 30))), false)

  const state = store.selectThreadState(T)
  assert.equal(state.seq, 6)
  assert.deepEqual(state.items.map((i) => i.id), ['x'])
  assert.equal(state.items[0].payload.text, 'x')
})

test('events and streams for a thread with no snapshot are ignored', () => {
  const store = createStore()
  assert.equal(store.apply(event(1, 'item', item('x', 1))), false)
  assert.equal(store.apply(stream('s', 1, 'hi')), false)
  assert.equal(store.apply({ type: 'thread.synced', threadId: T, seq: 1 }), false)
  assert.equal(store.selectThreadState(T), null)
  assert.deepEqual(store.selectTimeline(T), [])
})

test('run, request and thread events update their part of the state', () => {
  const store = loaded()
  store.apply(event(6, 'run', { id: 'r_2', ordinal: 2, status: 'queued' }))
  store.apply(event(7, 'run', { id: 'r_1', ordinal: 1, status: 'running' }))
  store.apply(event(8, 'request', { id: 'q_1', kind: 'command', status: 'pending' }))
  store.apply(event(9, 'request', { id: 'q_1', kind: 'command', status: 'resolved' }))
  store.apply(event(10, 'thread', { id: T, name: 'Henry', machine: 'hub', status: 'running' }))
  const state = store.selectThreadState(T)
  assert.deepEqual(state.runs.map((r) => r.id), ['r_1', 'r_2'])
  assert.deepEqual(state.requests, [{ id: 'q_1', kind: 'command', status: 'resolved' }])
  assert.equal(state.thread.status, 'running')
  assert.equal(state.seq, 10)
})

test('an event of an unknown kind advances the seq and changes nothing else', () => {
  const store = loaded({ items: [item('a', 1)] })
  const items = store.selectThreadState(T).items
  store.apply(event(6, 'steer', { id: 'u3' }))
  assert.equal(store.selectThreadState(T).seq, 6)
  assert.equal(store.selectThreadState(T).items, items)
})

test('a changed item is a new object; unchanged items keep their identity; the array is replaced', () => {
  const store = loaded({ items: [item('a', 10), item('b', 20), item('c', 30)] })
  const before = store.selectThreadState(T).items
  store.apply(event(6, 'item', item('b', 20, { payload: { text: 'new' } })))
  const after = store.selectThreadState(T).items
  assert.notEqual(after, before)
  assert.equal(after[0], before[0])
  assert.equal(after[2], before[2])
  assert.notEqual(after[1], before[1])
  assert.equal(after[1].payload.text, 'new')
})

test('an item event equal to the stored item keeps the items array and the item', () => {
  const store = loaded({ items: [item('a', 10)] })
  const before = store.selectThreadState(T).items
  store.apply(event(6, 'item', item('a', 10)))
  assert.equal(store.selectThreadState(T).items, before)
  assert.equal(store.selectThreadState(T).seq, 6)
})

test('items stay sorted by (pos, id), including equal pos and a moved pos', () => {
  const store = loaded()
  store.apply(event(6, 'item', item('m', 10)))
  store.apply(event(7, 'item', item('c', 10)))
  store.apply(event(8, 'item', item('z', 5)))
  store.apply(event(9, 'item', item('a', 10)))
  store.apply(event(10, 'item', item('k', 20)))
  assert.deepEqual(store.selectThreadState(T).items.map((i) => i.id), ['z', 'a', 'c', 'm', 'k'])
  store.apply(event(11, 'item', item('z', 30)))
  assert.deepEqual(store.selectThreadState(T).items.map((i) => i.id), ['a', 'c', 'm', 'k', 'z'])
})

test('compareItems orders by pos, then id', () => {
  assert.ok(compareItems({ pos: 1, id: 'b' }, { pos: 2, id: 'a' }) < 0)
  assert.ok(compareItems({ pos: 2, id: 'a' }, { pos: 2, id: 'b' }) < 0)
  assert.equal(compareItems({ pos: 2, id: 'a' }, { pos: 2, id: 'a' }), 0)
})

test('a stream frame is an overlay merged into the timeline in (pos, id) order', () => {
  const store = loaded({ items: [item('a', 10), item('c', 90)] })
  store.apply(stream('s', 1, 'Hel', 50))
  const entries = store.selectTimeline(T)
  assert.deepEqual(entries.map((e) => e.id), ['a', 's', 'c'])
  const s = store.selectEntry(T, 's')
  assert.equal(s.overlay, true)
  assert.equal(s.streaming, true)
  assert.equal(s.type, 'assistant_message')
  assert.equal(s.payload.text, 'Hel')
  // Overlays are not committed items and do not move the seq.
  assert.equal(store.selectThreadState(T).items.length, 2)
  assert.equal(store.selectThreadState(T).seq, 5)
})

test('a stream frame with a rev at or below the last is ignored', () => {
  const store = loaded()
  store.apply(stream('s', 3, 'three'))
  assert.equal(store.apply(stream('s', 2, 'two')), false)
  assert.equal(store.apply(stream('s', 3, 'three again')), false)
  assert.equal(store.selectEntry(T, 's').payload.text, 'three')
  assert.equal(store.apply(stream('s', 5, 'five')), true, 'a missed rev is fine: the next one applies')
  assert.equal(store.selectEntry(T, 's').payload.text, 'five')
})

test('a committed item removes its overlay for good', () => {
  const store = loaded()
  store.apply(stream('s', 1, 'Hel'))
  store.apply(event(6, 'item', item('s', 50, { payload: { text: 'Hello.' } })))
  assert.deepEqual(store.selectThreadState(T).overlays, {})
  assert.equal(store.selectEntry(T, 's').overlay, undefined)
  assert.equal(store.selectEntry(T, 's').payload.text, 'Hello.')

  // A late stream frame, even with a higher rev, does not bring it back.
  assert.equal(store.apply(stream('s', 9, 'Hel…')), false)
  assert.equal(store.selectEntry(T, 's').payload.text, 'Hello.')
  assert.equal(store.selectTimeline(T).length, 1)
})

test('a snapshot replaces the state and clears every overlay', () => {
  const store = loaded({ items: [item('a', 10)] })
  store.apply(stream('s', 1, 'x'))
  store.apply(stream('t', 4, 'y'))
  store.apply(event(6, 'item', item('b', 20)))
  store.apply(snapshot({ seq: 12, items: [item('q', 1)] }))
  const state = store.selectThreadState(T)
  assert.deepEqual(state.overlays, {})
  assert.equal(state.seq, 12)
  assert.deepEqual(store.selectTimeline(T).map((e) => e.id), ['q'])
  // After a snapshot an overlay starts again from any rev.
  assert.equal(store.apply(stream('s', 1, 'again')), true)
})

test('selectors return the same references while nothing changed', () => {
  const store = loaded({ items: [item('a', 10), item('b', 20)] })
  const tl = store.selectTimeline(T)
  const ids = store.selectTimelineIds(T)
  const a = store.selectEntry(T, 'a')
  assert.equal(store.selectTimeline(T), tl)
  assert.equal(store.selectTimelineIds(T), ids)
  assert.equal(store.selectEntry(T, 'a'), a)

  // A change to b keeps a's entry and the id list (same order and members).
  store.apply(event(6, 'item', item('b', 20, { status: 'failed' })))
  assert.notEqual(store.selectTimeline(T), tl)
  assert.equal(store.selectTimelineIds(T), ids)
  assert.equal(store.selectEntry(T, 'a'), a)

  // A new stream overlay changes the ids; an unchanged overlay keeps its entry.
  store.apply(stream('s', 1, 'x', 30))
  const s = store.selectEntry(T, 's')
  assert.notEqual(store.selectTimelineIds(T), ids)
  store.apply(event(7, 'run', { id: 'r_1', ordinal: 1, status: 'running' }))
  assert.equal(store.selectEntry(T, 's'), s)
  assert.equal(store.selectEntry(T, 'a'), a)

  // A thread event that changes nothing keeps the thread row.
  const thread = store.selectThread(T)
  store.apply(event(8, 'thread', { ...thread }))
  assert.equal(store.selectThread(T), thread)
})

test('subscribers are notified per thread, only on change, and can unsubscribe', () => {
  const store = createStore()
  const seen = []
  const off1 = store.subscribe(T, () => seen.push('t1'))
  store.subscribe('t_other', () => seen.push('other'))
  store.apply(snapshot())
  store.apply(event(4, 'item', item('x', 1))) // ignored: no notification
  store.apply(event(6, 'item', item('x', 1)))
  off1()
  store.apply(event(7, 'item', item('y', 2)))
  assert.deepEqual(seen, ['t1', 't1'])
})

test('forget drops a thread and notifies its subscribers', () => {
  const store = loaded()
  let n = 0
  store.subscribe(T, () => n++)
  store.forget(T)
  assert.equal(store.selectThreadState(T), null)
  assert.equal(n, 1)
  store.forget(T)
  assert.equal(n, 1)
})

test('the shell list: snapshot, then updates and removals in seq order', () => {
  const store = createStore()
  let n = 0
  store.subscribeShell(() => n++)
  // Before the snapshot an update has nothing to apply to.
  assert.equal(store.apply({ type: 'shell.thread', seq: 1, thread: { id: 'a' } }), false)
  assert.deepEqual(store.selectShell().threads, [])

  store.apply({ type: 'shell.snapshot', seq: 10, threads: [{ id: 'a', status: 'idle' }, { id: 'b' }], machines: [{ name: 'hub' }] })
  const a = store.selectShell().threads[0]
  store.apply({ type: 'shell.thread', seq: 11, thread: { id: 'b', status: 'running' } })
  store.apply({ type: 'shell.thread', seq: 12, thread: { id: 'c' } })
  assert.equal(store.apply({ type: 'shell.thread', seq: 11, thread: { id: 'd' } }), false, 'old seq ignored')
  store.apply({ type: 'shell.removed', seq: 13, threadId: 'a' })

  const sh = store.selectShell()
  assert.equal(sh.seq, 13)
  assert.deepEqual(sh.threads.map((t) => t.id), ['b', 'c'])
  assert.equal(sh.threads[0].status, 'running')
  assert.deepEqual(sh.machines, [{ name: 'hub' }])
  assert.notEqual(sh.threads[0], a)
  assert.equal(store.selectShell(), sh, 'stable while unchanged')
  assert.equal(n, 4)
})

test('frames the store does not handle change nothing', () => {
  const store = loaded()
  const before = store.selectThreadState(T)
  for (const f of [{ type: 'ack', clientId: 'x', ok: true }, { type: 'pong' }, { type: 'output.delta' }, null, {}]) {
    assert.equal(store.apply(f), false)
  }
  assert.equal(store.selectThreadState(T), before)
})

test('a history page adds earlier items once, and a stale page is dropped', () => {
  const store = createStore()
  store.apply({ type: 'thread.snapshot', threadId: 't', seq: 5, thread: { id: 't' }, runs: [], items: [{ id: 'b', pos: 10 }], requests: [], historyCursor: 'c1' })
  assert.equal(store.applyHistory('t', { items: [{ id: 'a', pos: 1 }], nextCursor: 'c2' }, 'old'), false)
  assert.equal(store.applyHistory('t', { items: [{ id: 'a', pos: 1 }, { id: 'b', pos: 10, changed: true }], nextCursor: 'c2' }, 'c1'), true)
  const state = store.selectThreadState('t')
  assert.deepEqual(state.items.map((i) => i.id), ['a', 'b'])
  assert.equal(state.items[1].changed, undefined)
  assert.equal(state.historyCursor, 'c2')
  store.applyHistory('t', { items: [], nextCursor: null }, 'c2')
  assert.equal(store.selectThreadState('t').historyCursor, null)
})

const snap = (extra = {}) => ({ type: 'thread.snapshot', threadId: 't', seq: 5, thread: { id: 't', name: 'A' }, runs: [], items: [{ id: 'i1', pos: 1, type: 'assistant_message', payload: { text: 'secret' } }], requests: [], historyCursor: 'c1', ...extra })

test('thread.closed during the initial load stops the loading: the state says closed', () => {
  const store = createStore()
  assert.equal(store.selectThreadState('t'), null)
  store.apply({ type: 'thread.closed', threadId: 't', code: 'not_found' })
  const s = store.selectThreadState('t')
  assert.equal(s.closed, 'not_found')
  assert.deepEqual(s.items, [])
  // Events for a closed thread are not applied.
  assert.equal(store.apply({ type: 'thread.event', threadId: 't', seq: 1, event: { kind: 'item', payload: { id: 'x', pos: 1 } } }), false)
})

test('forbidden on a populated thread drops the transcript and blocks stale history', () => {
  const store = createStore()
  store.apply(snap())
  const gen = store.selectThreadState('t').gen
  store.apply({ type: 'thread.closed', threadId: 't', code: 'forbidden' })
  const s = store.selectThreadState('t')
  assert.equal(s.closed, 'forbidden')
  assert.equal(s.thread, null)
  assert.deepEqual(store.selectTimeline('t'), [])
  assert.equal(JSON.stringify(s).includes('secret'), false)
  // A history page asked for before the closure cannot bring anything back.
  assert.equal(store.applyHistory('t', { items: [{ id: 'old', pos: 0 }] }, 'c1', gen), false)
  assert.deepEqual(store.selectTimeline('t'), [])
  // A new snapshot (access given back) opens it again.
  store.apply(snap({ seq: 9 }))
  assert.equal(store.selectThreadState('t').closed, null)
})

test('a history page from before a new snapshot is dropped', () => {
  const store = createStore()
  store.apply(snap())
  const gen = store.selectThreadState('t').gen
  store.apply(snap({ seq: 7 }))
  assert.equal(store.applyHistory('t', { items: [{ id: 'old', pos: 0 }] }, 'c1', gen), false)
  assert.equal(store.applyHistory('t', { items: [{ id: 'old', pos: 0 }] }, 'c1', store.selectThreadState('t').gen), true)
})

test('behind keeps the committed state and cursor, drops overlays', () => {
  const store = createStore()
  store.apply(snap())
  store.apply({ type: 'thread.synced', threadId: 't', seq: 5 })
  store.apply({ type: 'thread.stream', threadId: 't', itemId: 's1', itemType: 'assistant_message', pos: 2, rev: 4, text: 'part' })
  store.apply({ type: 'thread.closed', threadId: 't', code: 'behind' })
  const s = store.selectThreadState('t')
  assert.equal(s.closed, null)
  assert.equal(s.seq, 5)
  assert.equal(s.synced, false)
  assert.deepEqual(s.overlays, {})
  assert.equal(store.selectTimeline('t').length, 1)
})

test('after a socket reopen, a stream that restarted at rev 1 shows (overlays were discarded, cursor kept)', () => {
  const store = createStore()
  store.apply(snap())
  store.apply({ type: 'thread.synced', threadId: 't', seq: 5 })
  store.apply({ type: 'thread.stream', threadId: 't', itemId: 's1', itemType: 'assistant_message', pos: 2, rev: 9, text: 'old text from before' })
  store.disconnected()
  let s = store.selectThreadState('t')
  assert.deepEqual(s.overlays, {})
  assert.equal(s.synced, false)
  assert.equal(s.seq, 5)
  // Without the discard, rev 1 would be ignored as older than rev 9.
  store.apply({ type: 'thread.stream', threadId: 't', itemId: 's1', itemType: 'assistant_message', pos: 2, rev: 1, text: 'new' })
  assert.equal(store.selectEntry('t', 's1').payload.text, 'new')
})

test('requests: by id, and the oldest pending one', () => {
  const store = createStore()
  store.apply({ type: 'thread.snapshot', threadId: 't', seq: 1, thread: { id: 't' }, runs: [], items: [], requests: [
    { id: 'b', status: 'pending', createdAt: 20 },
    { id: 'a', status: 'resolved', createdAt: 5 },
    { id: 'c', status: 'pending', createdAt: 10 },
  ] })
  assert.equal(store.selectRequest('t', 'a').status, 'resolved')
  assert.equal(store.selectPendingRequest('t').id, 'c')
  assert.equal(store.selectRequest('t', 'zz'), null)
})

test('a thinking stream that is never committed goes when its message is committed, and any overlay when its run ends', () => {
  const store = createStore()
  const T = 't_think'
  store.apply({ type: 'thread.snapshot', threadId: T, seq: 0, thread: { id: T, status: 'running' }, runs: [], items: [], requests: [] })
  const stream = (itemId, itemType, rev, text, runId = 'r_1') => store.apply({ type: 'thread.stream', threadId: T, itemId, itemType, runId, pos: 10, rev, text })
  let seq = 0
  const event = (kind, payload) => store.apply({ type: 'thread.event', threadId: T, seq: ++seq, event: { kind, payload } })
  stream('think:1', 'reasoning', 1, '')
  stream('msg:1', 'assistant_message', 1, 'Hel')
  assert.deepEqual(store.selectTimeline(T).map((e) => e.id).sort(), ['msg:1', 'think:1'])
  event('item', { id: 'msg:1', threadId: T, runId: 'r_1', pos: 20, type: 'assistant_message', status: 'completed', payload: { text: 'Hello' } })
  assert.deepEqual(store.selectTimeline(T).map((e) => e.id), ['msg:1'])
  // Another run: whatever only streamed goes when the run ends.
  stream('think:2', 'reasoning', 1, '', 'r_2')
  stream('msg:2', 'assistant_message', 1, 'Partial', 'r_2')
  event('run', { id: 'r_2', threadId: T, status: 'interrupted' })
  assert.deepEqual(store.selectTimeline(T).map((e) => e.id), ['msg:1'])
})

test('dropThread removes a deleted chat at once and keeps the shell seq', () => {
  const store = createStore()
  store.apply({ type: 'shell.snapshot', seq: 5, threads: [{ id: 'a' }, { id: 'b' }] })
  assert.equal(store.dropThread('a'), true)
  assert.deepEqual(store.selectShell().threads.map((t) => t.id), ['b'])
  assert.equal(store.selectShell().seq, 5)
  // The hub's own removal and later updates still apply in order.
  assert.equal(store.apply({ type: 'shell.removed', seq: 6, threadId: 'a' }), true)
  assert.equal(store.apply({ type: 'shell.thread', seq: 7, thread: { id: 'c' } }), true)
  assert.deepEqual(store.selectShell().threads.map((t) => t.id).sort(), ['b', 'c'])
  assert.equal(store.dropThread('zzz'), false)
})

test('older pages restore run attribution without overwriting a live run', () => {
  const store = createStore()
  store.apply(snap({ runs: [{ id: 'b', ordinal: 2, status: 'completed' }] }))
  const page = { items: [], runs: [{ id: 'a', ordinal: 1, agent: 'claude' }, { id: 'b', ordinal: 2, status: 'running' }] }
  assert.equal(store.applyHistory('t', page, 'stale'), false)
  assert.equal(store.selectThreadState('t').runs.length, 1)
  assert.equal(store.applyHistory('t', page, 'c1'), true)
  assert.deepEqual(store.selectThreadState('t').runs, [page.runs[0], { id: 'b', ordinal: 2, status: 'completed' }])
})
