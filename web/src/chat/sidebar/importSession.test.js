import { test } from 'node:test'
import assert from 'node:assert/strict'
import { agentBadge, importSession, relativeAge, scanSessions, sortForTab } from './importSession.js'

test('scanSessions and importSession call hub routes and propagate session_live metadata', async () => {
  const calls = []
  const fakeFetch = async (url, init) => {
    calls.push([init.method || 'GET', url, init.body ? JSON.parse(init.body) : null])
    if (url.startsWith('/api/chat/sessions/scan')) {
      return { ok: true, status: 200, json: async () => ({ machine: 'hp', sessions: [{ id: 's1', agent: 'claude' }] }) }
    }
    return {
      ok: false,
      status: 409,
      json: async () => ({ code: 'session_live', error: 'still running', livePid: 1234, tmuxSession: 'Neon', tmuxPane: '%2' }),
    }
  }

  const list = await scanSessions('hp', { fetchImpl: fakeFetch })
  assert.equal(list.length, 1)
  assert.equal(calls[0][1], '/api/chat/sessions/scan?machine=hp')

  await assert.rejects(
    importSession({ machine: 'hp', agent: 'claude', sessionId: 's1' }, { fetchImpl: fakeFetch }),
    (err) => err.status === 409 && err.code === 'session_live' && err.livePid === 1234 && err.tmuxSession === 'Neon',
  )
})

test('sortForTab puts matching terminal tab session first', () => {
  const sessions = [
    { id: 's1', tmuxSession: 'Other', updatedAt: 300 },
    { id: 's2', tmuxSession: 'Neon', updatedAt: 100 },
    { id: 's3', tmuxSession: '', updatedAt: 200 },
  ]
  const sorted = sortForTab(sessions, { id: 'tab1', name: 'Neon', host: 'hp' })
  assert.deepEqual(
    sorted.map((s) => s.id),
    ['s2', 's1', 's3'],
  )
  assert.equal(agentBadge('claude'), 'Claude')
  assert.equal(agentBadge('codex'), 'Codex')
  assert.equal(agentBadge('gemini'), 'Gemini')
  assert.equal(relativeAge(1000, 1000 + 5 * 60_000), '5m ago')
})
