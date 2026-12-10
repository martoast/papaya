import { test } from 'node:test'
import assert from 'node:assert/strict'
import { answerBody, answersHere, cleanItems, createWaitingApi, foldContext, isLong, sortItems, waitingAge, waitingCount, waitingKind, withoutItem, MAX_ANSWER, WAITING_EVENT } from './waiting.js'
import { createFakeWaitingApi, waitingPreset } from './devWaiting.js'

const item = (over = {}) => ({ id: 'w1', kind: 'decision', chatId: 't1', chatName: 'Conductor', title: 'Go?', context: '', options: [{ label: 'Yes' }], at: 1000, ...over })

test('kinds read as words; unknown kinds as themselves; only decisions are answered here', () => {
  assert.equal(waitingKind('approval').word, 'Approval')
  assert.equal(waitingKind('question').word, 'Question')
  assert.equal(waitingKind('asked').word, 'Asked you')
  assert.equal(waitingKind('decision').word, 'Decision')
  assert.deepEqual(waitingKind('later'), { word: 'later', tone: 'other' })
  assert.equal(waitingKind('').word, 'Waiting')
  assert.equal(answersHere(item()), true)
  for (const kind of ['approval', 'question', 'asked']) assert.equal(answersHere(item({ kind })), false)
})

test('clean: ill-formed items dropped, duplicates once, strings kept as strings, empty options dropped', () => {
  const out = cleanItems([
    item(),
    item(), // the same id again
    { id: '', at: 1 },
    { id: 'w2', at: 'soon' },
    null,
    { id: 'w3', at: 5, kind: 7, title: { x: 1 }, options: [{ label: ' A ' }, { label: '' }, {}, 'B'] },
  ])
  assert.deepEqual(
    out.map((x) => x.id),
    ['w1', 'w3'],
  )
  assert.deepEqual(out[1], { id: 'w3', kind: '', chatId: '', chatName: '', title: '', context: '', options: [{ label: 'A' }], at: 5 })
  assert.deepEqual(cleanItems({ items: [] }), [])
})

test('newest first, ties by id; count; without', () => {
  const list = sortItems([item({ id: 'b', at: 1 }), item({ id: 'c', at: 3 }), item({ id: 'a', at: 1 })])
  assert.deepEqual(
    list.map((x) => x.id),
    ['c', 'a', 'b'],
  )
  assert.equal(waitingCount(list), 3)
  assert.equal(waitingCount(null), 0)
  assert.deepEqual(
    withoutItem(list, 'a').map((x) => x.id),
    ['c', 'b'],
  )
})

test('ages', () => {
  const now = new Date(2026, 11, 10, 12, 0).getTime()
  assert.equal(waitingAge(now - 20_000, now), 'just now')
  assert.equal(waitingAge(now + 5000, now), 'just now')
  assert.equal(waitingAge(now - 5 * 60_000, now), '5m')
  assert.equal(waitingAge(now - 2 * 3600_000, now), '2h')
  assert.equal(waitingAge(now - 3 * 86400_000, now), '3d')
  assert.equal(waitingAge(new Date(2026, 11, 1, 9).getTime(), now), 'Dec 1')
  assert.equal(waitingAge(NaN, now), '')
})

test('long context folds at a word, with an ellipsis; short stays whole', () => {
  assert.equal(isLong('short'), false)
  assert.equal(foldContext('short'), 'short')
  const long = 'word '.repeat(100).trim()
  assert.equal(isLong(long), true)
  const f = foldContext(long)
  assert.ok(f.length <= 281 && f.endsWith('…'))
  assert.ok(!f.slice(0, -1).endsWith(' '))
  assert.ok(long.startsWith(f.slice(0, -1)))
  const lines = 'a\nb\nc\nd\ne\nf\ng'
  assert.equal(isLong(lines), true)
  assert.equal(foldContext(lines), 'a\nb\nc\nd\ne…')
})

test('an answer is an option, else trimmed words, else nothing', () => {
  assert.deepEqual(answerBody({ option: ' Yes ', text: 'no' }), { option: 'Yes' })
  assert.deepEqual(answerBody({ text: '  later today ' }), { text: 'later today' })
  assert.equal(answerBody({ text: '   ' }), null)
  assert.equal(answerBody(), null)
  assert.equal(answerBody({ text: 'x'.repeat(MAX_ANSWER + 50) }).text.length, MAX_ANSWER)
})

function fakeFetch(responses) {
  const calls = []
  const fn = async (url, init) => {
    calls.push({ url, init })
    const r = responses.shift()
    if (r instanceof Error) throw r
    return {
      ok: r.status >= 200 && r.status < 300,
      status: r.status,
      json: async () => {
        if (r.body === undefined) throw new Error('no body')
        return r.body
      },
    }
  }
  fn.calls = calls
  return fn
}

test('api: list is same-origin, cleaned and newest first', async () => {
  const f = fakeFetch([{ status: 200, body: { items: [item({ id: 'old', at: 1 }), item({ id: 'new', at: 9 }), { bad: true }] } }])
  const list = await createWaitingApi(f).list()
  assert.deepEqual(
    list.map((x) => x.id),
    ['new', 'old'],
  )
  assert.equal(f.calls[0].url, '/api/chat/waiting')
  assert.equal(f.calls[0].init.method, 'GET')
  assert.equal(f.calls[0].init.credentials, 'same-origin')
})

test('api: answer and dismiss post to the item, its id escaped', async () => {
  const f = fakeFetch([{ status: 204 }, { status: 204 }, { status: 204 }])
  const api = createWaitingApi(f)
  await api.answer('w/1', { option: 'Yes' })
  await api.answer('w2', { text: ' later ' })
  await api.dismiss('w3')
  assert.equal(f.calls[0].url, '/api/chat/waiting/w%2F1/answer')
  assert.equal(f.calls[0].init.method, 'POST')
  assert.equal(f.calls[0].init.credentials, 'same-origin')
  assert.deepEqual(JSON.parse(f.calls[0].init.body), { option: 'Yes' })
  assert.deepEqual(JSON.parse(f.calls[1].init.body), { text: 'later' })
  assert.equal(f.calls[2].url, '/api/chat/waiting/w3/dismiss')
  assert.equal(f.calls[2].init.body, undefined)
  await assert.rejects(api.answer('w4', { text: ' ' }), /Pick an option/)
  assert.equal(f.calls.length, 3, 'an empty answer is never sent')
})

test('api: failures carry words', async () => {
  const api = createWaitingApi(fakeFetch([new TypeError('offline'), { status: 404, body: { error: 'not found' } }, { status: 400, body: { error: 'option is not one of the item’s' } }, { status: 502 }, { status: 401, body: {} }]))
  await assert.rejects(api.list(), { message: 'Papaya could not be reached.', status: 0 })
  await assert.rejects(api.answer('a', { option: 'x' }), { message: 'That is no longer waiting.', status: 404 })
  await assert.rejects(api.answer('a', { option: 'x' }), { message: 'option is not one of the item’s', status: 400 })
  await assert.rejects(api.dismiss('a'), { message: 'Papaya could not dismiss it now (502).' })
  await assert.rejects(api.list(), /Sign in again/)
})

test('dev presets and the in-memory hub answer as the real one', async () => {
  const now = 10_000_000_000
  const mixed = waitingPreset('mixed', now)
  assert.deepEqual(new Set(mixed.map((x) => x.kind)), new Set(['decision', 'approval', 'question', 'asked']))
  assert.deepEqual(mixed, sortItems(mixed))
  assert.ok(isLong(mixed.find((x) => x.id === 'w_dec1').context), 'one decision has a long context to fold')
  assert.deepEqual(waitingPreset('empty', now), [])
  assert.deepEqual(waitingPreset('nope', now), [])

  const events = []
  const win = { dispatchEvent: (e) => events.push(e.type) }
  const api = createFakeWaitingApi(mixed, { win })
  await api.answer('w_dec1', { option: 'Staging only' })
  await assert.rejects(api.answer('w_app1', { option: 'x' }), { status: 409 })
  await assert.rejects(api.dismiss('w_dec1'), { status: 404 })
  await api.dismiss('w_dec2')
  const left = await api.list()
  assert.deepEqual(
    left.map((x) => x.kind).sort(),
    ['approval', 'asked', 'question'],
  )
  assert.deepEqual(api.answered, [{ id: 'w_dec1', option: 'Staging only' }, { id: 'w_dec2', dismissed: true }])
  assert.deepEqual(events, [WAITING_EVENT, WAITING_EVENT])
})
