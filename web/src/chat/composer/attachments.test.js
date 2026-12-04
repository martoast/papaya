import { test } from 'node:test'
import assert from 'node:assert/strict'
import { planIntake, refusalWords, retryable, sendState, limitsFrom, kindOf, pickerAccept, createAttachments, FILES_OFF } from './attachments.js'
import { fitDims } from './imagePrep.js'

// The hub's limits in this release (chat-attach): images only, no WebP.
const HELLO_LIMITS = { maxAttachments: 100, maxImageBytes: 3500000, maxImageEdge: 2048, maxInlineBytes: 20971520, maxThreadBytes: 268435456, unsentTtlSeconds: 86400, imageTypes: ['image/png', 'image/jpeg'], files: false }
const f = (name, size, type = 'application/pdf') => ({ name, size, type })
const png = (name, size = 1) => f(name, size, 'image/png')
const tick = () => new Promise((r) => setTimeout(r, 0))

test('the hello limits: images only (files false), no WebP; the picker offers images and the ones converted here', () => {
  const lim = limitsFrom({ limits: HELLO_LIMITS })
  assert.equal(lim.files, false)
  assert.equal(lim.maxThreadBytes, 268435456)
  assert.deepEqual(lim.imageTypes, ['image/png', 'image/jpeg'])
  assert.ok(!limitsFrom(null).imageTypes.includes('image/gif')) // refused by the hub for now
  assert.equal(limitsFrom(null).files, false) // missing: off
  assert.ok(!limitsFrom(null).imageTypes.includes('image/webp'))
  const accept = pickerAccept(lim).split(',')
  for (const t of ['image/png', 'image/jpeg', 'image/gif', 'image/heic', 'image/webp', '.heic']) assert.ok(accept.includes(t), t)
  assert.equal(pickerAccept({ ...lim, files: true }), undefined) // files on: anything
})

test('intake: the count limit and empties refused in words; with files on, their sizes too', () => {
  const lim = limitsFrom({ limits: { ...HELLO_LIMITS, maxAttachments: 3 } })
  assert.match(planIntake([], [f('e', 0, 'image/png')], lim).refused[0].words, /empty/)
  assert.match(planIntake([{}, {}, {}], [png('x')], lim).refused[0].words, /At most 3/)
  // Files off: a file is accepted onto a tile (which says it is not supported), never sized.
  assert.deepEqual(planIntake([], [f('big.zip', 9e9)], lim).accepted.map((x) => x.name), ['big.zip'])
  const on = limitsFrom({ limits: { ...HELLO_LIMITS, files: true, maxAttachments: 3, maxFileBytes: 1000, maxMessageFiles: 1500 } })
  const { accepted, refused } = planIntake([], [f('a.pdf', 900), f('b.pdf', 900), png('c.png', 10), f('d.txt', 1)], on)
  assert.deepEqual(accepted.map((x) => x.name), ['a.pdf', 'c.png', 'd.txt'])
  assert.match(refused[0].words, /add up to/)
  assert.match(planIntake([], [f('big.zip', 5000)], on).refused[0].words, /files can be up to/)
})

test('kinds, every refusal code in words, which can be retried, send state and the image fit', () => {
  const lim = limitsFrom({ limits: HELLO_LIMITS })
  assert.equal(kindOf(png('p.png'), lim), 'image')
  assert.equal(kindOf(f('IMG_1.HEIC', 1, ''), lim), 'image')
  assert.equal(kindOf(f('s.webp', 1, 'image/webp'), lim), 'image') // converted to JPEG/PNG here
  assert.equal(kindOf(f('a.gif', 1, 'image/gif'), lim), 'image') // its first frame, still
  assert.ok(pickerAccept(lim).split(',').includes('image/gif'))
  assert.equal(kindOf(f('d.svg', 1, 'image/svg+xml'), lim), 'file')
  for (const code of ['bad_request', 'empty', 'forbidden', 'not_found', 'too_large', 'files_off', 'webp', 'gif', 'not_an_image', 'type_mismatch', 'bad_image', 'svg_not_image', 'heic', 'image_size', 'unavailable', 'quota']) {
    assert.notEqual(refusalWords(400, code, 'RAW'), 'RAW', code) // its own words, not the hub's message
  }
  assert.equal(refusalWords(415, 'files_off'), FILES_OFF)
  assert.match(refusalWords(0), /could not be reached/)
  assert.equal(retryable(0), true)
  assert.equal(retryable(429, 'unavailable'), true)
  assert.equal(retryable(503, 'unavailable'), true)
  for (const [s, c] of [[413, 'too_large'], [415, 'webp'], [404, 'not_found'], [422, 'image_size'], [507, 'quota'], [403, 'forbidden']]) assert.equal(retryable(s, c), false, c)
  assert.equal(sendState([{ status: 'ready' }]), 'ready')
  assert.equal(sendState([{ status: 'ready' }, { status: 'uploading' }]), 'wait')
  assert.equal(sendState([{ status: 'failed' }, { status: 'uploading' }]), 'blocked')
  assert.deepEqual(fitDims(4000, 3000, 2048), { w: 2048, h: 1536 })
  assert.deepEqual(fitDims(800, 600, 2048), { w: 800, h: 600 })
})

test('uploads start on add, three at a time; ready refs are taken for the send in pick order; only a retryable failure retries; a file never uploads', async () => {
  const calls = []
  let release
  const gate = new Promise((r) => (release = r))
  const answers = { 'big.png': { status: 413, body: { code: 'too_large' } }, 'busy.png': { status: 503, body: { code: 'unavailable' } } }
  const a = createAttachments({
    limits: () => limitsFrom({ limits: HELLO_LIMITS }),
    upload: async (threadId, file) => {
      calls.push(file.name)
      await gate
      return answers[file.name] ?? { status: 201, body: { id: `att_${file.name}`, name: file.name, kind: 'image', size: file.size } }
    },
  })
  a.add('t1', [png('1.png'), png('big.png'), f('notes.txt', 5, 'text/plain'), png('busy.png'), png('5.png')])
  await tick()
  assert.equal(calls.length, 3) // the fourth image waits; the file is not among them
  const notes = a.list('t1').find((x) => x.name === 'notes.txt')
  assert.deepEqual([notes.status, notes.retryable, notes.error], ['failed', false, FILES_OFF])
  release()
  await a.settled('t1')
  assert.ok(!calls.includes('notes.txt'))
  assert.equal(sendState(a.list('t1')), 'blocked')
  const big = a.list('t1').find((x) => x.name === 'big.png')
  assert.equal(big.retryable, false)
  a.retry('t1', big.key) // not retryable: nothing happens
  assert.equal(a.list('t1').find((x) => x.name === 'big.png').status, 'failed')
  const busy = a.list('t1').find((x) => x.name === 'busy.png')
  assert.equal(busy.retryable, true)
  delete answers['busy.png']
  a.retry('t1', busy.key)
  await tick()
  await a.settled('t1')
  assert.equal(a.list('t1').find((x) => x.name === 'busy.png').status, 'ready')
  a.remove('t1', big.key)
  a.remove('t1', notes.key)
  assert.equal(sendState(a.list('t1')), 'ready')
  assert.deepEqual(
    a.take('t1').map((r) => r.id),
    ['att_1.png', 'att_busy.png', 'att_5.png'],
  )
  assert.deepEqual(a.list('t1'), [])
})

test('a send holds its images: released when accepted; restored as tiles when refused, stale ones to upload again (from the kept blob, or picked again)', async () => {
  const up = []
  const a = createAttachments({
    limits: () => limitsFrom({ limits: HELLO_LIMITS }),
    upload: async (threadId, file) => {
      up.push(file.name)
      return { status: 201, body: { id: `att_${up.length}`, name: file.name, kind: 'image', size: file.size } }
    },
  })
  a.add('t', [png('x.png'), png('y.png')])
  await tick()
  await a.settled('t')
  const sent = a.take('t')
  assert.deepEqual(sent.map((r) => r.id), ['att_1', 'att_2'])
  assert.deepEqual(a.list('t'), [])
  a.add('t', [png('later.png')]) // typed/added since
  await tick()
  await a.settled('t')
  a.restore('t', sent, ['att_2'])
  const back = a.list('t')
  assert.deepEqual(back.map((x) => [x.name, x.status]), [['x.png', 'ready'], ['y.png', 'stale'], ['later.png', 'ready']])
  assert.equal(back[0].ref.id, 'att_1')
  assert.equal(sendState(back), 'blocked')
  assert.equal(a.reupload('t', back[1].key), true) // the kept blob goes up again, as a new upload
  await tick()
  await a.settled('t')
  const y = a.list('t').find((x) => x.name === 'y.png')
  assert.deepEqual([y.status, y.ref.id], ['ready', 'att_4'])
  assert.equal(sendState(a.list('t')), 'ready')
  // After a reload the page has only the refs: a stale one is picked again.
  a.restore('t2', [{ id: 'att_9', name: 'old.png', kind: 'image', size: 3 }], ['att_9'])
  const old = a.list('t2')[0]
  assert.deepEqual([old.status, old.file], ['stale', null])
  assert.equal(a.reupload('t2', old.key), false)
  // Accepted: released, nothing comes back.
  const more = a.take('t')
  a.release(more)
  a.restore('t3', more, [])
  assert.equal(a.list('t3')[0].file, null) // the hold was let go
})
