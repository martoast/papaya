import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  applyVoiceEvent,
  draftRemaining,
  ensureConductor,
  findConductor,
  formatCallDuration,
  formatCallTimer,
  initialVoiceState,
  pendingApprovals,
  voiceCallEndedWords,
  voiceStateLabel,
} from './conductor.js'
import { createVoiceClient } from './voiceClient.js'
import { neverFolds } from '../rows.js'

test('findConductor and ensureConductor: matches flag or name "Conductor", creates with conductor:true, handles 409', async () => {
  const existing = { id: 't_cond', name: 'Conductor', conductor: true }
  const byName = { id: 't_named', name: 'Conductor' }
  assert.equal(findConductor([{ id: 't_1' }, existing]), existing)
  assert.equal(findConductor([{ id: 't_1' }, byName]), byName)
  assert.equal(findConductor([{ id: 't_1' }]), null)

  // Reuses existing without fetching.
  let fetched = 0
  const r1 = await ensureConductor({
    threads: [existing],
    fetchImpl: async () => {
      fetched++
      throw new Error('should not fetch')
    },
  })
  assert.equal(r1.thread.id, 't_cond')
  assert.equal(r1.created, false)
  assert.equal(fetched, 0)

  // Creates new conductor thread via POST /api/threads with conductor:true.
  const calls = []
  const r2 = await ensureConductor({
    threads: [],
    machines: [{ name: 'hp', online: true }],
    fetchImpl: async (url, init) => {
      calls.push([init.method, url, JSON.parse(init.body)])
      return { ok: true, status: 200, json: async () => ({ id: 't_new_cond', name: 'Conductor', conductor: true }) }
    },
  })
  assert.equal(r2.created, true)
  assert.equal(r2.thread.id, 't_new_cond')
  assert.equal(calls.length, 1)
  assert.equal(calls[0][0], 'POST')
  assert.equal(calls[0][1], '/api/threads')
  assert.equal(calls[0][2].conductor, true)

  // 409 conflict returns existing thread id.
  const r3 = await ensureConductor({
    threads: [],
    machines: [{ name: 'hp', online: true }],
    fetchImpl: async () => ({ ok: false, status: 409, json: async () => ({ threadId: 't_existing_409' }) }),
  })
  assert.equal(r3.created, false)
  assert.equal(r3.thread.id, 't_existing_409')
})

test('formatting and voice_call neverFolds', () => {
  assert.equal(formatCallDuration(45_000), '45s')
  assert.equal(formatCallDuration(192_000), '3m 12s')
  assert.equal(formatCallTimer(65_000), '01:05')
  assert.equal(formatCallTimer(3665_000), '1:01:05')
  assert.equal(voiceStateLabel('listening', false), 'Listening')
  assert.equal(voiceStateLabel('listening', true), 'Muted')
  assert.equal(voiceStateLabel('thinking', false), 'Thinking…')
  assert.equal(voiceStateLabel('paused', false), 'Paused')
  assert.equal(voiceCallEndedWords('idle'), 'ended (idle)')
  assert.equal(voiceCallEndedWords('replaced'), 'moved to another device')
  assert.equal(voiceCallEndedWords('revoked'), 'access revoked')
  assert.equal(voiceCallEndedWords('you'), '')
  assert.equal(draftRemaining(120_000, 5_000), '1:55')
  assert.equal(draftRemaining(5_000, 6_000), '0:00')
  assert.equal(neverFolds({ type: 'voice_call' }, false, false), true)
})

test('applyVoiceEvent reduces voice.state, voice.caption, and conductor.notice', () => {
  let s = initialVoiceState()
  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_1', state: 'listening' }, 1000)
  assert.equal(s.active, true)
  assert.equal(s.callId, 'call_1')
  assert.equal(s.state, 'listening')

  s = applyVoiceEvent(s, { type: 'voice.caption', threadId: 't_c', callId: 'call_1', who: 'you', text: 'Is Neon done?', final: true }, 1001)
  assert.deepEqual(s.caption, { who: 'you', text: 'Is Neon done?', final: true })

  // Ignores events for a different callId.
  const ignored = applyVoiceEvent(s, { type: 'voice.caption', threadId: 't_c', callId: 'call_other', who: 'agent', text: 'Wrong call', final: true }, 1002)
  assert.equal(ignored, s)

  s = applyVoiceEvent(s, { type: 'conductor.notice', threadId: 't_n', about: 'Neon', kind: 'waiting', text: 'Approval needed' }, 1003)
  assert.equal(s.notices.length, 1)
  assert.equal(s.notices[0].about, 'Neon')

  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_1', state: 'ended', reason: 'replaced' }, 1004)
  assert.equal(s.active, false)
  assert.equal(s.caption, null)
  assert.equal(s.error?.message, 'Call moved to another device.')
})

test('pendingApprovals finds threads needing approval', () => {
  const list = pendingApprovals(
    [
      { id: 't1', name: 'Neon', machine: 'hp', attention: { kind: 'approval' } },
      { id: 't2', name: 'Idle', machine: 'hp', status: 'idle' },
      { id: 't3', name: 'Henry2', machine: 'mini', pendingApprovals: 1 },
    ],
    (t) => t.machine,
  )
  assert.deepEqual(list, [
    { threadId: 't1', title: 'Neon', machine: 'hp' },
    { threadId: 't3', title: 'Henry2', machine: 'mini' },
  ])
})

test('createVoiceClient: synchronous iOS getUserMedia + oai-events offer + mute + hangUp + needs_session', async () => {
  const events = []
  let sockHandler = null
  const fakeSocket = {
    listen: (fn) => {
      sockHandler = fn
      return () => {}
    },
  }
  const track = { enabled: true, stopped: false, stop() { this.stopped = true } }
  const fakeStream = { getTracks: () => [track], getAudioTracks: () => [track] }
  let audioPlayCalled = false
  let wakeReleased = false
  const channels = []
  let pcClosed = false
  let remoteAnswer = null

  class FakePC {
    constructor() {
      this.iceGatheringState = 'complete'
      this.localDescription = null
    }
    addTrack() {}
    createDataChannel(name) {
      channels.push(name)
      return { name }
    }
    async createOffer() {
      return { type: 'offer', sdp: 'v=0\r\no=offer\r\n' }
    }
    async setLocalDescription(d) {
      this.localDescription = d
    }
    async setRemoteDescription(d) {
      remoteAnswer = d
    }
    close() {
      pcClosed = true
    }
  }

  const fetchCalls = []
  const client = createVoiceClient({
    socket: fakeSocket,
    mediaDevices: {
      getUserMedia: (opts) => {
        events.push(['getUserMedia', opts])
        return Promise.resolve(fakeStream)
      },
    },
    RTCPeerConnectionCtor: FakePC,
    wakeLockApi: {
      request: async () => ({
        release: () => {
          wakeReleased = true
        },
      }),
    },
    createAudio: () => ({
      play: () => {
        audioPlayCalled = true
        return Promise.resolve()
      },
      srcObject: null,
    }),
    fetchImpl: async (url, init) => {
      fetchCalls.push([init.method, url, init.body ? JSON.parse(init.body) : null])
      if (init.method === 'POST') return { ok: true, status: 200, json: async () => ({ callId: 'call_42', sdp: 'v=0\r\no=answer\r\n' }) }
      return { ok: true, status: 204, json: async () => null }
    },
    idleMs: 0,
  })

  // startCall MUST call getUserMedia and unlock audio synchronously before returning the promise.
  const p = client.startCall('t_cond')
  assert.equal(audioPlayCalled, true)
  assert.equal(events[0][0], 'getUserMedia')
  assert.equal(events[0][1].audio.echoCancellation, true)
  await p

  assert.deepEqual(channels, ['oai-events'])
  assert.equal(remoteAnswer?.sdp, 'v=0\r\no=answer\r\n')
  assert.equal(client.getState().active, true)
  assert.equal(client.getState().callId, 'call_42')
  assert.equal(fetchCalls[0][1], '/api/chat/voice/session')
  assert.equal(fetchCalls[0][2].threadId, 't_cond')

  // Live captions from /ws/chat update ephemeral state.
  sockHandler({ type: 'voice.caption', threadId: 't_cond', callId: 'call_42', who: 'agent', text: 'Checking Neon now.', final: false })
  assert.equal(client.getState().caption?.text, 'Checking Neon now.')

  // Mute toggles track.enabled.
  client.toggleMute()
  assert.equal(client.getState().muted, true)
  assert.equal(track.enabled, false)

  // Hang up sends DELETE and cleans up media + wake lock.
  await client.hangUp('you')
  assert.equal(client.getState().active, false)
  assert.equal(track.stopped, true)
  assert.equal(pcClosed, true)
  assert.equal(wakeReleased, true)
  assert.equal(fetchCalls[1][0], 'DELETE')
  assert.equal(fetchCalls[1][1], '/api/chat/voice/call_42')

  // 403 needs_session surfaces code cleanly.
  const client403 = createVoiceClient({
    mediaDevices: { getUserMedia: () => Promise.resolve(fakeStream) },
    RTCPeerConnectionCtor: FakePC,
    createAudio: () => ({ play: () => Promise.resolve() }),
    fetchImpl: async () => ({ ok: false, status: 403, json: async () => ({ code: 'needs_session', error: 'confirm it is you first' }) }),
    idleMs: 0,
  })
  await client403.startCall('t_cond')
  assert.equal(client403.getState().active, false)
  assert.equal(client403.getState().error?.code, 'needs_session')
})

test('voice drafts: voice.draft, voice.draft.closed (sent/discarded/expired/failed), confirmDraft, discardDraft, and revoked', async () => {
  let s = initialVoiceState()
  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_9', state: 'listening' }, 1000)
  s = applyVoiceEvent(
    s,
    { type: 'voice.draft', threadId: 't_c', callId: 'call_9', draftId: 'vd_1', to: 'Conductor', text: 'Ask Henry2 to run tests.', expiresAt: 121_000 },
    1000,
  )
  assert.equal(s.drafts.length, 1)
  assert.equal(s.drafts[0].draftId, 'vd_1')
  assert.equal(s.drafts[0].to, 'Conductor')
  assert.equal(s.drafts[0].text, 'Ask Henry2 to run tests.')

  // Failed draft close removes card and surfaces error.
  s = applyVoiceEvent(s, { type: 'voice.draft.closed', threadId: 't_c', callId: 'call_9', draftId: 'vd_1', state: 'failed', error: 'conductor offline' }, 2000)
  assert.equal(s.drafts.length, 0)
  assert.equal(s.draftAlert?.kind, 'error')
  assert.equal(s.draftAlert?.message, 'conductor offline')

  // Expired draft close removes card and sets info notice.
  s = applyVoiceEvent(s, { type: 'voice.draft', threadId: 't_c', callId: 'call_9', draftId: 'vd_2', to: 'Conductor', text: 'Check status', expiresAt: 2000 }, 2000)
  s = applyVoiceEvent(s, { type: 'voice.draft.closed', threadId: 't_c', callId: 'call_9', draftId: 'vd_2', state: 'expired' }, 3000)
  assert.equal(s.drafts.length, 0)
  assert.equal(s.draftAlert?.kind, 'info')

  // Revoked voice.state ends call, clears drafts, and explains plainly.
  s = applyVoiceEvent(s, { type: 'voice.draft', threadId: 't_c', callId: 'call_9', draftId: 'vd_3', to: 'Conductor', text: 'Still pending', expiresAt: 99_000 }, 3000)
  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_9', state: 'ended', reason: 'revoked' }, 4000)
  assert.equal(s.active, false)
  assert.equal(s.drafts.length, 0)
  assert.match(s.error?.message || '', /revoked|session expired/i)

  // Client confirmDraft & discardDraft HTTP paths (200, 409 draft_changed, 403 needs_session, DELETE 204).
  let sockHandler = null
  const fakeSocket = { listen: (fn) => ((sockHandler = fn), () => {}) }
  const calls = []
  const answers = [
    { ok: false, status: 409, json: async () => ({ code: 'draft_changed', error: 'draft text changed' }) },
    { ok: false, status: 403, json: async () => ({ code: 'needs_session', error: 'confirm it is you first' }) },
    { ok: true, status: 200, json: async () => ({ state: 'sent', runId: 'r_9' }) },
    { ok: true, status: 204, json: async () => null },
  ]
  const client = createVoiceClient({
    socket: fakeSocket,
    fetchImpl: async (url, init) => {
      calls.push([init.method, url, init.body ? JSON.parse(init.body) : null])
      return answers.shift()
    },
    idleMs: 0,
  })
  sockHandler({ type: 'voice.state', threadId: 't_c', callId: 'call_9', state: 'listening' })
  sockHandler({ type: 'voice.draft', threadId: 't_c', callId: 'call_9', draftId: 'vd_a', to: 'Conductor', text: 'Ship it', expiresAt: Date.now() + 60_000 })

  await client.confirmDraft('vd_a')
  assert.equal(client.getState().drafts[0].error?.code, 'draft_changed')
  await client.confirmDraft('vd_a')
  assert.equal(client.getState().drafts[0].error?.code, 'needs_session')
  await client.confirmDraft('vd_a')
  assert.equal(client.getState().drafts.length, 0)
  assert.deepEqual(calls[2], ['POST', '/api/chat/voice/call_9/drafts/vd_a', { text: 'Ship it' }])

  sockHandler({ type: 'voice.draft', threadId: 't_c', callId: 'call_9', draftId: 'vd_b', to: 'Conductor', text: 'Never mind', expiresAt: Date.now() + 60_000 })
  await client.discardDraft('vd_b')
  assert.equal(client.getState().drafts.length, 0)
  assert.deepEqual(calls[3], ['DELETE', '/api/chat/voice/call_9/drafts/vd_b', null])
})
