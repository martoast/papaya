import { test } from 'node:test'
import assert from 'node:assert/strict'
import { agentName, agentWord, modelWord, providerOf } from './agentWords.js'

test('agents and models in words', () => {
  assert.equal(agentWord('codex'), 'GPT')
  assert.equal(agentWord('claude'), 'Claude')
  assert.equal(providerOf('codex'), 'openai')
  assert.equal(providerOf('antigravity'), 'gemini')
  assert.equal(modelWord('gpt-6-astra'), 'GPT-6 Astra')
  assert.equal(modelWord('gpt-5.1'), 'GPT-5.1')
  assert.equal(modelWord('claude-opus-5-5'), 'Opus 5.5')
  assert.equal(modelWord('default'), '')
  assert.equal(agentName({ agent: 'claude', model: 'claude-opus-5-5' }), 'Claude · Opus 5.5')
  assert.equal(agentName({ agent: 'codex', model: 'gpt-6-astra' }), 'GPT-6 Astra')
  assert.equal(agentName({ agent: 'codex' }), 'GPT')
})
