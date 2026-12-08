// Browser WebRTC client for GPT-Live via the hub's SDP proxy:
//   POST   /api/chat/voice/session  { threadId, sdp } -> { callId, sdp }
//   DELETE /api/chat/voice/{callId}
//
// iOS Safari rules:
// - Call getUserMedia (echoCancellation, noiseSuppression, autoGainControl)
//   and create/unlock <audio playsinline> synchronously inside the tap handler,
//   before any await.
// - Hold a Screen Wake Lock during the call when supported.
// - Spoken requests go to the Conductor at once; live captions, activity lines,
//   and short earcons give ambient feedback without a phone-call ritual.
// - The speaker button switches the audio output where the browser allows
//   it (setSinkId); elsewhere the system picks.
// - Return to sleep automatically after IDLE_HANGUP_MS (or WAKE_IDLE_MS) of silence.

import { DeviceError, refusalWords } from '../devices/api.js'
import { IDLE_HANGUP_MS, applyVoiceEvent, initialVoiceState } from './conductor.js'
import { createEarconPlayer } from './earcons.js'

function waitForIceGathering(pc, timeoutMs = 1500) {
  if (!pc || pc.iceGatheringState === 'complete') return Promise.resolve()
  return new Promise((resolve) => {
    let done = false
    const finish = () => {
      if (done) return
      done = true
      clearTimeout(timer)
      pc.removeEventListener?.('icegatheringstatechange', onChange)
      resolve()
    }
    const onChange = () => {
      if (pc.iceGatheringState === 'complete') finish()
    }
    const timer = setTimeout(finish, timeoutMs)
    pc.addEventListener?.('icegatheringstatechange', onChange)
  })
}

/**
 * Creates a page-scoped voice call controller.
 * Every browser API is injectable for deterministic unit & Playwright tests.
 */
export function createVoiceClient({
  socket = null,
  fetchImpl = (...a) => globalThis.fetch(...a),
  mediaDevices = globalThis.navigator?.mediaDevices ?? null,
  RTCPeerConnectionCtor = globalThis.RTCPeerConnection ?? null,
  wakeLockApi = globalThis.navigator?.wakeLock ?? null,
  createAudio = () => {
    if (typeof document === 'undefined') return null
    const a = document.createElement('audio')
    a.autoplay = true
    a.playsInline = true
    a.setAttribute('playsinline', '')
    return a
  },
  idleMs = IDLE_HANGUP_MS,
  now = () => Date.now(),
  earcons = null,
  AudioContextCtor = globalThis.AudioContext || globalThis.webkitAudioContext || null,
} = {}) {
  let state = initialVoiceState()
  const listeners = new Set()
  const levelListeners = new Set()
  const earconPlayer = earcons === false ? null : (earcons ?? createEarconPlayer({ now }))
  let pc = null
  let localStream = null
  let audioEl = null
  let wakeLock = null
  let idleTimer = null
  let activeIdleMs = idleMs
  let unlisten = null
  let meterCtx = null
  let localAnalyser = null
  let remoteAnalyser = null
  let meterTimer = null

  const emit = () => {
    for (const fn of listeners) fn(state)
  }
  const emitLevel = (v) => {
    for (const fn of levelListeners) fn(v)
  }
  const setState = (next) => {
    const prev = state
    state = typeof next === 'function' ? next(state) : next
    if (state !== prev) {
      earconPlayer?.onVoiceChange?.(prev, state)
    }
    emit()
  }

  const stopMeter = () => {
    clearInterval(meterTimer)
    meterTimer = null
    localAnalyser = null
    remoteAnalyser = null
    if (meterCtx) {
      try {
        meterCtx.close?.()?.catch?.(() => {})
      } catch {
        // ignore
      }
      meterCtx = null
    }
    emitLevel(0)
  }

  const ensureMeterCtx = () => {
    if (meterCtx) return meterCtx
    if (typeof AudioContextCtor !== 'function') return null
    try {
      meterCtx = new AudioContextCtor()
      if (meterCtx.state === 'suspended') meterCtx.resume?.().catch?.(() => {})
      return meterCtx
    } catch {
      meterCtx = null
      return null
    }
  }

  const attachMeterStream = (stream, which) => {
    if (!stream || !state.active) return
    const ctx = ensureMeterCtx()
    if (!ctx || typeof ctx.createMediaStreamSource !== 'function' || typeof ctx.createAnalyser !== 'function') return
    try {
      const src = ctx.createMediaStreamSource(stream)
      const analyser = ctx.createAnalyser()
      analyser.fftSize = 256
      analyser.smoothingTimeConstant = 0.72
      src.connect(analyser)
      if (which === 'remote') remoteAnalyser = analyser
      else localAnalyser = analyser
      if (!meterTimer) {
        const buf = new Uint8Array(256)
        meterTimer = setInterval(() => {
          if (!state.active || levelListeners.size === 0) return
          const activeAnalyser = state.state === 'speaking' && remoteAnalyser ? remoteAnalyser : !state.muted ? localAnalyser : null
          if (!activeAnalyser) {
            emitLevel(0)
            return
          }
          try {
            activeAnalyser.getByteTimeDomainData(buf)
            let sum = 0
            for (let i = 0; i < buf.length; i++) {
              const v = (buf[i] - 128) / 128
              sum += v * v
            }
            const rms = Math.sqrt(sum / buf.length)
            emitLevel(Math.min(1, Math.sqrt(rms * 5)))
          } catch {
            emitLevel(0)
          }
        }, 55)
      }
    } catch {
      // Fake or non-WebAudio stream (tests): quiet fallback to CSS animations.
    }
  }

  const clearIdle = () => {
    clearTimeout(idleTimer)
    idleTimer = null
  }
  const bumpIdle = () => {
    clearIdle()
    if (!state.active || !(activeIdleMs > 0)) return
    idleTimer = setTimeout(() => {
      hangUp('idle')
    }, activeIdleMs)
  }

  const releaseMedia = () => {
    clearIdle()
    stopMeter()
    if (pc) {
      try {
        pc.close()
      } catch {
        // ignore
      }
      pc = null
    }
    if (localStream) {
      for (const track of localStream.getTracks?.() ?? []) {
        try {
          track.stop()
        } catch {
          // ignore
        }
      }
      localStream = null
    }
    if (audioEl) {
      try {
        audioEl.srcObject = null
      } catch {
        // ignore
      }
      audioEl = null
    }
    if (wakeLock) {
      try {
        wakeLock.release?.()
      } catch {
        // ignore
      }
      wakeLock = null
    }
  }

  if (socket?.listen) {
    unlisten = socket.listen((frame) => {
      if (
        !frame ||
        (frame.type !== 'voice.state' &&
          frame.type !== 'voice.caption' &&
          frame.type !== 'voice.activity' &&
          frame.type !== 'conductor.notice' &&
          frame.type !== 'conductor.focus')
      ) {
        return
      }
      const next = applyVoiceEvent(state, frame, now())
      if (next === state) return
      setState(next)
      if (
        frame.type === 'voice.caption' ||
        frame.type === 'voice.activity' ||
        (frame.type === 'voice.state' && frame.state !== 'ended')
      ) {
        bumpIdle()
      }
      if (frame.type === 'voice.state' && frame.state === 'ended') {
        releaseMedia()
      }
    })
  }

  /**
   * Starts a voice call to the Conductor thread.
   * Call this directly from a click/tap handler so getUserMedia + <audio playsinline>
   * run synchronously in the user gesture (required by iOS Safari).
   *
   * `resolveThread` may be a string threadId or an async function returning a threadId.
   */
  function startCall(resolveThread, { idleMs: callIdle, woken = false } = {}) {
    if (state.active) return Promise.resolve()
    // A woken call (wake mode) returns to sleep sooner when it falls quiet.
    activeIdleMs = callIdle > 0 ? callIdle : idleMs

    // 1. Synchronously unlock <audio playsinline> & start getUserMedia BEFORE any await (iOS Safari).
    const audio = createAudio()
    audioEl = audio
    if (audio && typeof audio.play === 'function') {
      try {
        Promise.resolve(audio.play()).catch(() => {})
      } catch {
        // ignore autoplay pre-unlock rejection
      }
    }

    if (!mediaDevices?.getUserMedia) {
      setState((s) => ({ ...s, active: false, state: 'idle', error: { message: 'Microphone access is not available in this browser.', code: '' } }))
      return Promise.resolve()
    }
    if (!RTCPeerConnectionCtor) {
      setState((s) => ({ ...s, active: false, state: 'idle', error: { message: 'WebRTC is not available in this browser.', code: '' } }))
      return Promise.resolve()
    }

    const micPromise = mediaDevices.getUserMedia({
      audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
    })

    setState((s) => ({
      ...s,
      active: true,
      callId: '',
      threadId: typeof resolveThread === 'string' ? resolveThread : s.threadId,
      state: 'connecting',
      muted: false,
      woken: Boolean(woken),
      startedAt: now(),
      reason: '',
      error: null,
      caption: null,
      captions: [],
      activity: null,
      outputs: [],
      outputId: '',
    }))

    return (async () => {
      try {
        const [stream, threadId] = await Promise.all([
          micPromise,
          typeof resolveThread === 'function' ? resolveThread() : Promise.resolve(resolveThread),
        ])
        if (!state.active) {
          // Hung up while connecting.
          for (const t of stream.getTracks?.() ?? []) t.stop()
          return
        }
        if (!threadId) throw new Error('Could not find or create the Conductor chat.')
        localStream = stream
        attachMeterStream(stream, 'local')
        setState((s) => ({ ...s, threadId }))

        const conn = new RTCPeerConnectionCtor()
        pc = conn
        for (const track of stream.getTracks?.() ?? []) {
          conn.addTrack?.(track, stream)
        }
        // GPT-Live requires the oai-events data channel in the SDP offer.
        conn.createDataChannel?.('oai-events')
        conn.ontrack = (e) => {
          if (e?.streams?.[0]) {
            attachMeterStream(e.streams[0], 'remote')
          }
          if (audioEl && e?.streams?.[0]) {
            audioEl.srcObject = e.streams[0]
            try {
              Promise.resolve(audioEl.play?.()).catch(() => {})
            } catch {
              // ignore
            }
          }
        }
        conn.onconnectionstatechange = () => {
          if (conn.connectionState === 'failed' || conn.connectionState === 'disconnected') {
            hangUp('error')
          }
        }

        const offer = await conn.createOffer()
        await conn.setLocalDescription(offer)
        await waitForIceGathering(conn)
        const sdp = conn.localDescription?.sdp || offer?.sdp || ''

        let res
        try {
          res = await fetchImpl('/api/chat/voice/session', {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
            body: JSON.stringify({ threadId, sdp }),
          })
        } catch {
          throw new DeviceError(0, '', 'Papaya could not be reached.')
        }
        let data = null
        try {
          data = await res.json()
        } catch {
          data = null
        }
        if (!res.ok) {
          const code = typeof data?.code === 'string' ? data.code : ''
          const said = typeof data?.error === 'string' ? data.error.trim() : ''
          const msg = said || (res.status >= 500 ? `Could not start the call (${res.status}).` : refusalWords(code))
          throw new DeviceError(res.status, code, msg)
        }
        if (!state.active) {
          // User hung up while POST was in flight; clean up server-side call too.
          if (data?.callId) fetchImpl(`/api/chat/voice/${encodeURIComponent(data.callId)}`, { method: 'DELETE', credentials: 'same-origin' }).catch(() => {})
          releaseMedia()
          return
        }
        if (data?.sdp) {
          await conn.setRemoteDescription({ type: 'answer', sdp: data.sdp })
        }

        // Request Screen Wake Lock while on a call (progressive enhancement).
        if (wakeLockApi?.request) {
          wakeLockApi
            .request('screen')
            .then((lock) => {
              if (state.active) wakeLock = lock
              else lock?.release?.()
            })
            .catch(() => {})
        }

        setState((s) => ({
          ...s,
          active: true,
          callId: data?.callId || s.callId,
          state: s.state === 'connecting' ? 'listening' : s.state,
          startedAt: now(), // the timer runs from the answer, as on a phone
          error: null,
        }))
        bumpIdle()
        loadOutputs()
      } catch (err) {
        releaseMedia()
        const code = err?.code || ''
        const message =
          err?.name === 'NotAllowedError'
            ? 'Microphone permission was denied. Allow microphone access to call the Conductor.'
            : err?.message || 'Could not start the call.'
        setState((s) => ({
          ...s,
          active: false,
          callId: '',
          state: 'idle',
          caption: null,
          error: { message, code },
        }))
      }
    })()
  }

  function toggleMute() {
    if (!state.active) return
    const nextMuted = !state.muted
    for (const track of localStream?.getAudioTracks?.() ?? localStream?.getTracks?.() ?? []) {
      track.enabled = !nextMuted
    }
    setState((s) => ({ ...s, muted: nextMuted }))
  }

  async function hangUp(reason = 'you') {
    const callId = state.callId
    releaseMedia()
    setState((s) => ({
      ...s,
      active: false,
      callId: '',
      state: 'ended',
      muted: false,
      woken: false,
      reason,
      caption: null,
      captions: [],
      activity: null,
      error: reason === 'error' ? { message: 'Voice session disconnected.', code: '' } : null,
    }))
    if (callId) {
      try {
        await fetchImpl(`/api/chat/voice/${encodeURIComponent(callId)}`, {
          method: 'DELETE',
          credentials: 'same-origin',
        })
      } catch {
        // best effort
      }
    }
  }

  const canPickOutput = () => Boolean(audioEl && typeof audioEl.setSinkId === 'function' && mediaDevices?.enumerateDevices)

  /** Lists the audio outputs (speaker, headphones, AirPods) when the browser can switch them. */
  async function loadOutputs() {
    if (!canPickOutput()) return
    try {
      const all = await mediaDevices.enumerateDevices()
      const outputs = all
        .filter((d) => d.kind === 'audiooutput' && d.deviceId && d.deviceId !== 'default' && d.deviceId !== 'communications')
        .map((d, i) => ({ id: d.deviceId, label: (d.label || '').trim() || `Speaker ${i + 1}` }))
      if (state.active) setState((s) => ({ ...s, outputs }))
    } catch {
      // the system default stays
    }
  }

  /** Switches the call's audio to the next output (default, then each device). */
  async function nextOutput() {
    if (!state.active || !canPickOutput()) return
    const ids = ['', ...(state.outputs ?? []).map((o) => o.id)]
    if (ids.length < 2) return
    const next = ids[(ids.indexOf(state.outputId) + 1) % ids.length]
    try {
      await audioEl.setSinkId(next)
      setState((s) => ({ ...s, outputId: next }))
    } catch {
      // the browser refused that device; keep the current one
    }
  }

  function dismissError() {
    setState((s) => ({ ...s, error: null, state: s.active ? s.state : 'idle' }))
  }

  function dismissNotice(id) {
    setState((s) => ({ ...s, notices: s.notices.filter((n) => n.id !== id) }))
  }

  return {
    getState: () => state,
    subscribe: (fn) => {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    subscribeLevel: (fn) => {
      levelListeners.add(fn)
      return () => levelListeners.delete(fn)
    },
    startCall,
    toggleMute,
    hangUp,
    nextOutput,
    dismissError,
    dismissNotice,
    dispose: () => {
      unlisten?.()
      releaseMedia()
      listeners.clear()
      levelListeners.clear()
    },
  }
}
