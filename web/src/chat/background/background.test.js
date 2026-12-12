import test from 'node:test'
import assert from 'node:assert/strict'
import { backgroundOf, backgroundSummary, since, taskLabel } from './background.js'

test('backgroundOf reads the hub list and nothing else', () => {
  assert.deepEqual(backgroundOf({}), [])
  assert.deepEqual(backgroundOf({ background: null }), [])
  assert.equal(backgroundOf({ background: [{ id: 'b1', kind: 'command' }, null, { kind: 'x' }] }).length, 1)
})

test('one line says what runs', () => {
  assert.equal(backgroundSummary([]), '')
  assert.equal(backgroundSummary([{ id: 'm', kind: 'monitor', description: 'B4 training run' }]), 'Watching in the background · B4 training run')
  assert.equal(backgroundSummary([{ id: 'b', kind: 'command', command: 'npm test' }]), 'Running in the background · npm test')
  assert.equal(
    backgroundSummary([
      { id: 'a', kind: 'command' },
      { id: 'b', kind: 'command' },
      { id: 'c', kind: 'monitor' },
      { id: 'd', kind: 'subagent' },
    ]),
    'In the background: 2 commands, 1 watcher and 1 subagent',
  )
  assert.equal(taskLabel({ kind: 'subagent' }), 'A subagent')
})

test('since counts up', () => {
  assert.equal(since(0), '')
  assert.equal(since(1000, 13000), '12s')
  assert.equal(since(0 + 1, 1 + 4 * 60000), '4m')
  assert.equal(since(1, 1 + 65 * 60000), '1h 5m')
})

test('a swarm (a workflow): its own words, its agents counted', async () => {
  const { backgroundSummary, swarmAgents, taskLabel, taskVerb } = await import('./background.js')
  const wf = { id: 'w', kind: 'workflow', description: 'fast-window', agents: 3, agentsDone: 2 }
  assert.equal(taskVerb(wf), 'Swarm')
  assert.equal(taskLabel(wf), 'fast-window')
  assert.equal(taskLabel({ id: 'x', kind: 'workflow' }), 'A swarm')
  assert.equal(swarmAgents(wf), '3 agents running, 2 done')
  assert.equal(swarmAgents({ agents: 1 }), '1 agent running')
  assert.equal(swarmAgents({}), '')
  assert.equal(swarmAgents({ agents: 0, agentsDone: 2, agentsFailed: 1 }), '2 done, 1 didn\'t finish')
  assert.equal(backgroundSummary([wf]), 'Swarm in the background · fast-window')
  assert.equal(backgroundSummary([wf, { id: 'c', kind: 'command', command: 'ls' }]), 'In the background: 1 command and 1 swarm')
})
