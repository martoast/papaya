import { test } from 'node:test'
import assert from 'node:assert/strict'
import { activityKind, activityTime, cleanEntries, createActivityApi, mergeEntries, oldestId } from './activity.js'

test('each kind has its word', () => {
  assert.equal(activityKind('noticed').word, 'Noticed')
  assert.equal(activityKind('acted').word, 'Acted')
  assert.equal(activityKind('pinged').word, 'Pinged you')
  assert.deepEqual(activityKind('other'), { word: 'other', tone: 'other' })
  assert.equal(activityKind('').word, 'Activity')
})

test('times read short, by how long ago', () => {
  const now = new Date(2026, 11, 9, 9, 30).getTime()
  assert.equal(activityTime(new Date(2026, 11, 9, 7, 5).getTime(), now), '07:05')
  assert.equal(activityTime(new Date(2026, 11, 8, 23, 59).getTime(), now), 'Yesterday 23:59')
  assert.equal(activityTime(new Date(2026, 11, 6, 14, 0).getTime(), now), 'Sun 14:00')
  assert.equal(activityTime(new Date(2026, 10, 3, 8, 1).getTime(), now), 'Nov 3 08:01')
  assert.equal(activityTime(NaN, now), '')
})

test('lines are cleaned, merged once each, newest first', () => {
  const got = cleanEntries([{ id: 2, at: 5, kind: 'acted', text: 'told builder: go', chatId: 'th-1', chatName: 'builder' }, { id: 'x' }, null, { id: 1, at: 4, text: 7 }])
  assert.deepEqual(got, [
    { id: 2, at: 5, kind: 'acted', chatId: 'th-1', chatName: 'builder', text: 'told builder: go' },
    { id: 1, at: 4, kind: '', chatId: '', chatName: '', text: '' },
  ])
  assert.deepEqual(cleanEntries(undefined), [])
  const merged = mergeEntries(got, [{ id: 3, at: 6, kind: 'noticed', text: 'new' }, { ...got[0], text: 'again' }])
  assert.deepEqual(
    merged.map((e) => [e.id, e.text]),
    [
      [3, 'new'],
      [2, 'again'],
      [1, ''],
    ],
  )
  assert.equal(oldestId(merged), 1)
  assert.equal(oldestId([]), 0)
})

test('the route: a page, the next page, and a refusal in words', async () => {
  const calls = []
  const answers = [
    [200, { entries: [{ id: 9, at: 1, kind: 'noticed', text: 'a' }], more: true }],
    [200, { entries: [], more: false }],
    [500, {}],
  ]
  const api = createActivityApi(async (url, init) => {
    calls.push([url, init.credentials])
    const [status, data] = answers.shift()
    return { status, ok: status < 300, json: async () => data }
  })
  const first = await api.page()
  assert.equal(first.more, true)
  assert.equal(first.entries[0].id, 9)
  assert.deepEqual(await api.page({ before: 9, limit: 20 }), { entries: [], more: false })
  await assert.rejects(api.page(), /Could not load the activity \(500\)/)
  assert.deepEqual(calls[0], ['/api/chat/conductor/activity?limit=50', 'same-origin'])
  assert.equal(calls[1][0], '/api/chat/conductor/activity?limit=20&before=9')

  const down = createActivityApi(async () => {
    throw new Error('offline')
  })
  await assert.rejects(down.page(), /could not be reached/)
})
