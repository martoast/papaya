import { test } from 'node:test'
import assert from 'node:assert/strict'
import { splitOldAsks, OLD_ASK_MS, cleanHome, factsLine, greeting, heldThreads, liveRequests, visibleNeeds, movingWords, createHomeApi, NEEDS_SHOWN, pruneHome, cleanDoneDetail, doneFacts, tookWords } from './home.js'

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
    brief: { text: '  hello  ', at: 4, by: 'conductor' },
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
  assert.deepEqual(cleanHome({ brief: { text: '   ', by: 'conductor' } }).brief, null)
  assert.equal(cleanHome({ brief: { text: 'x', by: 'papaya' } }).brief, null, 'only the Conductor\'s own brief')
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

test('pruneHome drops every row about a chat the shell no longer lists', () => {
  const h = cleanHome({
    conductorId: 'c',
    needs: [{ id: 'request:a', kind: 'approval', chatId: 't1', at: 1 }, { id: 'decision:1', kind: 'decision', at: 1 }],
    moving: [{ chatId: 't1', name: 'x' }, { chatId: 't2', name: 'y' }],
    stuck: [{ chatId: 't1', name: 'x', what: 'failed' }],
    done: [{ kind: 'goal', title: 'g', chatId: 't1' }, { kind: 'decision', title: 'd' }],
  })
  const known = (id) => id !== 't1'
  const p = pruneHome(h, known)
  assert.deepEqual(p.needs.map((x) => x.id), ['decision:1'])
  assert.deepEqual(p.moving.map((x) => x.chatId), ['t2'])
  assert.equal(p.stuck.length, 0)
  assert.deepEqual(p.done.map((x) => x.title), ['d'])
  assert.equal(p.conductorId, 'c')
  assert.equal(pruneHome(h, () => true), h, 'unchanged: the same object')
  assert.equal(pruneHome(h, (id) => id !== 'c').conductorId, '')
})

test('old plain-text asks are folded apart; nothing else is', () => {
  const now = 10 * OLD_ASK_MS
  const needs = [
    { id: 'asked:a', kind: 'asked', at: now - OLD_ASK_MS - 1 },
    { id: 'asked:b', kind: 'asked', at: now - 1000 },
    { id: 'decision:1', kind: 'decision', at: now - 5 * OLD_ASK_MS },
  ]
  const { recent, older } = splitOldAsks(needs, now)
  assert.deepEqual(older.map((x) => x.id), ['asked:a'])
  assert.deepEqual(recent.map((x) => x.id), ['asked:b', 'decision:1'], 'an old decision is never folded')
})

test('a finished goal\'s facts in words', () => {
  assert.equal(tookWords(40_000), '40 s')
  assert.equal(tookWords(21 * 60_000), '21 min')
  assert.equal(tookWords(125 * 60_000), '2 h 5 min')
  assert.equal(tookWords(120 * 60_000), '2 h')
  assert.equal(tookWords(72 * 3_600_000), '3 days')
  assert.equal(tookWords(0), '')
  const d = cleanDoneDetail({ kind: 'goal', took: 21 * 60_000, turns: 1, files: 3, commands: 12, summary: '  did it  ', relayed: 'yes' })
  assert.equal(doneFacts(d), '21 min · 1 turn · 3 file changes · 12 commands')
  assert.equal(doneFacts(cleanDoneDetail({ turns: 2, files: 1, partial: true })), '2 turns · 1 file change · older steps may be missing')
  assert.equal(cleanDoneDetail({ summaryBy: 'you' }).summaryBy, 'you')
  assert.equal(cleanDoneDetail({ summaryBy: 'x' }).summaryBy, 'Conductor')
  assert.equal(d.summary, 'did it')
  assert.equal(d.relayed, false, 'only a real true')
  assert.equal(doneFacts(cleanDoneDetail({ turns: 2 })), '2 turns')
  assert.equal(doneFacts(cleanDoneDetail({ files: -3 })), '')
})
