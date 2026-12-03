import { test } from 'node:test'
import assert from 'node:assert/strict'
import { insertTranscript } from './voiceInsert.js'

test('insertTranscript into empty composer places text and caret at end', () => {
  assert.deepEqual(insertTranscript('', 0, 0, '  hello world  '), { text: 'hello world', caret: 11 })
})

test('insertTranscript appends with a space when text precedes caret', () => {
  assert.deepEqual(insertTranscript('check the logs', 14, 14, 'please'), { text: 'check the logs please', caret: 21 })
})

test('insertTranscript does not double-space after trailing whitespace', () => {
  assert.deepEqual(insertTranscript('check ', 6, 6, 'status'), { text: 'check status', caret: 12 })
})

test('insertTranscript inserts in the middle at the caret with spacing on both sides', () => {
  assert.deepEqual(insertTranscript('fix bug', 3, 3, 'the'), { text: 'fix the bug', caret: 7 })
  assert.deepEqual(insertTranscript('fix the bug', 4, 7, 'that'), { text: 'fix that bug', caret: 8 })
})

test('insertTranscript ignores empty or whitespace-only transcripts', () => {
  assert.deepEqual(insertTranscript('keep me', 4, 4, '   '), { text: 'keep me', caret: 4 })
})
