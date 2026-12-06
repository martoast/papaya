// Docked Conductor Call Bar + live captions + in-call approval/notice banner.
// Mounted at the top of the page surface (never a blocking modal) so Alex can
// scroll, inspect other chats, or tap Approve while still talking.

import './conductor.css'
import { useEffect, useState } from 'preact/hooks'
import { createDevicesApi, needsHttps } from '../devices/api.js'
import { ConfirmStep } from '../devices/DevicesPanel.jsx'
import { threadMachineName } from '../machineName.js'
import { draftRemaining, formatCallTimer, pendingApprovals, voiceStateLabel } from './conductor.js'

function PhoneIcon({ size = 16 }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.5 19.5 0 0 1-6-6 19.79 19.79 0 0 1-3.07-8.67A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72c.127.96.361 1.903.7 2.81a2 2 0 0 1-.45 2.11L8.09 9.91a16 16 0 0 0 6 6l1.27-1.27a2 2 0 0 1 2.11-.45c.907.339 1.85.573 2.81.7A2 2 0 0 1 22 16.92z" />
    </svg>
  )
}

function MicIcon({ muted = false }) {
  return muted ? (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <line x1="2" y1="2" x2="22" y2="22" />
      <path d="M18.89 13.23A7.12 7.12 0 0 0 19 12v-2" />
      <path d="M5 10v2a7 7 0 0 0 12 5" />
      <path d="M15 9.34V5a3 3 0 0 0-5.68-1.33" />
      <path d="M9 9v3a3 3 0 0 0 5.12 2.12" />
      <line x1="12" y1="19" x2="12" y2="22" />
    </svg>
  ) : (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <rect x="9" y="2" width="6" height="11" rx="3" />
      <path d="M5 10v2a7 7 0 0 0 14 0v-2" />
      <line x1="12" y1="19" x2="12" y2="22" />
    </svg>
  )
}

function HangUpIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M10.68 13.31a16 16 0 0 0 3.41 2.6l1.27-1.27a2 2 0 0 1 2.11-.45c.907.339 1.85.573 2.81.7A2 2 0 0 1 22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.42 19.42 0 0 1-3.33-2.67m-2.67-3.34a19.79 19.79 0 0 1-3.07-8.63A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72c.127.96.361 1.903.7 2.81a2 2 0 0 1-.45 2.11L8.09 9.91" />
      <line x1="22" y1="2" x2="2" y2="22" />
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
  const [devApi] = useState(() => devicesApi ?? createDevicesApi())

  useEffect(() => voice.subscribe(setVs), [voice])
  useEffect(() => {
    if (!store?.subscribeShell) return
    setThreads(store.selectShell().threads ?? [])
    return store.subscribeShell(() => setThreads(store.selectShell().threads ?? []))
  }, [store])

  const drafts = vs.drafts ?? []
  useEffect(() => {
    if (!vs.active && drafts.length === 0) return
    setNow(Date.now())
    const id = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(id)
  }, [vs.active, vs.startedAt, drafts.length])

  const approvals = vs.active ? pendingApprovals(threads, machineName) : []
  const notices = vs.notices ?? []
  const showBar = vs.active || Boolean(vs.error)
  const showDrafts = drafts.length > 0 || Boolean(vs.draftAlert)
  const showBanners = approvals.length > 0 || notices.length > 0

  if (!showBar && !showDrafts && !showBanners) return null

  const secure = !needsHttps(win)
  const statusWord = voiceStateLabel(vs.state, vs.muted)
  const elapsed = vs.active && vs.startedAt ? formatCallTimer(now - vs.startedAt) : '00:00'

  return (
    <div class="cond-dock" data-active={vs.active ? 'true' : undefined}>
      {vs.active ? (
        <div class="cond-bar" role="region" aria-label="Conductor voice call" data-state={vs.muted ? 'muted' : vs.state}>
          <div class="cond-bar-row">
            <button
              type="button"
              class="cond-ident"
              onClick={() => vs.threadId && onOpenThread(vs.threadId)}
              title="Open Conductor chat"
            >
              <span class="cond-dot" data-state={vs.muted ? 'muted' : vs.state} aria-hidden="true" />
              <span class="cond-label">Conductor</span>
              <span class="cond-state" role="status">
                {statusWord}
              </span>
              <span class="cond-timer" aria-label="Call duration">
                {elapsed}
              </span>
            </button>

            <div class="cond-controls">
              <button
                type="button"
                class="cond-btn cond-mute"
                aria-pressed={vs.muted ? 'true' : 'false'}
                aria-label={vs.muted ? 'Unmute microphone' : 'Mute microphone'}
                onClick={() => voice.toggleMute()}
              >
                <MicIcon muted={vs.muted} />
                <span>{vs.muted ? 'Unmute' : 'Mute'}</span>
              </button>
              <button
                type="button"
                class="cond-btn cond-hangup"
                aria-label="Hang up"
                onClick={() => voice.hangUp('you')}
              >
                <HangUpIcon />
                <span>Hang up</span>
              </button>
            </div>
          </div>

          {vs.caption ? (
            <p class="cond-caption" data-who={vs.caption.who} data-final={vs.caption.final ? 'true' : undefined}>
              <span class="cond-caption-who">{vs.caption.who === 'agent' ? 'Conductor' : 'You'}:</span>{' '}
              <span class="cond-caption-text">{vs.caption.text}</span>
            </p>
          ) : null}
        </div>
      ) : null}

      {drafts.map((d) => {
        const isExpired = Boolean(d.expiresAt) && now >= d.expiresAt
        const rem = draftRemaining(d.expiresAt, now)
        return (
          <div key={d.draftId} class="cond-draft" data-draft-id={d.draftId} role="region" aria-label={`Voice draft to ${d.to}`}>
            <div class="cond-draft-head">
              <span class="cond-draft-to">Send to {d.to}:</span>
              {rem ? (
                <span class="cond-draft-timer" data-expired={isExpired ? 'true' : undefined}>
                  {isExpired ? 'Expired' : `${rem} left`}
                </span>
              ) : null}
            </div>
            <p class="cond-draft-text">{d.text}</p>
            <p class="cond-draft-hint">To change this message, discard and type in the chat.</p>
            {d.error ? (
              <div class="cond-draft-err" role="alert">
                <span>{d.error.message}</span>
                {d.error.code === 'needs_session' ? <ConfirmStep api={devApi} secure={secure} /> : null}
              </div>
            ) : null}
            <div class="cond-draft-actions">
              <button
                type="button"
                class="cond-btn cond-draft-send"
                disabled={Boolean(d.busy) || isExpired}
                onClick={() => voice.confirmDraft(d.draftId)}
              >
                {d.busy === 'send' ? 'Sending…' : 'Send'}
              </button>
              <button
                type="button"
                class="cond-btn cond-draft-discard"
                disabled={Boolean(d.busy)}
                onClick={() => voice.discardDraft(d.draftId)}
              >
                {d.busy === 'discard' ? 'Discarding…' : 'Discard'}
              </button>
            </div>
          </div>
        )
      })}

      {vs.draftAlert ? (
        <div
          class={vs.draftAlert.kind === 'error' ? 'cond-err-bar cond-draft-alert' : 'cond-banner cond-draft-alert'}
          data-kind={vs.draftAlert.kind}
          role={vs.draftAlert.kind === 'error' ? 'alert' : 'status'}
        >
          <div class="cond-err-main">
            <span class="cond-banner-text">{vs.draftAlert.message}</span>
            <button type="button" class="cond-btn" onClick={() => voice.dismissDraftAlert()}>
              Dismiss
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
