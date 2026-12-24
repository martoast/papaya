import { test } from 'node:test'
import assert from 'node:assert/strict'
import { ARM, PULL, gestureOf, plainLine, pulled, quoteOf, quoteWords, replies } from './reply.js'

test('what can be replied to, and how it reads', () => {
  const u = { id: 'u', type: 'user_message', payload: { text: 'hi', sender: { kind: 'human' } } }
  assert.deepEqual(quoteWords(quoteOf(u)), { who: 'You', text: 'hi', kind: '' })
  const mail = { id: 'm', type: 'user_message', payload: { text: 'done', sender: { kind: 'agent', name: 'Parkour' } } }
  assert.equal(quoteWords(quoteOf(mail)).who, 'Parkour')
  const a = { id: 'a', type: 'assistant_message', payload: { text: '**Lash:** see [film](http://x)\n- one' } }
  assert.deepEqual(quoteWords(quoteOf(a), 'Claude'), { who: 'Claude', text: 'Lash: see film one', kind: '' })
  const v = { id: 'v', type: 'media', payload: { file: { id: 'med1', name: 'r.mp4', mime: 'video/mp4' } } }
  assert.deepEqual(quoteWords(quoteOf(v), 'Claude'), { who: 'Claude', text: 'Video', kind: 'video' })
  const pic = { id: 'p', type: 'user_message', payload: { text: '', attachments: [{ id: 'at1', name: 'a.png', mime: 'image/png' }] } }
  assert.equal(quoteWords(quoteOf(pic)).text, 'Photo')
  for (const no of [null, { ...a, overlay: true }, { ...a, streaming: true }, { id: 'c', type: 'command', payload: {} }, { id: 'e', type: 'assistant_message', payload: { text: ' ' } }, { ...u, payload: { ...u.payload, removed: true } }]) assert.equal(quoteOf(no), null)
})

test('a quote is one bounded line', () => {
  assert.equal(plainLine('# T\n\n> q\n1. a  `b`'), 'T q a b')
  assert.ok(plainLine('x'.repeat(5000)).length <= 300)
})

test('a refused reply comes back, but not over a newer one', () => {
  replies.restore('t', { itemId: 'a' })
  assert.equal(replies.get('t').itemId, 'a')
  replies.restore('t', { itemId: 'b' })
  assert.equal(replies.get('t').itemId, 'a')
  replies.set('t', null)
  assert.equal(replies.get('t'), null)
})

test('the swipe: to the right only, scrolling wins when unclear', () => {
  assert.equal(gestureOf(5, 2), null)
  assert.equal(gestureOf(20, 5), 'swipe')
  assert.equal(gestureOf(20, 18), null)
  assert.equal(gestureOf(8, 14), 'scroll')
  assert.equal(gestureOf(-14, 0), 'scroll')
  assert.equal(pulled(-5), 0)
  assert.equal(pulled(ARM), ARM)
  assert.equal(pulled(900), PULL)
})
