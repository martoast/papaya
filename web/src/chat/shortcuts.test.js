import { test } from 'node:test'
import assert from 'node:assert/strict'
import { BINDINGS, keyLabel, shortcutLabel, matches } from './shortcuts.js'

test('labels come from the table, per platform', () => {
  assert.equal(shortcutLabel('stop', true), '⌘.')
  assert.equal(shortcutLabel('stop', false), 'Ctrl+.')
  assert.equal(shortcutLabel('model', true), '⌘⇧M')
  assert.equal(shortcutLabel('model', false), 'Ctrl+Shift+M')
  assert.equal(shortcutLabel('nothing', false), '')
  assert.equal(keyLabel('Shift+Enter', false), 'Shift+Enter')
})

test('keys match their command exactly', () => {
  const ev = (key, mods = {}) => ({ key, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, ...mods })
  assert.equal(matches(ev('Enter'), 'send', false), true)
  assert.equal(matches(ev('Enter', { shiftKey: true }), 'send', false), false)
  assert.equal(matches(ev('Enter', { shiftKey: true }), 'newline', false), true)
  assert.equal(matches(ev('Enter', { ctrlKey: true }), 'send', false), false)
  assert.equal(matches(ev('.', { ctrlKey: true }), 'stop', false), true)
  assert.equal(matches(ev('.', { metaKey: true }), 'stop', true), true)
  assert.equal(matches(ev('.', { ctrlKey: true }), 'stop', true), false)
  assert.equal(matches(ev('M', { ctrlKey: true, shiftKey: true }), 'model', false), true)
})

test('every binding names a command and a key', () => {
  for (const b of BINDINGS) assert.ok(b.command && b.key && b.when)
})
