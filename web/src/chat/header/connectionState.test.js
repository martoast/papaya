import { test } from 'node:test'
import assert from 'node:assert/strict'
import { connectionState } from './connectionState.js'

test('the connection says one thing, in T3 words, or nothing', () => {
  assert.equal(connectionState('unreachable', true, true), 'Offline')
  assert.equal(connectionState('reconnecting', true, true), 'Reconnecting…')
  assert.equal(connectionState('connecting', false, false), 'Loading messages…')
  assert.equal(connectionState('open', false, false), 'Loading messages…')
  assert.equal(connectionState('open', true, false), 'Syncing messages…')
  assert.equal(connectionState('open', true, true), null)
})
