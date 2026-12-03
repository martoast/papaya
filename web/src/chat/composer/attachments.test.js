import { test } from 'node:test'
import assert from 'node:assert/strict'
import { planIntake, refusalWords, sendState, limitsFrom, kindOf, createAttachments } from './attachments.js'
import { fitDims } from './imagePrep.js'

const lim = limitsFrom({ limits: { maxAttachments: 3, maxFileBytes: 1000, maxMessageFiles: 1500 } })
const f = (name, size, type = 'application/pdf') => ({ name, size, type })

test('intake: limits on count, size and a message\'s files, each refusal in words', () => {
  const { accepted, refused } = planIntake([], [f('a.pdf', 900), f('b.pdf', 900), f('c.png', 10, 'image/png'), f('d.txt', 1)], lim)
  assert.deepEqual(accepted.map((x) => x.name), ['a.pdf', 'c.png', 'd.txt'])
  assert.match(refused[0].words, /add up to/)
  assert.match(planIntake([], [f('big.zip', 5000)], lim).refused[0].words, /files can be up to/)
  assert.match(planIntake([], [f('e', 0)], lim).refused[0].words, /empty/)
  assert.match(planIntake([{}, {}, {}], [f('x', 1)], lim).refused[0].words, /At most 3/)
})

test('kinds, refusals, send state and the image fit', () => {
  assert.equal(kindOf(f('p.png', 1, 'image/png'), lim), 'image')
  assert.equal(kindOf(f('IMG_1.HEIC', 1, ''), lim), 'image')
  assert.equal(kindOf(f('d.svg', 1, 'image/svg+xml'), lim), 'file')
  assert.equal(refusalWords(413, 'too_large'), 'It is over the size limit.')
  assert.match(refusalWords(0), /could not be reached/)
  assert.equal(sendState([{ status: 'ready' }]), 'ready')
  assert.equal(sendState([{ status: 'ready' }, { status: 'uploading' }]), 'wait')
  assert.equal(sendState([{ status: 'failed' }, { status: 'uploading' }]), 'blocked')
  assert.deepEqual(fitDims(4000, 3000, 2048), { w: 2048, h: 1536 })
  assert.deepEqual(fitDims(800, 600, 2048), { w: 800, h: 600 })
})

test('uploads start on add, three at a time; ready refs are taken for the send; a failure says why and retries', async () => {
  const calls = []
  let release
  const gate = new Promise((r) => (release = r))
  let fail = true
  const a = createAttachments({
    limits: () => limitsFrom(null),
    upload: async (threadId, file) => {
      calls.push(file.name)
      await gate
      if (file.name === 'bad.pdf' && fail) return { status: 413, body: { code: 'too_large' } }
      return { status: 201, body: { id: `att_${file.name}`, name: file.name, kind: 'file', size: file.size } }
    },
  })
  a.add('t1', [f('1.pdf', 1), f('2.pdf', 1), f('bad.pdf', 1), f('4.pdf', 1)])
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(calls.length, 3) // the fourth waits
  release()
  await a.settled('t1')
  const items = a.list('t1')
  assert.equal(sendState(items), 'blocked')
  const bad = items.find((x) => x.name === 'bad.pdf')
  assert.equal(bad.error, 'It is over the size limit.')
  fail = false
  a.retry('t1', bad.key)
  await new Promise((r) => setTimeout(r, 0))
  await a.settled('t1')
  assert.equal(sendState(a.list('t1')), 'ready')
  assert.deepEqual(a.take('t1').map((r) => r.id).sort(), ['att_1.pdf', 'att_2.pdf', 'att_4.pdf', 'att_bad.pdf'])
  assert.deepEqual(a.list('t1'), [])
})
