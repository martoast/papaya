import { test } from 'node:test'
import assert from 'node:assert/strict'
import { typeLabel, rowText, showsFullText, threadTitle, statusLabel, interruptText } from './rowText.js'

const e = (type, payload, extra = {}) => ({ type, payload, ...extra })

test('typeLabel names rows, and says who sent an agent message', () => {
  assert.equal(typeLabel(e('user_message', { sender: { kind: 'human' } })), 'You')
  assert.equal(typeLabel(e('user_message', { sender: { kind: 'agent', name: 'Atlas' } })), 'From Atlas')
  assert.equal(typeLabel(e('user_message', { sender: { kind: 'agent' } })), 'From an agent')
  assert.equal(typeLabel(e('user_message', { sender: { kind: 'agent', name: 'Atlas', hub: 'vel' } })), 'From Atlas@vel')
  assert.equal(typeLabel(e('user_message', { sender: { kind: 'system' } })), 'Papaya')
  assert.equal(typeLabel(e('assistant_message', {})), 'Assistant')
  assert.equal(typeLabel(e('file_change', {})), 'Edit')
  assert.equal(typeLabel(e('something_new', {})), 'something_new')
})

test('rowText keeps user, assistant and thinking text whole, as given', () => {
  const html = 'Look: <script>alert(1)</script>\n<img src=x onerror=alert(2)>'
  assert.equal(rowText(e('assistant_message', { text: html })), html)
  assert.equal(rowText(e('user_message', { text: 'a\nb' })), 'a\nb')
  assert.equal(rowText(e('reasoning', { text: 'hm' })), 'hm')
  assert.equal(showsFullText(e('assistant_message')), true)
  assert.equal(showsFullText(e('command')), false)
})

test('rowText gives one line for work and status rows', () => {
  assert.equal(rowText(e('command', { input: 'npm test' })), 'npm test')
  assert.equal(rowText(e('file_change', { kind: 'edit', path: 'a.js', additions: 3, deletions: 1 })), 'edit a.js +3 −1')
  assert.equal(rowText(e('file_read', { path: 'a.js', range: '1-20' })), 'a.js 1-20')
  assert.equal(rowText(e('file_read', { path: 'a.js' })), 'a.js')
  assert.equal(rowText(e('search', { tool: 'Grep', pattern: 'TODO' })), 'Grep TODO')
  assert.equal(rowText(e('web', { url: 'https://example.com' })), 'https://example.com')
  assert.equal(rowText(e('tool', { name: 'screenshot', server: 'browser' })), 'browser: screenshot')
  assert.equal(rowText(e('todo_list', { steps: [{ status: 'completed' }, { status: 'pending' }] })), '1 of 2 done')
  assert.equal(rowText(e('plan', { markdown: '\n# Plan\nstep' })), '# Plan')
  assert.equal(rowText(e('subagent', { prompt: 'look\nmore' })), 'look')
  assert.equal(rowText(e('approval', { title: 'Run npm test' })), 'Run npm test')
  assert.equal(rowText(e('question', { questions: [{ question: 'Which?' }] })), 'Which?')
  assert.equal(rowText(e('notice', { text: 'heads up' })), 'heads up')
  assert.equal(rowText(e('error', { message: 'Overloaded', retry: { attempt: 2, max: 5 } })), 'Overloaded (attempt 2 of 5)')
  assert.equal(rowText(e('error', { message: 'Limit' })), 'Limit')
  assert.equal(rowText(e('compaction', { beforeTokens: 180_000, afterTokens: 40_000 })), 'Context compacted 180k → 40k tokens')
  assert.equal(rowText(e('compaction', {})), 'Context compacted')
  assert.equal(
    rowText(e('checkpoint', { files: [{ additions: 100, deletions: 1 }, { additions: 20, deletions: 30 }] })),
    '2 files changed +120 −31',
  )
  assert.equal(rowText(e('interrupt', { done: false })), 'Stopping…')
  assert.equal(rowText(e('interrupt', { done: true })), 'Stopped')
  assert.equal(rowText(e('interrupt', { done: true, forced: true })), 'Force stopped')
  // The hub's items: a Stop is completed when asked; a Force stop runs until its process ends.
  assert.equal(rowText(e('interrupt', { by: 'owner@example.com' }, { status: 'completed' })), 'Stop requested')
  assert.equal(rowText(e('interrupt', { by: 'owner@example.com', forced: true }, { status: 'running' })), 'Force stopping…')
  assert.equal(rowText(e('interrupt', { by: 'owner@example.com', forced: true, done: true }, { status: 'completed' })), 'Force stopped')
  assert.equal(
    rowText(e('interrupt', { by: 'owner@example.com', forced: true }, { status: 'failed' })),
    'Force stop not needed: the process had already ended',
  )
  assert.equal(interruptText(e('interrupt', { by: 'owner@example.com' }, { status: 'completed' }), { who: true }), 'Stop requested by owner@example.com')
  assert.equal(interruptText(e('interrupt', { by: 'you' }, { status: 'completed' }), { who: true }), 'Stop requested')
  assert.equal(interruptText(e('interrupt', { by: 'owner@example.com' }, { status: 'completed' }), { who: true, owner: 'owner@example.com' }), 'Stop requested')
  // An older log without a status: done meant it took effect.
  assert.equal(interruptText(e('interrupt', { by: 'you', done: true }), { who: true }), 'You stopped')
})

test('rowText survives missing or malformed payloads', () => {
  for (const type of ['user_message', 'command', 'file_change', 'todo_list', 'question', 'checkpoint', 'error', 'unknown']) {
    assert.equal(typeof rowText(e(type, null)), 'string', type)
    assert.equal(typeof rowText(e(type, { text: 42, steps: 'x', files: {}, questions: 'q' })), 'string', type)
  }
  assert.equal(rowText(e('assistant_message', { text: { html: '<b>' } })), '')
})

test('threadTitle prefers the agent name, then the title', () => {
  assert.equal(threadTitle({ name: 'Henry', title: 'Fix it' }), 'Henry')
  assert.equal(threadTitle({ name: '', title: 'Fix it' }), 'Fix it')
  assert.equal(threadTitle(null), 'New thread')
})

test('statusLabel says the state in words', () => {
  assert.equal(statusLabel({ status: 'starting', phase: 'launching', agent: 'claude' }), 'Launching Claude')
  assert.equal(statusLabel({ status: 'starting', phase: 'tools' }), 'Loading tools')
  assert.equal(statusLabel({ status: 'starting' }), 'Starting')
  assert.equal(statusLabel({ status: 'running' }), 'Working')
  assert.equal(statusLabel({ status: 'waiting', pendingKind: 'approval' }), 'Needs approval')
  assert.equal(statusLabel({ status: 'waiting', pendingKind: 'question' }), 'Needs an answer')
  assert.equal(statusLabel({ status: 'limited' }), 'Usage limit reached')
  assert.equal(statusLabel({ status: 'idle', offline: true }), 'Idle · machine offline')
  assert.equal(statusLabel(null), '')
})
