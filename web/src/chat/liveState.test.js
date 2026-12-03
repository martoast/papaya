import { test } from 'node:test'
import assert from 'node:assert/strict'
import { tabIdFor, sessionFor, recallChatTabs, rememberChatTabs, recentThreads } from './liveState.js'

const mem = () => {
  const m = new Map()
  return { m, getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, v) }
}

test('a chat tab is one per thread, named after it, on the machine name it was started on', () => {
  assert.equal(tabIdFor('t_1'), 'chat:t_1')
  assert.deepEqual(sessionFor({ id: 't_1', name: 'Echo', machine: 'node:abc', sshUser: 'dev' }, 'hub'), { id: 'chat:t_1', kind: 'chat', threadId: 't_1', name: 'Echo', host: 'hub', user: 'dev' })
  // The verified identity key says nothing to a person: not shown.
  assert.equal(sessionFor({ id: 't_1', machine: 'node:abc' }).host, 'chat')
  // Only the hub's machineName names it; the machine field never does.
  assert.equal(sessionFor({ id: 't_1', machine: 'laptop' }).host, 'chat')
  assert.equal(sessionFor({ id: 't_1', machine: 'node:abc', machineName: 'laptop' }).host, 'laptop')
  assert.equal(sessionFor({ id: 't_1', title: 'Fix it' }).name, 'Fix it')
  assert.equal(sessionFor({ id: 't_1' }).name, 'Chat')
})

test('open chat tabs are remembered in order, terminals left out, and read back', () => {
  const s = mem()
  const tabs = [
    { kind: 'chat', session: { threadId: 't_2', host: 'hub' } },
    { session: { id: 'term', host: 'hub' } },
    { kind: 'chat', session: { threadId: 't_1', host: 'chat' } },
  ]
  assert.deepEqual(rememberChatTabs(tabs, s), [{ threadId: 't_2', host: 'hub' }, { threadId: 't_1', host: 'chat' }])
  assert.deepEqual(recallChatTabs(s), [{ threadId: 't_2', host: 'hub' }, { threadId: 't_1', host: 'chat' }])
  s.m.set('papaya.chat.tabs.v1', '{"not": "a list"}')
  assert.deepEqual(recallChatTabs(s), [])
  s.m.set('papaya.chat.tabs.v1', '[{"threadId": ""}, {"x": 1}, {"threadId": "t_3"}]')
  assert.deepEqual(recallChatTabs(s), [{ threadId: 't_3' }])
  const broken = { getItem: () => { throw new Error('denied') }, setItem: () => { throw new Error('denied') } }
  assert.deepEqual(recallChatTabs(broken), [])
  rememberChatTabs(tabs, broken)
})

test('the threads offered under + are the newest, archived ones left out', () => {
  const ts = [
    { id: 'a', updatedAt: 1 },
    { id: 'b', updatedAt: 3 },
    { id: 'c', updatedAt: 2, archivedAt: 5 },
    { id: 'd', updatedAt: 2 },
  ]
  assert.deepEqual(recentThreads(ts).map((t) => t.id), ['b', 'd', 'a'])
  assert.deepEqual(recentThreads(ts, 1).map((t) => t.id), ['b'])
  assert.deepEqual(recentThreads(undefined), [])
})
