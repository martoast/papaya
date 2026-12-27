import { test } from 'node:test'
import assert from 'node:assert/strict'
import { modelName } from './modelName.js'

test('a resolved model id reads by its family and version; anything else is its id', () => {
  assert.equal(modelName('claude-opus-5-5'), 'Opus 5.5')
  assert.equal(modelName('claude-sonnet-5-5'), 'Sonnet 5.5')
  assert.equal(modelName('claude-haiku-5'), 'Haiku 5')
  assert.equal(modelName('claude-fable-5-2'), 'Fable 5.2')
  assert.equal(modelName('claude-opus'), 'Opus')
  assert.equal(modelName('claude-opus-5-5-20261101'), 'Opus 5.5')
  assert.equal(modelName('gpt-x'), 'gpt-x')
  assert.equal(modelName(''), '')
})
