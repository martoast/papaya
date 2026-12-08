// The Conductor's ambient voice presence:
// - Full presence overlay: luminous state-aware orb + waveform (waking,
//   listening, thinking, speaking, muted), live captions, a single calm
//   activity line ("Sent to the builder…", notices, pending approvals), and
//   a quiet way out (Done / Escape to minimise).
// - Minimised ambient strip: docked sleek bar with live orb dot, state/caption
//   snippet, mute, and quiet dismiss.
// - Wake standby strip: whisper-thin ambient indicator when "Hey Jarvis" is
//   listening on this device, visible even with the sidebar collapsed or on a
//   phone inside a chat.

import './conductor.css'
import { useEffect, useRef, useState } from 'preact/hooks'
import { createDevicesApi, needsHttps } from '../devices/api.js'
import { ConfirmStep } from '../devices/DevicesPanel.jsx'
import { threadMachineName } from '../machineName.js'
import { followUpPrompt, noticeBody, pendingApprovals, voiceActivityLine, voicePresenceState, voiceStateLabel } from './conductor.js'

function PresenceIcon({ size = 16 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <line x1="4" y1="10" x2="4" y2="14" />
      <line x1="8" y1="6" x2="8" y2="18" />
      <line x1="12" y1="3" x2="12" y2="21" />
      <line x1="16" y1="7" x2="16" y2="17" />
      <line x1="20" y1="10" x2="20" y2="14" />
    </svg>
  )
}

// Backwards-compatible alias for any callers importing PhoneIcon.
function PhoneIcon({ size = 16 }) {
  return <PresenceIcon size={size} />
}

function MicIcon({ muted = false, size = 18 }) {
  return muted ? (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <line x1="2" y1="2" x2="22" y2="22" />
      <path d="M18.89 13.23A7.12 7.12 0 0 0 19 12v-2" />
      <path d="M5 10v2a7 7 0 0 0 12 5" />
      <path d="M15 9.34V5a3 3 0 0 0-5.68-1.33" />
      <path d="M9 9v3a3 3 0 0 0 5.12 2.12" />
      <line x1="12" y1="19" x2="12" y2="22" />
    </svg>
  ) : (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <rect x="9" y="2" width="6" height="11" rx="3" />
      <path d="M5 10v2a7 7 0 0 0 14 0v-2" />
      <line x1="12" y1="19" x2="12" y2="22" />
    </svg>
  )
}

function CloseIcon({ size = 18 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <line x1="18" y1="6" x2="6" y2="18" />
      <line x1="6" y1="6" x2="18" y2="18" />
    </svg>
  )
}

function SpeakerIcon({ size = 18 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5" />
      <path d="M15.54 8.46a5 5 0 0 1 0 7.07" />
      <path d="M19.07 4.93a10 10 0 0 1 0 14.14" />
    </svg>
  )
}

function MinimiseIcon({ size = 16 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <polyline points="6 9 12 15 18 9" />
    </svg>
  )
}

const WAVE_BARS = [0, 1, 2, 3, 4, 5, 6]

function PresenceOrb({ presenceState, voice }) {
  const orbRef = useRef(null)

  useEffect(() => {
    if (!voice?.subscribeLevel) return
    return voice.subscribeLevel((level) => {
      if (orbRef.current) {
        orbRef.current.style.setProperty('--voice-level', String(Math.max(0, Math.min(1, Number(level) || 0)).toFixed(3)))
      }
    })
  }, [voice])

  return (
    <div class="presence-orb" ref={orbRef} data-state={presenceState} aria-hidden="true">
      <div class="presence-aura" />
      <div class="presence-ring presence-ring-outer" />
      <div class="presence-ring presence-ring-inner" />
      <div class="presence-orbit" />
      <div class="presence-core">
        <div class="presence-wave">
          {WAVE_BARS.map((i) => (
            <span key={i} class="presence-bar" style={{ '--bar-i': i }} />
          ))}
        </div>
      </div>
    </div>
  )
}

function wakeStripLabel(state) {
  switch (state) {
    case 'loading':
      return 'Starting “Hey Jarvis”…'
    case 'paused':
      return '“Hey Jarvis” paused'
    case 'error':
      return 'Wake listener needs microphone'
    default:
      return 'Listening for “Hey Jarvis”'
  }
}

export { PhoneIcon, PresenceIcon }

/**
 * @param {{
 *   voice: ReturnType<import('./voiceClient.js').createVoiceClient>,
 *   store: ReturnType<import('../store.js').createStore>,
 *   wake?: { isOn: () => boolean, state: () => string, subscribe?: (fn: Function) => Function, toggle: () => void } | null,
 *   machineName?: (t: object) => string,
 *   onOpenThread: (threadId: string) => void,
 *   onRetryCall?: () => void,
 *   devicesApi?: ReturnType<typeof createDevicesApi>,
 *   win?: object,
 * }} props
 */
export function CallBar({
  voice,
  store,
  wake = null,
  machineName = (t) => threadMachineName(t),
  onOpenThread,
  onOpenTerminal = null,
  onSendConductor = null,
  onRetryCall = null,
  quickVoice = false,
  devicesApi = null,
  win = globalThis,
}) {
  const [vs, setVs] = useState(() => voice.getState())
  const [threads, setThreads] = useState(() => store?.selectShell?.()?.threads ?? [])
  const [wakeSnap, setWakeSnap] = useState(() => (wake ? { on: wake.isOn(), state: wake.state() } : { on: false, state: 'off' }))
  const [small, setSmall] = useState(false)
  const [showQuickVoice, setShowQuickVoice] = useState(() => Boolean(quickVoice))
  const [devApi] = useState(() => devicesApi ?? createDevicesApi())
  const lastFocusId = useRef('')

  useEffect(() => voice.subscribe(setVs), [voice])
  useEffect(() => {
    if (!store?.subscribeShell) return
    setThreads(store.selectShell().threads ?? [])
    return store.subscribeShell(() => setThreads(store.selectShell().threads ?? []))
  }, [store])
  useEffect(() => {
    if (!wake) return
    setWakeSnap({ on: wake.isOn(), state: wake.state() })
    if (!wake.subscribe) return
    return wake.subscribe((snap) => setWakeSnap(snap ?? { on: wake.isOn(), state: wake.state() }))
  }, [wake])
  useEffect(() => {
    if (!vs.active) setSmall(false)
    else setShowQuickVoice(false)
  }, [vs.active])

  // Apply Conductor focus_chat ("show me Neon") once per focus frame: switch to
  // the requested chat or tab and minimise any full-screen voice overlay so the
  // person immediately sees it on screen while staying on voice.
  useEffect(() => {
    const fe = vs.focusEvent
    if (!fe || fe.id === lastFocusId.current) return
    lastFocusId.current = fe.id
    if (vs.active) setSmall(true)
    if (fe.kind === 'tab' && fe.tabId) onOpenTerminal?.(fe.tabId)
    else if (fe.threadId) onOpenThread?.(fe.threadId)
  }, [vs.focusEvent, vs.active, onOpenThread, onOpenTerminal])

  // Escape quietly minimises the full ambient presence so the person can check chats.
  useEffect(() => {
    if (!vs.active || small) return
    const onKey = (e) => {
      if (e.key === 'Escape' && !e.repeat && !e.defaultPrevented) {
        e.preventDefault()
        setSmall(true)
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [vs.active, small])

  const approvals = vs.active ? pendingApprovals(threads, machineName) : []
  const notices = vs.notices ?? []
  const showWakeStrip = Boolean(wake && wakeSnap.on && !vs.active)
  // ?wake-debug=1: the mic's level and the best wake score, live, to tune
  // the wake word on a real device.
  const wakeDebug = /[?&]wake-debug=1\b/.test(win?.location?.search ?? '')
  const [wakeLevel, setWakeLevel] = useState(null)
  useEffect(() => {
    if (!wakeDebug || !showWakeStrip || !wake?.level) return
    const id = setInterval(() => setWakeLevel(wake.level()), 250)
    return () => clearInterval(id)
  }, [wakeDebug, showWakeStrip, wake])
  const full = vs.active && !small
  const showQuick = showQuickVoice && !vs.active && Boolean(onRetryCall)
  const showDock = (vs.active && small) || showWakeStrip || Boolean(vs.error) || approvals.length > 0 || notices.length > 0
  if (!full && !showQuick && !showDock) return null

  const secure = !needsHttps(win)
  const conductor = threads.find((t) => t.id === vs.threadId)
  const name = (conductor?.name || conductor?.title || '').trim() || 'Conductor'
  const presenceState = voicePresenceState(vs)
  const stateWords = voiceStateLabel(vs.state, vs.muted, vs.woken)
  const activity = voiceActivityLine(vs, threads, machineName)
  const captions = vs.captions?.length ? vs.captions : vs.caption ? [{ id: 'cur', ...vs.caption }] : []
  const outputs = vs.outputs ?? []
  const output = outputs.find((o) => o.id === vs.outputId)?.label || 'Audio'

  const openAndMinimise = (threadId) => {
    if (!threadId) return
    setSmall(true)
    onOpenThread(threadId)
  }

  const runFollowUp = (item, noticeId = '') => {
    const prompt = followUpPrompt(item)
    if (!prompt || !onSendConductor) return
    if (noticeId) voice.dismissNotice(noticeId)
    onSendConductor(prompt)
  }

  if (showQuick) {
    return (
      <div class="call-screen voice-quick-launch" role="dialog" aria-modal="true" aria-label="Start Conductor voice" data-state="waking">
        <div class="presence-top">
          <div class="presence-ident">
            <span class="presence-dot" data-state="standby" aria-hidden="true" />
            <span class="call-name">{name}</span>
          </div>
          <button type="button" class="call-min" aria-label="Dismiss quick launch" onClick={() => setShowQuickVoice(false)}>
            <CloseIcon size={16} />
            <span>Close</span>
          </button>
        </div>
        <button
          type="button"
          class="voice-quick-tap"
          onClick={() => {
            setShowQuickVoice(false)
            onRetryCall()
          }}
        >
          <PresenceOrb presenceState="listening" voice={voice} />
          <span class="call-status">Tap to talk</span>
          <span class="presence-hint">Opens Conductor voice immediately on this device</span>
        </button>
        <div class="call-controls" />
      </div>
    )
  }

  if (full) {
    return (
      <div
        class="call-screen"
        role="dialog"
        aria-modal="true"
        aria-label={`${name} voice presence`}
        data-state={presenceState}
        data-woken={vs.woken ? 'true' : undefined}
      >
        <div class="presence-top">
          <div class="presence-ident">
            <span class="presence-dot" data-state={presenceState} aria-hidden="true" />
            <span class="call-name">{name}</span>
            {vs.woken ? <span class="presence-badge">Hey Jarvis</span> : null}
          </div>
          <div class="presence-top-actions">
            {vs.threadId ? (
              <button
                type="button"
                class="presence-ghost-btn"
                onClick={() => openAndMinimise(vs.threadId)}
                title="View Conductor transcript"
              >
                Transcript
              </button>
            ) : null}
            <button
              type="button"
              class="call-min"
              aria-label="Minimise call"
              title="Show chats (Esc)"
              onClick={() => setSmall(true)}
            >
              <MinimiseIcon />
              <span>Chats</span>
            </button>
          </div>
        </div>

        <div class="presence-stage">
          <PresenceOrb presenceState={presenceState} voice={voice} />
          <p class="call-status" role="status" aria-live="polite">
            {stateWords}
          </p>

          {activity ? (
            <div class="presence-activity" data-kind={activity.kind} role="status">
              <span class="presence-activity-dot" aria-hidden="true" />
              <span class="presence-activity-text">{activity.text}</span>
              {activity.followUp && onSendConductor ? (
                <button
                  type="button"
                  class="presence-activity-open presence-activity-go"
                  aria-label={`Go ahead: ${activity.followUp}`}
                  title={activity.followUp}
                  onClick={() => runFollowUp(activity, activity.noticeId)}
                >
                  Go ahead
                </button>
              ) : null}
              {activity.threadId && activity.threadId !== vs.threadId ? (
                <button type="button" class="presence-activity-open" onClick={() => openAndMinimise(activity.threadId)}>
                  Open
                </button>
              ) : null}
            </div>
          ) : null}

          <div class="presence-captions" role="log" aria-live="polite" aria-label="Live captions">
            {captions.length > 0 ? (
              captions.map((c, idx) => {
                const isLatest = idx === captions.length - 1
                return (
                  <p
                    key={c.id}
                    class="presence-caption"
                    data-who={c.who}
                    data-final={c.final ? 'true' : 'false'}
                    data-latest={isLatest ? 'true' : undefined}
                  >
                    {c.who === 'you' ? <span class="presence-caption-who">You</span> : null}
                    <span class="presence-caption-text">{c.text}</span>
                  </p>
                )
              })
            ) : (
              <p class="presence-hint">
                {vs.muted
                  ? 'Microphone muted'
                  : vs.state === 'connecting'
                    ? vs.woken
                      ? 'Waking Conductor…'
                      : 'Opening voice presence…'
                    : 'Speak naturally — say “that’s all” when done'}
              </p>
            )}
          </div>
        </div>

        <div class="call-controls">
          <button
            type="button"
            class="call-btn"
            aria-pressed={vs.muted ? 'true' : 'false'}
            aria-label={vs.muted ? 'Unmute' : 'Mute'}
            data-on={vs.muted ? 'true' : undefined}
            onClick={() => voice.toggleMute()}
          >
            <MicIcon muted={vs.muted} size={20} />
            <span class="call-ctl-label">{vs.muted ? 'Unmute' : 'Mute'}</span>
          </button>

          {outputs.length > 0 ? (
            <button
              type="button"
              class="call-btn"
              aria-label={`Audio output: ${output}`}
              data-on={vs.outputId ? 'true' : undefined}
              onClick={() => voice.nextOutput()}
            >
              <SpeakerIcon size={20} />
              <span class="call-ctl-label">{output}</span>
            </button>
          ) : null}

          <button
            type="button"
            class="call-btn call-end"
            aria-label="End call"
            title="Go back to sleep"
            onClick={() => voice.hangUp('you')}
          >
            <CloseIcon size={18} />
            <span class="call-ctl-label">Done</span>
          </button>
        </div>
      </div>
    )
  }

  const activityShownAsBanner = Boolean(activity?.text && notices.some((n) => activity.text.includes(n.text || n.about || '')))
  const pillSnippet = (activityShownAsBanner ? vs.caption?.text : activity?.text) || vs.caption?.text || activity?.text || ''

  return (
    <div class="cond-dock" data-active={vs.active ? 'true' : undefined} data-wake={showWakeStrip ? wakeSnap.state : undefined}>
      {vs.active ? (
        <div class="call-pill" role="region" aria-label="Voice presence active" data-state={presenceState}>
          <button type="button" class="call-pill-open" onClick={() => setSmall(false)} title="Return to voice presence">
            <span class="presence-dot" data-state={presenceState} aria-hidden="true" />
            <span class="call-pill-name">{name}</span>
            <span class="call-pill-state">{stateWords}</span>
            {pillSnippet ? <span class="call-pill-snippet">{pillSnippet}</span> : null}
          </button>
          <button
            type="button"
            class="call-pill-btn"
            aria-pressed={vs.muted ? 'true' : 'false'}
            aria-label={vs.muted ? 'Unmute' : 'Mute'}
            onClick={() => voice.toggleMute()}
          >
            <MicIcon muted={vs.muted} size={15} />
          </button>
          <button type="button" class="call-pill-btn call-pill-end" aria-label="End call" title="Done" onClick={() => voice.hangUp('you')}>
            <CloseIcon size={15} />
          </button>
        </div>
      ) : null}

      {showWakeStrip ? (
        <div class="wake-strip" role="status" data-state={wakeSnap.state}>
          <span class="wake-strip-ident">
            <span class="cond-wake-dot" aria-hidden="true" />
            <span class="wake-strip-text">{wakeStripLabel(wakeSnap.state)}</span>
            {wakeDebug && wakeLevel ? (
              <span class="wake-strip-debug">
                mic {Math.round(wakeLevel.rms * 1000)} · best {wakeLevel.peak.toFixed(2)} / {wakeLevel.threshold}
              </span>
            ) : null}
          </span>
          <div class="wake-strip-actions">
            {onRetryCall ? (
              <button type="button" class="wake-strip-btn" onClick={() => onRetryCall()}>
                <PresenceIcon size={13} />
                <span>Talk</span>
              </button>
            ) : null}
            <button
              type="button"
              class="wake-strip-btn wake-strip-off"
              aria-label="Stop listening for Hey Jarvis"
              onClick={() => wake.toggle()}
            >
              Off
            </button>
          </div>
        </div>
      ) : null}

      {vs.error ? (
        <div class="cond-err-bar" role="alert">
          <div class="cond-err-main">
            <span class="cond-err-text">{vs.error.message}</span>
            <div class="cond-err-actions">
              {onRetryCall ? (
                <button type="button" class="cond-btn" onClick={() => onRetryCall()}>
                  Try again
                </button>
              ) : null}
              <button type="button" class="cond-btn" onClick={() => voice.dismissError()}>
                Dismiss
              </button>
            </div>
          </div>
          {vs.error.code === 'needs_session' ? <ConfirmStep api={devApi} secure={secure} /> : null}
        </div>
      ) : null}

      {approvals.map((a) => (
        <div key={a.threadId} class="cond-banner cond-banner-approval" role="alert">
          <span class="cond-banner-text">
            Approval waiting{a.machine ? ` on ${a.machine}` : ''} · <strong>{a.title}</strong>
          </span>
          <button type="button" class="cond-btn cond-banner-open" onClick={() => onOpenThread(a.threadId)}>
            Open
          </button>
        </div>
      ))}

      {notices.map((n) => {
        const openId = n.targetThreadId || n.threadId
        return (
          <div key={n.id} class="cond-banner" data-kind={n.kind} role="status">
            <span class="cond-banner-text">
              {n.about ? <strong>{n.about}: </strong> : null}
              {noticeBody(n)}
              {n.followUp ? <span class="cond-banner-followup"> · Next: {n.followUp}</span> : null}
            </span>
            <div class="cond-banner-actions">
              {n.followUp && onSendConductor ? (
                <button
                  type="button"
                  class="cond-btn cond-banner-go"
                  aria-label={`Go ahead: ${n.followUp}`}
                  onClick={() => runFollowUp(n, n.id)}
                >
                  Go ahead
                </button>
              ) : null}
              {openId ? (
                <button type="button" class="cond-btn cond-banner-open" onClick={() => onOpenThread(openId)}>
                  Open
                </button>
              ) : null}
              <button type="button" class="cond-btn" aria-label="Dismiss notice" onClick={() => voice.dismissNotice(n.id)}>
                Dismiss
              </button>
            </div>
          </div>
        )
      })}
    </div>
  )
}
