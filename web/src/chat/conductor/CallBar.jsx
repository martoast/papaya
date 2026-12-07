// The Conductor call screen: a plain phone call (Alex, 2026-12-06: "it
// should literally be a call interface like when you call someone on the
// iPhone"). Full screen while the call lasts: who, the timer, and speaker,
// end, mute. No captions, no transcript, no cards. Minimise shrinks it to a
// pill at the top so the chats stay usable; tap the pill to come back.

import './conductor.css'
import { useEffect, useState } from 'preact/hooks'
import { createDevicesApi, needsHttps } from '../devices/api.js'
import { ConfirmStep } from '../devices/DevicesPanel.jsx'
import { threadMachineName } from '../machineName.js'
import { callInitials, formatCallTimer, pendingApprovals } from './conductor.js'

function PhoneIcon({ size = 16 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.5 19.5 0 0 1-6-6 19.79 19.79 0 0 1-3.07-8.67A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72c.127.96.361 1.903.7 2.81a2 2 0 0 1-.45 2.11L8.09 9.91a16 16 0 0 0 6 6l1.27-1.27a2 2 0 0 1 2.11-.45c.907.339 1.85.573 2.81.7A2 2 0 0 1 22 16.92z" />
    </svg>
  )
}

function MicIcon({ muted = false, size = 16 }) {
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

function HangUpIcon({ size = 16 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M10.68 13.31a16 16 0 0 0 3.41 2.6l1.27-1.27a2 2 0 0 1 2.11-.45c.907.339 1.85.573 2.81.7A2 2 0 0 1 22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.42 19.42 0 0 1-3.33-2.67m-2.67-3.34a19.79 19.79 0 0 1-3.07-8.63A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72c.127.96.361 1.903.7 2.81a2 2 0 0 1-.45 2.11L8.09 9.91" />
      <line x1="22" y1="2" x2="2" y2="22" />
    </svg>
  )
}

function SpeakerIcon({ size = 26 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5" />
      <path d="M15.54 8.46a5 5 0 0 1 0 7.07" />
      <path d="M19.07 4.93a10 10 0 0 1 0 14.14" />
    </svg>
  )
}

function MinimiseIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <polyline points="4 14 10 14 10 20" />
      <polyline points="20 10 14 10 14 4" />
      <line x1="14" y1="10" x2="21" y2="3" />
      <line x1="3" y1="21" x2="10" y2="14" />
    </svg>
  )
}

export { PhoneIcon }

/**
 * @param {{
 *   voice: ReturnType<import('./voiceClient.js').createVoiceClient>,
 *   store: ReturnType<import('../store.js').createStore>,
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
  machineName = (t) => threadMachineName(t),
  onOpenThread,
  onRetryCall = null,
  devicesApi = null,
  win = globalThis,
}) {
  const [vs, setVs] = useState(() => voice.getState())
  const [threads, setThreads] = useState(() => store?.selectShell?.()?.threads ?? [])
  const [now, setNow] = useState(() => Date.now())
  const [small, setSmall] = useState(false)
  const [devApi] = useState(() => devicesApi ?? createDevicesApi())

  useEffect(() => voice.subscribe(setVs), [voice])
  useEffect(() => {
    if (!store?.subscribeShell) return
    setThreads(store.selectShell().threads ?? [])
    return store.subscribeShell(() => setThreads(store.selectShell().threads ?? []))
  }, [store])
  useEffect(() => {
    if (!vs.active) {
      setSmall(false)
      return
    }
    setNow(Date.now())
    const id = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(id)
  }, [vs.active, vs.startedAt])

  const approvals = vs.active ? pendingApprovals(threads, machineName) : []
  const notices = vs.notices ?? []
  const full = vs.active && !small
  const showDock = (vs.active && small) || Boolean(vs.error) || approvals.length > 0 || notices.length > 0
  if (!full && !showDock) return null

  const secure = !needsHttps(win)
  const conductor = threads.find((t) => t.id === vs.threadId)
  const name = (conductor?.name || conductor?.title || '').trim() || 'Conductor'
  const connecting = vs.state === 'connecting' || !vs.callId
  const elapsed = vs.startedAt ? formatCallTimer(now - vs.startedAt) : '00:00'
  const status = connecting ? 'Calling…' : elapsed
  const outputs = vs.outputs ?? []
  const output = outputs.find((o) => o.id === vs.outputId)?.label || 'Speaker'

  if (full) {
    return (
      <div class="call-screen" role="dialog" aria-modal="true" aria-label={`Call with ${name}`} data-state={vs.muted ? 'muted' : vs.state}>
        <button type="button" class="call-min" aria-label="Minimise call" title="Minimise" onClick={() => setSmall(true)}>
          <MinimiseIcon />
        </button>
        <div class="call-who">
          <div class="call-avatar" data-speaking={vs.state === 'speaking' ? 'true' : undefined} aria-hidden="true">
            {callInitials(name)}
          </div>
          <h2 class="call-name">{name}</h2>
          <p class="call-status" role="timer" aria-live="off">
            {status}
          </p>
        </div>
        <div class="call-controls">
          <div class="call-ctl">
            <button
              type="button"
              class="call-btn"
              aria-label={`Audio output: ${output}`}
              data-on={vs.outputId ? 'true' : undefined}
              disabled={outputs.length === 0}
              onClick={() => voice.nextOutput()}
            >
              <SpeakerIcon />
            </button>
            <span class="call-ctl-label">{output}</span>
          </div>
          <div class="call-ctl">
            <button type="button" class="call-btn call-end" aria-label="End call" onClick={() => voice.hangUp('you')}>
              <HangUpIcon size={30} />
            </button>
            <span class="call-ctl-label">End</span>
          </div>
          <div class="call-ctl">
            <button
              type="button"
              class="call-btn"
              aria-pressed={vs.muted ? 'true' : 'false'}
              aria-label={vs.muted ? 'Unmute' : 'Mute'}
              data-on={vs.muted ? 'true' : undefined}
              onClick={() => voice.toggleMute()}
            >
              <MicIcon muted={vs.muted} size={26} />
            </button>
            <span class="call-ctl-label">{vs.muted ? 'Unmute' : 'Mute'}</span>
          </div>
        </div>
      </div>
    )
  }

  return (
    <div class="cond-dock" data-active={vs.active ? 'true' : undefined}>
      {vs.active ? (
        <div class="call-pill" role="region" aria-label="Call in progress">
          <button type="button" class="call-pill-open" onClick={() => setSmall(false)} title="Back to the call">
            <PhoneIcon size={14} />
            <span class="call-pill-name">{name}</span>
            <span class="call-pill-time">{status}</span>
          </button>
          <button
            type="button"
            class="call-pill-btn"
            aria-pressed={vs.muted ? 'true' : 'false'}
            aria-label={vs.muted ? 'Unmute' : 'Mute'}
            onClick={() => voice.toggleMute()}
          >
            <MicIcon muted={vs.muted} />
          </button>
          <button type="button" class="call-pill-btn call-pill-end" aria-label="End call" onClick={() => voice.hangUp('you')}>
            <HangUpIcon />
          </button>
        </div>
      ) : null}

      {vs.error ? (
        <div class="cond-err-bar" role="alert">
          <div class="cond-err-main">
            <span class="cond-err-text">{vs.error.message}</span>
            <div class="cond-err-actions">
              {onRetryCall ? (
                <button type="button" class="cond-btn" onClick={onRetryCall}>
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

      {notices.map((n) => (
        <div key={n.id} class="cond-banner" data-kind={n.kind} role="status">
          <span class="cond-banner-text">
            {n.about ? <strong>{n.about}: </strong> : null}
            {n.text || (n.kind === 'waiting' ? 'Waiting on you' : n.kind === 'failed' ? 'Failed' : 'Done')}
          </span>
          <div class="cond-banner-actions">
            {n.threadId ? (
              <button type="button" class="cond-btn cond-banner-open" onClick={() => onOpenThread(n.threadId)}>
                Open
              </button>
            ) : null}
            <button type="button" class="cond-btn" aria-label="Dismiss notice" onClick={() => voice.dismissNotice(n.id)}>
              Dismiss
            </button>
          </div>
        </div>
      ))}
    </div>
  )
}
