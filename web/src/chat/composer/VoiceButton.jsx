// Composer voice mic button: reuses the app's existing VoiceRecorder,
// WaveformMeter, and showVoiceSetup so gestures, states, and error words stay
// identical to the terminal path, while posting to /api/transcribe?thread=<id>
// and inserting the transcript at the composer caret (never auto-sending).

import { useCallback, useEffect, useRef, useState } from 'preact/hooks'
import { api } from '../../api.js'
import { chooseMicrophone } from '../../microphone.js'
import { VoiceRecorder, transcribeThread, micAvailable, micUnavailableReason } from '../../voice.js'
import { WaveformMeter } from '../../waveform.js'
import { showVoiceSetup } from '../../voicesetup.js'

function MicIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <rect x="9" y="3" width="6" height="12" rx="3" />
      <path d="M5 11a7 7 0 0 0 14 0" />
      <path d="M12 18v3" />
      <path d="M9 21h6" />
    </svg>
  )
}

function StopDotIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 12 12" fill="currentColor" aria-hidden="true">
      <rect x="2.5" y="2.5" width="7" height="7" rx="1.5" />
    </svg>
  )
}

export function VoiceButton({ threadId, disabled = false, keepFocus, onTranscript, onError, onNotice }) {
  const [caps, setCaps] = useState(null) // null = loading, else { transcription, voiceSettable }
  const [state, setState] = useState('idle') // idle | recording | transcribing
  const wrapRef = useRef(null)
  const waveRef = useRef(null)
  const meterRef = useRef(null)
  const recRef = useRef(null)
  const abortRef = useRef(null)
  const pttRef = useRef(false)
  const cbRef = useRef({ onTranscript, onError, onNotice })
  cbRef.current = { onTranscript, onError, onNotice }

  const refreshCaps = useCallback(() => {
    let live = true
    api
      .capabilities()
      .then((c) => {
        if (live) setCaps({ transcription: Boolean(c?.transcription), voiceSettable: Boolean(c?.voiceSettable) })
      })
      .catch(() => {
        if (live) setCaps({ transcription: false, voiceSettable: false })
      })
    return () => {
      live = false
    }
  }, [])

  useEffect(() => refreshCaps(), [refreshCaps])

  const stopMeter = useCallback(() => {
    meterRef.current?.detach()
    meterRef.current = null
  }, [])

  const getRecorder = useCallback(() => {
    if (!recRef.current) {
      recRef.current = new VoiceRecorder({
        onStateChange: (next) => {
          if (next === 'idle') stopMeter()
          setState(next)
        },
        onNotice: (msg, kind) => {
          if (kind === 'error') cbRef.current.onError?.(msg)
          else cbRef.current.onNotice?.(msg)
        },
        onStream: (stream) => {
          requestAnimationFrame(() => {
            if (!waveRef.current) return
            stopMeter()
            const m = new WaveformMeter(waveRef.current)
            m.attach(stream)
            m.resize()
            meterRef.current = m
          })
        },
      })
    }
    return recRef.current
  }, [stopMeter])

  const cancel = useCallback(() => {
    if (abortRef.current) {
      abortRef.current.abort()
      abortRef.current = null
      pttRef.current = false
      setState('idle')
      cbRef.current.onNotice?.('cancelled')
      return
    }
    const rec = recRef.current
    if (rec?.isBusy) {
      pttRef.current = false
      stopMeter()
      rec.cancel()
      setState('idle')
      cbRef.current.onNotice?.('recording discarded')
    }
  }, [stopMeter])

  const stopAndTranscribe = useCallback(async () => {
    const rec = recRef.current
    if (!rec?.isBusy) return
    stopMeter()
    const audio = await rec.stop()
    if (!audio) {
      setState('idle')
      return
    }
    setState('transcribing')
    const ctl = new AbortController()
    abortRef.current = ctl
    try {
      const res = await transcribeThread(threadId, audio.blob, audio.filename, ctl.signal)
      if (!res?.text || !String(res.text).trim()) {
        cbRef.current.onNotice?.('nothing was heard')
      } else {
        cbRef.current.onTranscript?.(String(res.text))
      }
    } catch (err) {
      if (ctl.signal.aborted) return
      cbRef.current.onError?.(err?.message || 'transcription failed')
    } finally {
      if (abortRef.current === ctl) abortRef.current = null
      if (!ctl.signal.aborted) setState('idle')
    }
  }, [threadId, stopMeter])

  const start = useCallback(() => {
    if (disabled || state === 'transcribing') return
    if (!caps?.transcription) {
      if (caps?.voiceSettable) showVoiceSetup({ onEnabled: refreshCaps })
      return
    }
    const rec = getRecorder()
    if (rec.isBusy) return
    cbRef.current.onError?.('')
    rec.start()
  }, [disabled, state, caps, refreshCaps, getRecorder])

  // Escape cancels recording or transcription; Ctrl+Space is push-to-talk while
  // this chat tab is active (same gestures as the terminal's voice input).
  useEffect(() => {
    const isActiveHost = () => {
      const host = wrapRef.current?.closest?.('.chat-host')
      return !host || host.dataset.active !== 'false'
    }
    const onKeyDown = (e) => {
      if (e.key === 'Escape' && (recRef.current?.isBusy || abortRef.current)) {
        e.preventDefault()
        e.stopPropagation()
        cancel()
        return
      }
      if (e.code === 'Space' && e.ctrlKey && !e.metaKey && !e.altKey && isActiveHost()) {
        if (!caps?.transcription || disabled) return
        e.preventDefault()
        if (!pttRef.current) {
          pttRef.current = true
          start()
        }
      }
    }
    const onKeyUp = (e) => {
      if (!pttRef.current) return
      if (e.code === 'Space' || e.key === 'Control') {
        pttRef.current = false
        stopAndTranscribe()
      }
    }
    document.addEventListener('keydown', onKeyDown, true)
    document.addEventListener('keyup', onKeyUp)
    return () => {
      document.removeEventListener('keydown', onKeyDown, true)
      document.removeEventListener('keyup', onKeyUp)
    }
  }, [caps, disabled, cancel, start, stopAndTranscribe])

  // Tear down any live recording/transcription on unmount.
  useEffect(
    () => () => {
      abortRef.current?.abort()
      abortRef.current = null
      recRef.current?.cancel()
      stopMeter()
    },
    [stopMeter],
  )

  const canRecord = Boolean(caps?.transcription && micAvailable())
  const needsSetup = Boolean(caps && !caps.transcription && caps.voiceSettable)
  const browserBlocked = Boolean(caps?.transcription && !micAvailable())
  const unconfigured = Boolean(caps && !caps.transcription && !caps.voiceSettable)
  const btnDisabled = disabled || state === 'transcribing' || browserBlocked || unconfigured

  let tip = 'Voice input'
  let ariaLabel = 'Voice input'
  if (state === 'recording') {
    tip = 'Stop recording and transcribe (Esc to cancel)'
    ariaLabel = 'Stop recording'
  } else if (state === 'transcribing') {
    tip = 'Transcribing… (Esc to cancel)'
    ariaLabel = 'Transcribing voice input'
  } else if (needsSetup) {
    tip = 'Turn on voice input'
    ariaLabel = 'Turn on voice input'
  } else if (browserBlocked) {
    tip = micUnavailableReason()
    ariaLabel = tip
  } else if (unconfigured) {
    tip = 'Voice input is not configured'
    ariaLabel = tip
  }

  const onClick = () => {
    if (needsSetup) {
      showVoiceSetup({ onEnabled: refreshCaps })
      return
    }
    if (!canRecord) return
    if (recRef.current?.isBusy) stopAndTranscribe()
    else start()
  }

  return (
    <span class="chat-voice-wrap" ref={wrapRef} data-voice-state={state}>
      {state === 'recording' ? (
        <>
          <canvas class="chat-voice-wave" ref={waveRef} width={44} height={18} aria-hidden="true" />
          <button
            type="button"
            class="chat-comp-icon chat-voice-cancel"
            aria-label="Cancel recording"
            data-tip="Cancel recording (Esc)"
            onPointerDown={keepFocus}
            onClick={cancel}
          >
            ×
          </button>
        </>
      ) : null}
      {state === 'transcribing' ? (
        <>
          {/* Alex, 2026-12-07: on a slow phone connection nothing showed that the
              recording was being turned into text. */}
          <span class="chat-voice-busy" role="status" aria-live="polite">
            <span class="chat-voice-spinner" aria-hidden="true" />
            Transcribing…
          </span>
          <button
            type="button"
            class="chat-comp-icon chat-voice-cancel"
            aria-label="Cancel transcription"
            data-tip="Cancel transcription (Esc)"
            onPointerDown={keepFocus}
            onClick={cancel}
          >
            ×
          </button>
        </>
      ) : null}
      <button
        type="button"
        class="chat-comp-icon chat-comp-mic"
        disabled={btnDisabled}
        aria-label={ariaLabel}
        aria-pressed={state === 'recording' ? 'true' : 'false'}
        aria-busy={state === 'transcribing' ? 'true' : undefined}
        data-voice-state={state}
        data-setup={needsSetup ? 'true' : undefined}
        data-tip={state === 'idle' ? tip + ' · Right-click to choose microphone' : tip}
        onContextMenu={(e) => {
          if (state !== 'idle') return
          e.preventDefault()
          chooseMicrophone()
        }}
        onPointerDown={keepFocus}
        onClick={onClick}
      >
        {state === 'recording' ? <StopDotIcon /> : state === 'transcribing' ? <span class="chat-voice-spinner" aria-hidden="true" /> : <MicIcon />}
      </button>
    </span>
  )
}
