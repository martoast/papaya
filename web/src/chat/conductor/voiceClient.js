// Browser WebRTC client for GPT-Live via the hub's SDP proxy:
//   POST   /api/chat/voice/session  { threadId, sdp } -> { callId, sdp }
//   DELETE /api/chat/voice/{callId}
//
// iOS Safari rules:
// - Call getUserMedia (echoCancellation, noiseSuppression, autoGainControl)
//   and create/unlock <audio playsinline> synchronously inside the tap handler,
//   before any await.
// - Hold a Screen Wake Lock during the call when supported.
// - Surface 403 needs_session cleanly so CallBar renders ConfirmStep inline.
// - Hang up automatically after IDLE_HANGUP_MS of silence.

import { DeviceError, refusalWords } from '../devices/api.js'
import { IDLE_HANGUP_MS, applyVoiceEvent, initialVoiceState } from './conductor.js'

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
} = {}) {
  let state = initialVoiceState()
  const listeners = new Set()
  let pc = null
  let localStream = null
  let audioEl = null
  let wakeLock = null
  let idleTimer = null
  let unlisten = null

  const emit = () => {
    for (const fn of listeners) fn(state)
  }
  const setState = (next) => {
    state = typeof next === 'function' ? next(state) : next
    emit()
  }

  const clearIdle = () => {
    clearTimeout(idleTimer)
    idleTimer = null
  }
  const bumpIdle = () => {
    clearIdle()
    if (!state.active || !(idleMs > 0)) return
    idleTimer = setTimeout(() => {
      hangUp('idle')
    }, idleMs)
  }

  const releaseMedia = () => {
    clearIdle()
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
          frame.type !== 'voice.draft' &&
          frame.type !== 'voice.draft.closed' &&
          frame.type !== 'conductor.notice')
      ) {
        return
      }
      const next = applyVoiceEvent(state, frame, now())
      if (next === state) return
      setState(next)
      if (frame.type === 'voice.caption' || frame.type === 'voice.draft' || (frame.type === 'voice.state' && frame.state !== 'ended')) {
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
  function startCall(resolveThread) {
    if (state.active) return Promise.resolve()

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
      startedAt: now(),
      reason: '',
      error: null,
      caption: null,
      drafts: [],
      draftAlert: null,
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
        setState((s) => ({ ...s, threadId }))

        const conn = new RTCPeerConnectionCtor()
        pc = conn
        for (const track of stream.getTracks?.() ?? []) {
          conn.addTrack?.(track, stream)
        }
        // GPT-Live requires the oai-events data channel in the SDP offer.
        conn.createDataChannel?.('oai-events')
        conn.ontrack = (e) => {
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
          error: null,
        }))
        bumpIdle()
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
      reason,
      caption: null,
      drafts: [],
      draftAlert: null,
      error: reason === 'idle' ? { message: 'Call ended after 8 minutes of silence.', code: '' } : reason === 'error' ? { message: 'Call disconnected.', code: '' } : null,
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

  const updateDraft = (draftId, patch) => {
    setState((s) => ({
      ...s,
      drafts: (s.drafts ?? []).map((d) => (d.draftId === draftId ? { ...d, ...patch } : d)),
    }))
  }

  /** Confirm and send a spoken draft with the exact text shown on screen. */
  async function confirmDraft(draftId) {
    const draft = (state.drafts ?? []).find((d) => d.draftId === draftId)
    if (!draft || draft.busy) return
    const callId = draft.callId || state.callId
    if (!callId) return
    updateDraft(draftId, { busy: 'send', error: null })
    let res
    try {
      res = await fetchImpl(`/api/chat/voice/${encodeURIComponent(callId)}/drafts/${encodeURIComponent(draftId)}`, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ text: draft.text }),
      })
    } catch {
      updateDraft(draftId, { busy: '', error: { message: 'Papaya could not be reached.', code: '' } })
      return
    }
    let data = null
    if (res.status !== 204) {
      try {
        data = await res.json()
      } catch {
        data = null
      }
    }
    if (res.ok) {
      setState((s) => ({
        ...s,
        drafts: (s.drafts ?? []).filter((d) => d.draftId !== draftId),
        draftAlert: s.draftAlert?.draftId === draftId ? null : s.draftAlert,
      }))
      return
    }
    const code = typeof data?.code === 'string' ? data.code : ''
    const said = typeof data?.error === 'string' ? data.error.trim() : ''
    if (res.status === 404) {
      setState((s) => ({
        ...s,
        drafts: (s.drafts ?? []).filter((d) => d.draftId !== draftId),
        draftAlert: { kind: 'info', message: said || 'That draft is no longer available.', draftId },
      }))
      return
    }
    const msg =
      said ||
      (code === 'draft_changed'
        ? 'That draft changed before it was sent.'
        : res.status >= 500
          ? `Could not send draft (${res.status}).`
          : refusalWords(code))
    updateDraft(draftId, { busy: '', error: { message: msg, code } })
  }

  /** Discard a spoken draft without sending it. */
  async function discardDraft(draftId) {
    const draft = (state.drafts ?? []).find((d) => d.draftId === draftId)
    if (!draft || draft.busy) return
    const callId = draft.callId || state.callId
    if (!callId) return
    updateDraft(draftId, { busy: 'discard', error: null })
    let res
    try {
      res = await fetchImpl(`/api/chat/voice/${encodeURIComponent(callId)}/drafts/${encodeURIComponent(draftId)}`, {
        method: 'DELETE',
        credentials: 'same-origin',
        headers: { Accept: 'application/json' },
      })
    } catch {
      updateDraft(draftId, { busy: '', error: { message: 'Papaya could not be reached.', code: '' } })
      return
    }
    if (res.ok || res.status === 404) {
      setState((s) => ({
        ...s,
        drafts: (s.drafts ?? []).filter((d) => d.draftId !== draftId),
        draftAlert: s.draftAlert?.draftId === draftId ? null : s.draftAlert,
      }))
      return
    }
    let data = null
    try {
      data = await res.json()
    } catch {
      data = null
    }
    const code = typeof data?.code === 'string' ? data.code : ''
    const said = typeof data?.error === 'string' ? data.error.trim() : ''
    updateDraft(draftId, { busy: '', error: { message: said || refusalWords(code), code } })
  }

  function dismissDraftAlert() {
    setState((s) => ({ ...s, draftAlert: null }))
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
    startCall,
    toggleMute,
    hangUp,
    confirmDraft,
    discardDraft,
    dismissDraftAlert,
    dismissError,
    dismissNotice,
    dispose: () => {
      unlisten?.()
      releaseMedia()
      listeners.clear()
    },
  }
}
