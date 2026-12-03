import { test } from 'node:test'
import assert from 'node:assert/strict'
import { modelGroups, providerOf, currentProvider } from './modelGroups.js'

test('today: the hello\'s names are one Claude group, with the thread\'s own model in it', () => {
  assert.deepEqual(modelGroups(['default', 'opus', 'sonnet', 'haiku'], 'claude-opus-5-5'), [
    { provider: 'claude', label: 'Claude', models: [{ id: 'opus', label: 'Opus' }, { id: 'sonnet', label: 'Sonnet' }, { id: 'haiku', label: 'Haiku' }, { id: 'claude-opus-5-5', label: 'Opus 5.5' }] },
  ])
  assert.deepEqual(modelGroups([], ''), [{ provider: 'claude', label: 'Claude', models: [] }])
})

test('with providers on the wire: grouped in T3\'s order, only the ready ones, labels from the hub', () => {
  const models = [{ id: 'sonnet', provider: 'claude' }, { id: 'gpt-5-codex', provider: 'openai' }, { id: 'gemini-2.5-pro', provider: 'gemini', label: 'Gemini 2.5 Pro' }]
  const groups = modelGroups(models, '', [{ id: 'gemini', ready: true }, { id: 'claude', ready: true }, { id: 'openai', ready: false }])
  assert.deepEqual(groups.map((g) => g.provider), ['claude', 'gemini'])
  assert.equal(groups[1].models[0].label, 'Gemini 2.5 Pro')
  assert.deepEqual(modelGroups(models, '', [{ id: 'openai', label: 'OpenAI', ready: true }]).map((g) => g.label), ['OpenAI'])
})

test('the provider of a model, and the mark the pill shows', () => {
  assert.equal(providerOf('claude-opus-5-5'), 'claude')
  assert.equal(providerOf('gpt-5-codex'), 'openai')
  assert.equal(providerOf('gemini-2.5-pro'), 'gemini')
  assert.equal(providerOf({ id: 'x', provider: 'gemini' }), 'gemini')
  assert.equal(currentProvider(['opus'], ''), 'claude')
  assert.equal(currentProvider([{ id: 'gpt-5', provider: 'openai' }], 'gpt-5'), 'openai')
})
