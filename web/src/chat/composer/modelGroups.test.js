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

test('a Codex chat offers GPT models under its mark; a Gemini chat Gemini models; never Claude in either', async () => {
  const { modelGroups, currentProvider, KNOWN_MODELS } = await import('./modelGroups.js')
  const claudeNames = ['claude-opus-5-5', 'claude-sonnet-5-5']
  const codex = modelGroups(claudeNames, '', null, 'codex')
  assert.equal(codex.length, 1)
  assert.equal(codex[0].provider, 'openai')
  assert.equal(codex[0].label, 'GPT')
  assert.deepEqual(codex[0].models.map((m) => m.id), KNOWN_MODELS.openai.map((m) => m.id))
  assert.equal(currentProvider(claudeNames, 'default', null, 'codex'), 'openai')
  const gem = modelGroups(claudeNames, 'gemini-4-neon-high', null, 'gemini')
  assert.equal(gem[0].provider, 'gemini')
  assert.ok(gem[0].models.some((m) => m.id === 'gemini-4-neon-high'))
  assert.equal(currentProvider(claudeNames, '', null, 'gemini'), 'gemini')
  // A model the machine reports for the chat's provider wins over the built-in list.
  assert.deepEqual(modelGroups(['gpt-7-new', ...claudeNames], '', null, 'codex')[0].models.map((m) => m.id), ['gpt-7-new'])
  // A Claude chat is unchanged.
  assert.equal(currentProvider(claudeNames, '', null, 'claude'), 'claude')
})
