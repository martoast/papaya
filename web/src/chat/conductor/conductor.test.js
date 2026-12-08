import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  applyVoiceEvent,
  callInitials,
  conductorInstances,
  ensureConductor,
  findConductor,
  followUpPrompt,
  formatCallDuration,
  formatCallTimer,
  initialVoiceState,
  noticeBody,
  pendingApprovals,
  voiceActivityLine,
  voiceCallEndedWords,
  voicePresenceState,
  voiceStateLabel,
} from './conductor.js'
import { createVoiceClient } from './voiceClient.js'
import { createEarconPlayer } from './earcons.js'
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
  assert.equal(callInitials('Conductor'), 'C')
  assert.equal(callInitials('henry two'), 'HT')
  assert.equal(callInitials('  '), 'C')
  assert.equal(neverFolds({ type: 'voice_call' }, false, false), true)
})

test('applyVoiceEvent reduces voice.state, voice.caption, voice.activity, and conductor.notice', () => {
  let s = initialVoiceState()
  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_1', state: 'listening' }, 1000)
  assert.equal(s.active, true)
  assert.equal(s.callId, 'call_1')
  assert.equal(s.state, 'listening')

  // Interim caption replaced in-place by final caption; prior turns retained up to 3.
  s = applyVoiceEvent(s, { type: 'voice.caption', threadId: 't_c', callId: 'call_1', who: 'you', text: 'Is Neon', final: false }, 1001)
  assert.equal(s.captions.length, 1)
  s = applyVoiceEvent(s, { type: 'voice.caption', threadId: 't_c', callId: 'call_1', who: 'you', text: 'Is Neon done?', final: true }, 1002)
  assert.deepEqual(s.caption, { who: 'you', text: 'Is Neon done?', final: true })
  assert.equal(s.captions.length, 1)

  // Ignores events for a different callId.
  const ignored = applyVoiceEvent(s, { type: 'voice.caption', threadId: 't_c', callId: 'call_other', who: 'agent', text: 'Wrong call', final: true }, 1002)
  assert.equal(ignored, s)

  // Explicit voice.activity sets the live activity line.
  s = applyVoiceEvent(s, { type: 'voice.activity', threadId: 't_c', callId: 'call_1', kind: 'working', text: 'Sent to the builder…' }, 1002)
  assert.equal(s.activity?.text, 'Sent to the builder…')
  assert.equal(s.activity?.kind, 'working')

  s = applyVoiceEvent(s, { type: 'conductor.notice', threadId: 't_n', about: 'Neon', kind: 'waiting', text: 'Approval needed' }, 1003)
  assert.equal(s.notices.length, 1)
  assert.equal(s.notices[0].about, 'Neon')
  assert.equal(s.activity?.text, 'Neon: Approval needed')

  // A turn of its own, and a turn that ended: news, never 'done'.
  s = applyVoiceEvent(s, { type: 'conductor.notice', threadId: 't_n', about: 'Neon', kind: 'self', runId: 'r-8', text: '' }, 1003)
  assert.equal(s.notices[0].kind, 'self')
  assert.equal(s.activity?.kind, 'info')
  assert.equal(s.activity?.text, 'Neon: Turn of its own')
  s = applyVoiceEvent(s, { type: 'conductor.notice', threadId: 't_n', about: 'Neon', kind: 'done', text: 'On it', working: 'it still has background work running' }, 1003)
  assert.equal(s.activity?.kind, 'info')
  assert.equal(s.activity?.text, 'Neon: On it (still working)')
  s = applyVoiceEvent(s, { type: 'conductor.notice', threadId: 't_n', about: 'Neon', kind: 'failed', runId: 'r-9', text: 'failed: boom' }, 1003)
  assert.equal(s.activity?.kind, 'failed')
  assert.equal(s.activity?.text, 'Neon: failed: boom (in a turn of its own)')
  // The banner shows the same attribution, in a call or not.
  assert.equal(noticeBody(s.notices[0]), 'failed: boom (in a turn of its own)')
  assert.equal(noticeBody({ kind: 'done', text: 'On it', working: 'x' }), 'On it (still working)')

  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_1', state: 'ended', reason: 'replaced' }, 1004)
  assert.equal(s.active, false)
  assert.equal(s.caption, null)
  assert.deepEqual(s.captions, [])
  assert.equal(s.activity, null)
  assert.equal(s.error?.message, 'Call moved to another device.')

  // Clean sleep ending (idle / done) produces no error banner.
  let clean = applyVoiceEvent(initialVoiceState(), { type: 'voice.state', threadId: 't_c', callId: 'call_2', state: 'listening' }, 2000)
  clean = applyVoiceEvent(clean, { type: 'voice.state', threadId: 't_c', callId: 'call_2', state: 'ended', reason: 'idle' }, 3000)
  assert.equal(clean.active, false)
  assert.equal(clean.error, null)
})

test('voicePresenceState and voiceActivityLine derive ambient state and activity cleanly', () => {
  const waking = { ...initialVoiceState(), active: true, state: 'connecting', woken: true, threadId: 't_c' }
  assert.equal(voicePresenceState(waking), 'waking')
  assert.equal(voiceStateLabel('connecting', false, true), 'Waking…')
  assert.equal(voiceActivityLine(waking, [])?.text, 'Heard “Hey Jarvis”')

  const thinking = { ...initialVoiceState(), active: true, state: 'thinking', threadId: 't_c' }
  assert.equal(voiceActivityLine(thinking, [])?.text, 'Working on it…')

  const condWorking = { ...initialVoiceState(), active: true, state: 'listening', threadId: 't_c' }
  assert.equal(voiceActivityLine(condWorking, [{ id: 't_c', name: 'Conductor', conductor: true, status: 'working' }])?.text, 'Working in Conductor…')

  const withApproval = voiceActivityLine(
    condWorking,
    [{ id: 't_b', name: 'Builder', machine: 'hp', attention: { kind: 'approval' } }],
    (t) => t.machine,
  )
  assert.equal(withApproval?.kind, 'waiting')
  assert.match(withApproval?.text || '', /Approval waiting on hp.*Builder/)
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
  const playedEarcons = []
  let tNow = 1000
  const client = createVoiceClient({
    socket: fakeSocket,
    now: () => (tNow += 5000),
    earcons: createEarconPlayer({
      play: (k) => {
        playedEarcons.push(k)
        return true
      },
      now: () => tNow,
    }),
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

  // Live captions, thinking -> working earcon; a watch notice plays no done earcon.
  sockHandler({ type: 'voice.state', threadId: 't_cond', callId: 'call_42', state: 'thinking' })
  sockHandler({ type: 'voice.caption', threadId: 't_cond', callId: 'call_42', who: 'agent', text: 'Checking Neon now.', final: false })
  assert.equal(client.getState().caption?.text, 'Checking Neon now.')
  sockHandler({ type: 'conductor.notice', threadId: 't_neon', about: 'Neon', kind: 'done', text: 'Tests passed' })

  // Mute toggles track.enabled.
  client.toggleMute()
  assert.equal(client.getState().muted, true)
  assert.equal(track.enabled, false)

  // Hang up sends DELETE, plays sleep earcon, and cleans up media + wake lock without showing an error.
  await client.hangUp('idle')
  assert.equal(client.getState().active, false)
  assert.equal(client.getState().error, null)
  assert.equal(track.stopped, true)
  assert.equal(pcClosed, true)
  assert.equal(wakeReleased, true)
  assert.equal(fetchCalls[1][0], 'DELETE')
  assert.equal(fetchCalls[1][1], '/api/chat/voice/call_42')
  assert.deepEqual(playedEarcons, ['working', 'sleep'])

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

test('no drafts any more: draft frames are ignored, a revoked call ends plainly, the speaker switches outputs', async () => {
  let s = initialVoiceState()
  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_9', state: 'listening' }, 1000)
  const same = applyVoiceEvent(s, { type: 'voice.draft', threadId: 't_c', callId: 'call_9', draftId: 'vd_1', text: 'x' }, 1000)
  assert.equal(same, s, 'a voice.draft frame changed the state')
  assert.equal('drafts' in s, false)
  s = applyVoiceEvent(s, { type: 'voice.state', threadId: 't_c', callId: 'call_9', state: 'ended', reason: 'revoked' }, 4000)
  assert.equal(s.active, false)
  assert.match(s.error?.message || '', /revoked|session expired/i)

  // The speaker button: default -> each output -> default, via setSinkId.
  const sinks = []
  const audio = { play: async () => {}, setSinkId: async (id) => sinks.push(id), srcObject: null }
  const fakeTrack = { enabled: true, stop() {} }
  const stream = { getTracks: () => [fakeTrack], getAudioTracks: () => [fakeTrack] }
  class FakePC {
    addTrack() {}
    createDataChannel() {}
    async createOffer() {
      return { type: 'offer', sdp: 'v=0' }
    }
    async setLocalDescription() {}
    async setRemoteDescription() {}
    close() {}
  }
  FakePC.prototype.iceGatheringState = 'complete'
  const client = createVoiceClient({
    fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({ callId: 'call_s', sdp: 'v=0' }) }),
    mediaDevices: {
      getUserMedia: async () => stream,
      enumerateDevices: async () => [
        { kind: 'audioinput', deviceId: 'mic' },
        { kind: 'audiooutput', deviceId: 'default', label: 'Default' },
        { kind: 'audiooutput', deviceId: 'spk', label: 'MacBook Speakers' },
        { kind: 'audiooutput', deviceId: 'pods', label: 'AirPods' },
      ],
    },
    RTCPeerConnectionCtor: FakePC,
    createAudio: () => audio,
    idleMs: 0,
  })
  await client.startCall('t_c')
  for (let i = 0; i < 20 && client.getState().outputs.length === 0; i++) await new Promise((r) => setTimeout(r, 5))
  assert.equal(client.getState().callId, 'call_s')
  assert.deepEqual(client.getState().outputs.map((o) => o.label), ['MacBook Speakers', 'AirPods'])
  await client.nextOutput()
  await client.nextOutput()
  await client.nextOutput()
  assert.deepEqual(sinks, ['spk', 'pods', ''])
  assert.equal(client.getState().outputId, '')
  client.dispose()
})

test('conductorInstances: a Conductor is offered Claude accounts only; other chats every provider', () => {
  const all = [{ driver: 'claude', account: '' }, { driver: 'codex', account: 'a1' }, { driver: 'gemini', account: 'a2' }, { driver: 'claude', account: 'hub:acct_1' }]
  assert.deepEqual(conductorInstances({ conductor: true }, all).map((i) => i.driver), ['claude', 'claude'])
  assert.equal(conductorInstances({ name: 'Robin' }, all), all)
})

test('conductor.focus and conductor.notice followUp / targetThreadId reduce cleanly', () => {
  let s = applyVoiceEvent(initialVoiceState(), { type: 'voice.state', threadId: 't_c', callId: 'call_1', state: 'listening' }, 1000)

  s = applyVoiceEvent(
    s,
    { type: 'conductor.notice', threadId: 't_c', targetThreadId: 't_neon', about: 'Neon', kind: 'done', text: 'UI ready', followUp: 'tell Henry to deploy' },
    1005,
  )
  assert.equal(s.notices[0].targetThreadId, 't_neon')
  assert.equal(s.notices[0].followUp, 'tell Henry to deploy')
  assert.equal(s.activity?.threadId, 't_neon')
  assert.equal(s.activity?.followUp, 'tell Henry to deploy')
  assert.equal(followUpPrompt(s.notices[0]), 'Neon finished — go ahead: tell Henry to deploy')

  s = applyVoiceEvent(s, { type: 'conductor.focus', kind: 'chat', threadId: 't_neon', name: 'Neon' }, 1010)
  assert.equal(s.focusEvent?.kind, 'chat')
  assert.equal(s.focusEvent?.threadId, 't_neon')
  assert.equal(s.activity?.text, 'Opened Neon')
})
